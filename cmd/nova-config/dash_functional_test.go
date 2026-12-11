//go:build functional

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFunctionalDashServesOnLoopback starts both pages on loopback ports over the fake store and reads them as a
// browser does: the page, its script, and the data, which is a copy (a hundred requests open the store once).
func TestFunctionalDashServesOnLoopback(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveDash(ctx, r.c.src, time.Hour, "127.0.0.1:0", "127.0.0.1:0", time.Now, pw) }()
	line, err := bufio.NewReader(pr).ReadString('\n')
	require.NoError(t, err)
	go func() { _, _ = io.Copy(io.Discard, pr) }() // ignored: nothing more is printed
	m := regexp.MustCompile(`^CONFIG DASH OK fleet=(http://127\.0\.0\.1:\d+/) index=(http://127\.0\.0\.1:\d+/) every=1h0m0s\n$`).FindStringSubmatch(line)
	require.NotNil(t, m, line)
	get := func(url string) (*http.Response, string) {
		resp, err := http.Get(url)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp, string(b)
	}
	resp, body := get(m[1])
	assert.Equal(t, 200, resp.StatusCode)
	assert.Contains(t, body, `<body data-page="fleet">`)
	_, body = get(m[2])
	assert.Contains(t, body, `<body data-page="index">`)
	resp, _ = get(m[1] + "dash.js?v=" + dashBuild)
	assert.Equal(t, 200, resp.StatusCode)
	opens := r.opens
	for range 100 {
		resp, body = get(m[1] + "api/fleet")
		require.Equal(t, 200, resp.StatusCode)
	}
	assert.Equal(t, opens, r.opens, "requests are answered from the copy")
	var env struct {
		OK    bool
		Build string
		Data  fleetView
	}
	require.NoError(t, json.Unmarshal([]byte(body), &env))
	assert.True(t, env.OK)
	assert.Equal(t, dashBuild, env.Build)
	assert.Len(t, env.Data.Machines, 3)
	resp, body = get(m[2] + "api/services")
	assert.Equal(t, 200, resp.StatusCode)
	assert.Contains(t, body, `"forge"`)
	post, err := http.Post(m[1]+"api/fleet", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	post.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, post.StatusCode)
	cancel()
	require.NoError(t, <-done)
}

// TestFunctionalHeadProbe: the real HEAD reports the status code, follows no redirect, and is 0 for no answer.
func TestFunctionalHeadProbe(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodHead, r.Method)
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	p := newNetProber()
	ctx := context.Background()
	assert.Equal(t, http.StatusTeapot, p.Head(ctx, srv.URL+"/"))
	assert.Equal(t, http.StatusFound, p.Head(ctx, srv.URL+"/moved"))
	srv.Close()
	assert.Equal(t, 0, p.Head(ctx, srv.URL+"/"))
	assert.False(t, p.Reach(ctx, "127.0.0.1:1"), "an address that is not a host is not reachable")
}
