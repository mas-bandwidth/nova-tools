package main

import (
	"encoding/json"
	"html"
	"net"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAppPermissions(t *testing.T) {
	t.Parallel()
	p, err := appPermissions(false, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"contents": "write", "metadata": "read", "issues": "write", "workflows": "write"}, p)
	p, err = appPermissions(true, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"administration": "write", "metadata": "read"}, p)
	p, err = appPermissions(false, []string{"issues=none", "pull_requests=read"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"contents": "write", "metadata": "read", "pull_requests": "read", "workflows": "write"}, p)
	_, err = appPermissions(false, []string{"contents=admin"})
	assert.EqualError(t, err, "--permission contents=admin is not <name>=<read|write|none>")
}

func TestAppCreateRefusesATerminalBeforeListening(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.e.terminal = func() bool { return true }
	r.e.listen = func(string) (net.Listener, error) { t.Fatal("listened"); return nil, nil }
	assert.Equal(t, 2, r.run("app-create", "--org", "example-org", "--name", "widget-release", "--listen", "127.0.0.1:8765"))
	assert.Equal(t, "nova-release app-create: stdout is a terminal, and the app's private key is written to stdout; pipe it into a secret store; run: nova-release app-create --org example-org --name widget-release --listen 127.0.0.1:8765 | nova-secrets set GITHUB_APP_KEY\n", r.err.String())
}

func TestAppCreateRefusesBadInputs(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	assert.Equal(t, 2, r.run("app-create"))
	assert.Equal(t, "nova-release app-create: missing --org, --name, --listen; run: nova-release app-create -h\n", r.err.String())
	assert.Equal(t, 2, r.run("app-create", "--org", "example-org", "--name", "x", "--listen", "0.0.0.0:8765"))
	assert.Contains(t, r.err.String(), "is not a loopback <host>:<port>")
	assert.Equal(t, 2, r.run("app-create", "--org", "example-org", "--name", "x", "--listen", "127.0.0.1:8765", "--permission", "contents"))
	assert.Contains(t, r.err.String(), "--permission contents is not <name>=<read|write|none>")
}

func flowFor(r *rig) *appFlow {
	return &appFlow{e: r.e, github: "https://github.com", org: "example-org", state: "s3cr3t-state",
		manifest: []byte(`{"name":"widget-release","public":false}`), done: make(chan appResult, 1)}
}

func TestAppFlowPagePostsTheManifestWithTheState(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	rec := httptest.NewRecorder()
	flowFor(r).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	page := rec.Body.String()
	assert.Contains(t, page, `action="https://github.com/organizations/example-org/settings/apps/new?state=s3cr3t-state"`)
	m := regexp.MustCompile(`name="manifest" value="([^"]*)"`).FindStringSubmatch(page)
	require.NotNil(t, m)
	assert.JSONEq(t, `{"name":"widget-release","public":false}`, html.UnescapeString(m[1]))
}

func TestAppFlowCallbackChecksTheStateAndKeepsOnlyTheKey(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	f := flowFor(r)
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest("GET", "/callback?code=abc&state=forged", nil))
	assert.Equal(t, 403, rec.Code)
	assert.Empty(t, f.done)
	assert.Empty(t, r.h.calls, "a forged state exchanges nothing")

	key := "-----BEGIN " + "RSA PRIVATE" + " KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n"
	reply, err := json.Marshal(map[string]any{"id": 77, "slug": "widget-release", "pem": key, "client_secret": "cs-value", "webhook_secret": "wh-value"})
	require.NoError(t, err)
	r.h.on("POST /app-manifests/abc/conversions", 201, string(reply))
	rec = httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest("GET", "/callback?code=abc&state=s3cr3t-state", nil))
	assert.Equal(t, 200, rec.Code)
	for _, s := range []string{"AAAA", "cs-value", "wh-value"} {
		assert.NotContains(t, rec.Body.String(), s, "the browser sees no secret")
	}
	res := <-f.done
	assert.Equal(t, appResult{id: 77, slug: "widget-release", pem: key}, res)
	assert.Equal(t, "", r.h.made("POST", "/app-manifests/abc/conversions")[0].auth)
}

func TestAppFlowCallbackReportsAFailedExchange(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	f := flowFor(r)
	r.h.on("POST /app-manifests/abc/conversions", 404, `{"message":"Not Found"}`)
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest("GET", "/callback?code=abc&state=s3cr3t-state", nil))
	assert.Equal(t, 502, rec.Code)
	res := <-f.done
	assert.ErrorContains(t, res.err, "HTTP 404 Not Found")
	assert.True(t, strings.HasPrefix(rec.Body.String(), "the app was not made"))
}
