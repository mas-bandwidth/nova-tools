package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateServe = flag.Bool("update-serve", false, "rewrite the serve golden files")

// t0 is the tests' clock.
var t0 = time.Date(2026, 3, 1, 0, 16, 40, 0, time.UTC)

// fakeRepo is one repository as git would show it at HEAD.
type fakeRepo struct {
	commit, at string
	files      map[string]string // path at HEAD -> content
	fail       map[string]string // a command word or a path at HEAD -> the error git gives for it
}

// fakeGit answers the commands serve runs from a table of repositories by directory, and counts them.
type fakeGit struct {
	mu    sync.Mutex
	repos map[string]*fakeRepo
	calls map[string]int // by command word
}

func (g *fakeGit) run(_ context.Context, dir string, limit int64, args ...string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls[args[0]]++
	r := g.repos[dir]
	if r == nil {
		return nil, errors.New("git log: not a git repository")
	}
	if msg, ok := r.fail[args[0]]; ok {
		return nil, errors.New(msg)
	}
	if len(args) > 2 {
		if _, p, _ := strings.Cut(args[2], ":"); r.fail[p] != "" {
			return nil, errors.New(r.fail[p])
		}
	}
	switch args[0] {
	case "log":
		return []byte(r.commit + " " + r.at + "\n"), nil
	case "cat-file":
		_, p, _ := strings.Cut(args[2], ":")
		if c, ok := r.files[p]; ok {
			if int64(len(c)) >= limit {
				return nil, fmt.Errorf("git cat-file: over %d bytes", limit)
			}
			return []byte(c), nil
		}
		return nil, fmt.Errorf("git cat-file: fatal: path '%s' does not exist in '%s'", p, r.commit)
	case "ls-tree":
		var out []string
		for p := range r.files {
			if strings.HasPrefix(p, args[3]) {
				out = append(out, p)
			}
		}
		return []byte(strings.Join(out, "\n")), nil
	}
	return nil, errors.New("unexpected git " + args[0])
}

func fixtureFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "fixture", "docs", p))
	require.NoError(t, err)
	return string(b)
}

// serveRig is a cache over two roots: one with the fixture's roadmap and overlay, a roadmap that does not decode, a
// repository with no roadmap and a directory that is no repository; the other with one roadmap.
func newServeRig(t *testing.T) (*serveCache, *fakeGit) {
	t.Helper()
	data, evidence := fixtureFile(t, "roadmap.sexp"), fixtureFile(t, "roadmap-evidence/go.sexp")
	g := &fakeGit{calls: map[string]int{}, repos: map[string]*fakeRepo{
		"/r/org-a/app":     {commit: strings.Repeat("a", 40), at: "2026-02-28T10:00:00Z", files: map[string]string{"docs/roadmap.sexp": data, "docs/roadmap-evidence/go.sexp": evidence, "docs/roadmap-evidence/.hidden.sexp": "(broken", "docs/roadmap-evidence/notes.txt": "x"}},
		"/r/org-a/bad":     {commit: strings.Repeat("b", 40), at: "2026-02-27T10:00:00Z", files: map[string]string{"docs/roadmap.sexp": "(:schema 1 :root"}},
		"/r/org-a/plain":   {commit: strings.Repeat("c", 40), at: "2026-02-26T10:00:00Z", files: map[string]string{}},
		"/r/org-b/lib.git": {commit: strings.Repeat("d", 40), at: "2026-02-25T10:00:00Z", files: map[string]string{"docs/roadmap.sexp": data}},
	}}
	dirs := map[string][]string{"/r/org-a": {"app", "bad", "plain", "notes"}, "/r/org-b": {"lib.git"}}
	c := &serveCache{roots: []repoRoot{{"org-a", "/r/org-a"}, {"org-b", "/r/org-b"}}, git: g.run, every: time.Minute,
		list: func(dir string) ([]string, error) {
			if d, ok := dirs[dir]; ok {
				return d, nil
			}
			return nil, errors.New("no such directory")
		}}
	return c, g
}

func goldenServe(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "serve", name)
	if *updateServe {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "%s (go test ./cmd/nova-roadmap -run Golden -update-serve rewrites it)", path)
}

func get(t *testing.T, c *serveCache, at time.Time, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c.handler(func() time.Time { return at }).ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
	return rec
}

func indent(t *testing.T, b []byte) []byte {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(b, &v))
	out, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	return append([]byte(strings.ReplaceAll(string(out), serveBuild, "BUILD")), '\n')
}

func TestServeAnswersAreTheGolden(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	require.True(t, c.step(context.Background(), t0))
	goldenServe(t, "summary.json", indent(t, get(t, c, t0, "/api/roadmap").Body.Bytes()))
	goldenServe(t, "app.json", indent(t, get(t, c, t0, "/api/repo?key=org-a/app").Body.Bytes()))
}

// The page draws each area as render writes it: the same Grid.
func TestServeAreasAreTheRenderedTables(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	c.step(context.Background(), t0)
	var env struct{ Data repoView }
	require.NoError(t, json.Unmarshal(get(t, c, t0, "/api/repo?key=org-a/app").Body.Bytes(), &env))
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", EvidenceDir), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "roadmap.sexp"), []byte(fixtureFile(t, "roadmap.sexp")), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", EvidenceDir, "go.sexp"), []byte(fixtureFile(t, "roadmap-evidence/go.sexp")), 0o644))
	rm, _, _, err := Load(filepath.Join(dir, "docs", "roadmap.sexp"), "")
	require.NoError(t, err)
	require.Len(t, env.Data.Areas, len(rm.Areas))
	for i, id := range rm.Areas {
		g := rm.Grid(id)
		a := env.Data.Areas[i]
		assert.Equal(t, g.Columns, a.Columns, id)
		assert.Equal(t, g.Rows, a.Rows, id)
		assert.Equal(t, g.Complete, a.Complete, id)
	}
}

func TestServeSkipsWhatIsNoRoadmapAndSaysWhatIsBroken(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	c.step(context.Background(), t0)
	var env struct {
		OK   bool
		Data summaryView
	}
	require.NoError(t, json.Unmarshal(get(t, c, t0, "/api/roadmap").Body.Bytes(), &env))
	var keys []string
	for _, r := range env.Data.Repos {
		keys = append(keys, r.Key)
	}
	assert.Equal(t, []string{"org-a/app", "org-a/bad", "org-b/lib"}, keys, "no roadmap and no repository are left out; a .git suffix is not the name")
	assert.Contains(t, env.Data.Repos[1].Error, "roadmap:", "a roadmap that does not decode carries the decoder's refusal")
	assert.True(t, env.OK)
	assert.Equal(t, 404, get(t, c, t0, "/api/repo?key=org-a/plain").Code)
	assert.Equal(t, 404, get(t, c, t0, "/api/repo?key=../../etc").Code)
}

// The loop reads nothing while nobody looks; while someone does it reads at most once per every, and a repository
// whose HEAD has not moved costs one git call.
func TestServeLoopIsBoundedAndIdle(t *testing.T) {
	t.Parallel()
	c, g := newServeRig(t)
	ctx := context.Background()
	require.True(t, c.step(ctx, t0))
	first := g.calls["cat-file"]
	for s := 1; s <= 300; s++ {
		assert.False(t, c.step(ctx, t0.Add(time.Duration(s)*time.Second)), "idle: second %d", s)
	}
	at := t0.Add(time.Hour)
	get(t, c, at, "/api/roadmap")
	for s := range 90 {
		if s == 59 {
			get(t, c, at.Add(time.Duration(s)*time.Second), "/api/roadmap") // the page polls on
		}
		c.step(ctx, at.Add(time.Duration(s)*time.Second))
	}
	assert.Equal(t, 3*5, g.calls["log"], "three reads in all (the first, then two a minute apart): one log for each of the five directories")
	assert.Equal(t, first, g.calls["cat-file"], "nothing moved: no file is read again")
	g.mu.Lock()
	g.repos["/r/org-b/lib.git"].commit = strings.Repeat("e", 40)
	g.mu.Unlock()
	get(t, c, at.Add(5*time.Minute), "/api/roadmap")
	c.step(ctx, at.Add(5*time.Minute))
	assert.Equal(t, first+1, g.calls["cat-file"], "the moved repository's data is read again, and only it")
	var env struct{ Data summaryView }
	require.NoError(t, json.Unmarshal(get(t, c, at.Add(5*time.Minute), "/api/roadmap").Body.Bytes(), &env))
	assert.Equal(t, "eeeeeeeeeeee", env.Data.Repos[2].Commit)
}

func TestServeSaysARootItCannotRead(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	c.roots = append(c.roots, repoRoot{"gone", "/r/gone"})
	c.step(context.Background(), t0)
	var env struct {
		OK   bool
		Data summaryView
	}
	require.NoError(t, json.Unmarshal(get(t, c, t0, "/api/roadmap").Body.Bytes(), &env))
	assert.False(t, env.OK)
	assert.Equal(t, "/r/gone: no such directory", env.Data.Error)
	assert.Len(t, env.Data.Repos, 3, "the other roots are still shown")
}

func TestServeHandler(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	c.step(context.Background(), t0)
	h := c.handler(func() time.Time { return t0 })
	for _, x := range []struct {
		method, path, accept string
		code                 int
		ctype                string
	}{
		{"GET", "/", "", 200, "text/html; charset=utf-8"},
		{"HEAD", "/", "", 200, "text/html; charset=utf-8"},
		{"GET", "/api/roadmap", "", 200, "application/json"},
		{"GET", "/api/roadmap", "br, gzip", 200, "application/json"},
		{"GET", "/api/repo?key=org-b/lib", "", 200, "application/json"},
		{"POST", "/api/roadmap", "", 405, ""},
		{"DELETE", "/", "", 405, ""},
		{"GET", "/dash.js", "", 200, "text/javascript; charset=utf-8"},
		{"GET", "/nunito-800.woff2", "", 200, "font/woff2"},
		{"GET", "/OFL.txt", "", 200, "text/plain; charset=utf-8"},
		{"GET", "/logo-robot-384.png", "", 200, "image/png"},
		{"GET", "/dash.css", "", 404, ""},
		{"GET", "/roadmap.html", "", 404, ""},
		{"GET", "/healthz", "", 200, ""},
	} {
		t.Run(x.method+" "+x.path+" "+x.accept, func(t *testing.T) {
			req := httptest.NewRequest(x.method, x.path, nil)
			if x.accept != "" {
				req.Header.Set("Accept-Encoding", x.accept)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, x.code, rec.Code)
			assert.Equal(t, "no-store, max-age=0", rec.Header().Get("Cache-Control"))
			if x.ctype != "" {
				assert.Equal(t, x.ctype, rec.Header().Get("Content-Type"))
			}
			if x.accept != "" {
				z, err := gzip.NewReader(rec.Body)
				require.NoError(t, err)
				b, err := io.ReadAll(z)
				require.NoError(t, err)
				assert.True(t, json.Valid(b))
			}
		})
	}
}

func TestServeHealthzSaysStale(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	c.step(context.Background(), t0)
	at := t0.Add(time.Hour)
	assert.Equal(t, 200, get(t, c, at, "/healthz").Code, "nobody looking: old data is expected")
	get(t, c, at, "/api/roadmap")
	assert.Equal(t, 503, get(t, c, at, "/healthz").Code, "looked at, and the last read an hour old")
}

// The page's structure: every element with an id, a class or a link, in order, from the served page.
func TestServePageStructureIsTheGolden(t *testing.T) {
	t.Parallel()
	c, _ := newServeRig(t)
	body := get(t, c, t0, "/").Body.String()
	assert.NotContains(t, body, "<!--CSS-->")
	assert.Contains(t, body, `src="dash.js?v=`+serveBuild+`"`)
	assert.Contains(t, body, "--bg: #0d0f12;", "the sprint page's tokens")
	tag := regexp.MustCompile(`<([a-z0-9]+)((?:\s+[a-z-]+(?:="[^"]*")?)*)\s*/?>`)
	attr := regexp.MustCompile(`\s(id|class|data-page|src|href)="([^"]*)"`)
	var b strings.Builder
	for _, m := range tag.FindAllStringSubmatch(strings.SplitN(body, "</style>", 3)[2], -1) {
		var attrs []string
		for _, a := range attr.FindAllStringSubmatch(m[2], -1) {
			attrs = append(attrs, a[1]+"="+strings.ReplaceAll(a[2], serveBuild, "BUILD"))
		}
		b.WriteString(m[1] + " " + strings.Join(attrs, " ") + "\n")
	}
	goldenServe(t, "roadmap.structure", []byte(b.String()))
}

func TestServeRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, x := range []struct {
		args []string
		want []string
	}{
		{[]string{"serve"}, []string{"--listen wants an address", "--repos wants a directory"}},
		{[]string{"serve", "--listen", "127.0.0.1:0", "--repos", "nope", "--every", "1s"}, []string{"--every 1s: want at least 10s", "--repos nope: not a directory"}},
		{[]string{"serve", "--listen", "127.0.0.1:0", "--repos", dir, "extra"}, []string{"serve takes no arguments"}},
		{[]string{"serve", "--bogus"}, []string{"flag provided but not defined: -bogus"}},
	} {
		r := call(dir, x.args...)
		assert.Equal(t, exitRefused, r.code, x.args)
		assert.Empty(t, r.stdout)
		assert.True(t, strings.HasPrefix(r.stderr, "nova-roadmap: REFUSED: "), r.stderr)
		assert.True(t, strings.HasSuffix(r.stderr, "\nrun: nova-roadmap help\n"), r.stderr)
		for _, w := range x.want {
			assert.Contains(t, r.stderr, w, x.args)
		}
	}
	r := call(dir, "help", "serve")
	assert.Equal(t, 0, r.code)
	assert.True(t, strings.HasPrefix(r.stdout, "usage: nova-roadmap serve"))
	assert.Equal(t, r, call(dir, "serve", "-h"))
}

func TestLimitWriterKeepsItsBound(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	w := &limitWriter{w: &b, left: 5}
	n, err := w.Write([]byte("abc"))
	assert.Equal(t, 3, n)
	require.NoError(t, err)
	n, err = w.Write([]byte("defgh"))
	assert.Equal(t, 5, n, "a write past the bound reports it all taken, so the command is not killed by a short write")
	require.NoError(t, err)
	assert.Equal(t, "abcde", b.String())
}

// A repository git will not read is on the page with git's words, not left off it; one that is no repository, or
// has no roadmap, is not on the page.
func TestServeShowsARepositoryGitRefuses(t *testing.T) {
	t.Parallel()
	c, g := newServeRig(t)
	g.repos["/r/org-a/bad"].fail = map[string]string{"log": "git log: fatal: detected dubious ownership in repository at '/r/org-a/bad'"}
	require.True(t, c.step(context.Background(), t0))
	var env struct{ Data summaryView }
	require.NoError(t, json.Unmarshal(get(t, c, t0, "/api/roadmap").Body.Bytes(), &env))
	byKey := map[string]repoSummary{}
	for _, r := range env.Data.Repos {
		byKey[r.Key] = r
	}
	assert.Equal(t, "git log: fatal: detected dubious ownership in repository at '/r/org-a/bad'", byKey["org-a/bad"].Error)
	assert.NotContains(t, byKey, "org-a/plain", "no roadmap: not on the page")
	assert.NotContains(t, byKey, "org-a/notes", "no repository: not on the page")
}

// An overlay read that fails is the repository's error, and is read again at the next read though HEAD has not
// moved; once it reads, the roadmap is shown and kept until HEAD moves.
func TestServeRetriesAFailedOverlayRead(t *testing.T) {
	t.Parallel()
	c, g := newServeRig(t)
	ctx := context.Background()
	g.repos["/r/org-a/app"].fail = map[string]string{"docs/roadmap-evidence/go.sexp": "git cat-file: fatal: unable to read 0123abcd"}
	require.True(t, c.step(ctx, t0))
	view := func(at time.Time) repoSummary {
		var env struct{ Data summaryView }
		require.NoError(t, json.Unmarshal(get(t, c, at, "/api/roadmap").Body.Bytes(), &env))
		for _, r := range env.Data.Repos {
			if r.Key == "org-a/app" {
				return r
			}
		}
		t.Fatal("org-a/app is not on the page")
		return repoSummary{}
	}
	assert.Contains(t, view(t0).Error, "the overlay was not read: docs/roadmap-evidence/go.sexp: git cat-file: fatal: unable to read 0123abcd")
	g.mu.Lock()
	g.repos["/r/org-a/app"].fail = nil
	g.mu.Unlock()
	at := t0.Add(time.Hour)
	get(t, c, at, "/api/roadmap")
	require.True(t, c.step(ctx, at))
	got := view(at)
	assert.Empty(t, got.Error, "the same HEAD, read again")
	assert.NotEmpty(t, got.Areas)
	reads := g.calls["cat-file"]
	get(t, c, at.Add(time.Minute), "/api/roadmap")
	require.True(t, c.step(ctx, at.Add(time.Minute)))
	assert.Equal(t, reads, g.calls["cat-file"], "read once whole, it is kept until HEAD moves")
}
