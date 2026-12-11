//go:build functional

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFunctionalServeReadsRealRepositories makes a work tree and a bare clone holding the fixture's roadmap, serves
// them on a loopback port, and reads the page and its data over HTTP; then a new commit shows on the next read.
func TestFunctionalServeReadsRealRepositories(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	tree := filepath.Join(root, "org", "app")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+root)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "docs", EvidenceDir), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tree, "docs", "roadmap.sexp"), []byte(fixtureFile(t, "roadmap.sexp")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tree, "docs", EvidenceDir, "go.sexp"), []byte(fixtureFile(t, "roadmap-evidence/go.sexp")), 0o644))
	git(tree, "init", "-q")
	git(tree, "add", "-A")
	git(tree, "commit", "-qm", "roadmap")
	git(filepath.Join(root, "org"), "clone", "-q", "--bare", tree, "lib.git")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "org", "empty"), 0o755))

	c := &serveCache{roots: []repoRoot{{"org", filepath.Join(root, "org")}}, git: realGit, list: listDir, every: serveEveryMin}
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveOn(ctx, c, "127.0.0.1:0", time.Now, pw) }()
	line, err := bufio.NewReader(pr).ReadString('\n')
	require.NoError(t, err)
	go func() { _, _ = io.Copy(io.Discard, pr) }() // ignored: nothing more is printed
	m := regexp.MustCompile(`^OK: serving 2 roadmaps at (http://127\.0\.0\.1:\d+/) `).FindStringSubmatch(line)
	require.NotNil(t, m, line)
	fetch := func(url string) (int, []byte) {
		resp, err := http.Get(url)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, b
	}
	code, page := fetch(m[1])
	assert.Equal(t, 200, code)
	assert.Contains(t, string(page), `<body data-page="roadmap">`)
	summary := func() summaryView {
		_, b := fetch(m[1] + "api/roadmap")
		var env struct{ Data summaryView }
		require.NoError(t, json.Unmarshal(b, &env))
		return env.Data
	}
	s := summary()
	require.Len(t, s.Repos, 2)
	assert.Equal(t, "org/app", s.Repos[0].Key)
	assert.Equal(t, "org/lib", s.Repos[1].Key)
	assert.Equal(t, 4, s.Repos[0].Done, "the overlay is applied: render's fixture page shows 4 of 8")
	assert.Equal(t, 8, s.Repos[0].Cells)
	code, _ = fetch(m[1] + "api/repo?key=org/lib")
	assert.Equal(t, 200, code)

	require.NoError(t, os.Remove(filepath.Join(tree, "docs", EvidenceDir, "go.sexp")))
	git(tree, "commit", "-qam", "no overlay")
	assert.Eventually(t, func() bool { return summary().Repos[0].Done < 4 }, 30*time.Second, 500*time.Millisecond, "a new commit shows within --every of a poll")
	cancel()
	require.NoError(t, <-done)
}
