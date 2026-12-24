//go:build functional

package main

import (
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fx is a real-git world: a bare gate and a bare stand-in for GitHub, both reached by file://,
// and a work tree that makes the commits.
type fx struct {
	t                   *testing.T
	r                   *rig
	env                 []string
	dir, gate, gh, work string
	gateURL, ghBase     string
}

func newFx(t *testing.T) *fx {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	f := &fx{t: t, r: newRig(t), dir: dir}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			f.env = append(f.env, kv)
		}
	}
	f.env = append(f.env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Release Robot", "GIT_AUTHOR_EMAIL=robot@example.com", "GIT_AUTHOR_DATE=2026-12-01T00:00:00Z",
		"GIT_COMMITTER_NAME=Release Robot", "GIT_COMMITTER_EMAIL=robot@example.com", "GIT_COMMITTER_DATE=2026-12-01T00:00:00Z")
	f.gate = filepath.Join(dir, "gate", "example-org", "widget.git")
	f.gh = filepath.Join(dir, "github", "example-org", "widget.git")
	f.work = filepath.Join(dir, "work")
	f.gateURL = "file://" + f.gate
	f.ghBase = "file://" + filepath.Join(dir, "github")
	for _, d := range []string{f.gate, f.gh} {
		f.git("", "init", "-q", "--bare", "-b", "main", d)
	}
	f.git("", "init", "-q", "-b", "main", f.work)
	f.r.e.git = execGit{env: f.env}
	return f
}

func (f *fx) git(dir string, args ...string) string {
	f.t.Helper()
	return f.gitEnv(dir, nil, args...)
}

func (f *fx) gitEnv(dir string, extra []string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, f.env...), extra...)
	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// commit writes files in the work tree and commits them.
func (f *fx) commit(msg string, files map[string]string) string {
	f.t.Helper()
	for p, text := range files {
		full := filepath.Join(f.work, p)
		require.NoError(f.t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(f.t, os.WriteFile(full, []byte(text), 0o644))
	}
	f.git(f.work, "add", "-A")
	f.git(f.work, "commit", "-q", "--allow-empty", "-m", msg)
	return f.git(f.work, "rev-parse", "HEAD")
}

func (f *fx) ref(bare, ref string) string {
	f.t.Helper()
	cmd := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", ref)
	cmd.Env = f.env
	out, _ := cmd.Output() // a missing ref is "", which the callers check
	return strings.TrimSpace(string(out))
}

// api is the path of a GitHub REST call under the file:// stand-in's base.
func (f *fx) api(path string) string {
	return strings.TrimPrefix(githubAPI(f.ghBase), "file://") + path
}

// base: A on both mains, then B with release notes on the gate's main, tagged v1.0.0 (annotated).
func (f *fx) base(bFiles map[string]string) (a, b string) {
	a = f.commit("first", map[string]string{"README.md": "widget\n"})
	f.git(f.work, "push", "-q", f.gateURL, "main")
	f.git(f.work, "push", "-q", "file://"+f.gh, "main")
	if bFiles == nil {
		bFiles = map[string]string{"docs/releases/v1.0.0.md": "Widget 1.0.0.\n"}
	}
	b = f.commit("second", bFiles)
	return a, b
}

func (f *fx) tagAndPush(annotated bool) {
	if annotated {
		f.git(f.work, "tag", "-a", "-m", "v1.0.0", "v1.0.0")
	} else {
		f.git(f.work, "tag", "v1.0.0")
	}
	f.git(f.work, "push", "-q", f.gateURL, "main", "refs/tags/v1.0.0")
}

func (f *fx) releaseRoutes() {
	rel := `{"html_url":"https://github.example/example-org/widget/releases/tag/v1.0.0"}`
	f.r.h.on("GET "+f.api("/repos/example-org/widget/releases/tags/v1.0.0"), 404, `{"message":"Not Found"}`)
	f.r.h.routes["POST "+f.api("/repos/example-org/widget/releases")] = func(call) (int, string) {
		f.r.h.on("GET "+f.api("/repos/example-org/widget/releases/tags/v1.0.0"), 200, rel)
		return 201, rel
	}
}

func (f *fx) publish(extra ...string) int {
	f.r.vars["GH_TOKEN"] = "tok-functional"
	return f.r.run(append([]string{"publish", "example-org/widget", "v1.0.0", "--gate", f.gateURL, "--ledger", f.r.path("ledger.tsv"),
		"--token-env", "GH_TOKEN", "--github", f.ghBase}, extra...)...)
}

func TestFunctionalPublishFastForwardsMainAndWritesTheLedger(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	a, b := f.base(nil)
	f.tagAndPush(true)
	f.releaseRoutes()
	require.Equal(t, 0, f.publish(), f.r.err.String())
	tagObj := f.git(f.work, "rev-parse", "refs/tags/v1.0.0")
	assert.Equal(t, b, f.ref(f.gh, "refs/heads/main"))
	assert.Equal(t, tagObj, f.ref(f.gh, "refs/tags/v1.0.0"))
	assert.Equal(t, "tag", f.git("", "--git-dir", f.gh, "cat-file", "-t", tagObj), "the tag object itself reached GitHub")
	assert.Contains(t, f.r.out.String(), "MAIN old="+a+" new="+b+"\n")
	assert.Contains(t, f.r.out.String(), "PUSHED "+b+":refs/heads/main refs/tags/v1.0.0:refs/tags/v1.0.0\n")
	assert.Equal(t, "1970-01-01T00:16:40Z\texample-org/widget\trefs/heads/main\t"+b+"\tpublish v1.0.0 pending\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/tags/v1.0.0\t"+tagObj+"\tpublish v1.0.0 pending\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/heads/main\t"+b+"\tpublish v1.0.0\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/tags/v1.0.0\t"+tagObj+"\tpublish v1.0.0\n", f.r.readFile("ledger.tsv"))
	assert.Equal(t, "", f.git("", "--git-dir", f.gh, "for-each-ref", "--format=%(refname)", "refs/heads/", "--exclude=refs/heads/main"), "nothing but main and the tag")
}

func TestFunctionalPublishRefusesAndWritesNothing(t *testing.T) {
	t.Parallel()
	secret := "ak" + "=" + "AK" + "IA" + strings.Repeat("Z9", 8)
	cases := map[string]struct {
		files     map[string]string
		setup     func(f *fx)
		extra     []string
		exit      int
		stderr    string
		noTagPush bool
	}{
		"a lightweight tag": {setup: func(f *fx) { f.tagAndPush(false) }, exit: 1, stderr: "is a lightweight tag"},
		"a tag off main": {setup: func(f *fx) {
			f.git(f.work, "tag", "-a", "-m", "v1.0.0", "v1.0.0")
			f.git(f.work, "push", "-q", f.gateURL, "refs/tags/v1.0.0") // the gate's main stays at the first commit
		}, exit: 1, stderr: "is not on the gate's main"},
		"a missing note": {files: map[string]string{"main.go": "package main\n"}, exit: 1, stderr: "no release notes for v1.0.0"},
		"a planted secret": {files: map[string]string{"docs/releases/v1.0.0.md": "Widget.\n", "deploy/env": "region=x\n" + secret + "\n"},
			exit: 1, stderr: "the secret scan matched 1 added lines"},
		"a workflow with no green status": {files: map[string]string{"docs/releases/v1.0.0.md": "Widget.\n", ".forgejo/workflows/ci.yml": "on: [push]\n"},
			setup: func(f *fx) {
				f.tagAndPush(true)
				f.r.vars["FJ_TOKEN"] = "fj"
				f.r.h.on("GET /api/v1/repos/example-org/widget/commits/"+f.git(f.work, "rev-parse", "HEAD")+"/status", 200, `{"state":"pending","total_count":1}`)
			},
			extra: []string{"--forgejo", "https://forge.example.com", "--forgejo-token-env", "FJ_TOKEN"}, exit: 1, stderr: `combined status for`},
		"a non-fast-forward": {setup: func(f *fx) {
			f.tagAndPush(true)
			f.git(f.work, "checkout", "-q", "-b", "elsewhere", "HEAD~1")
			f.commit("only on GitHub", map[string]string{"x": "y\n"})
			f.git(f.work, "push", "-q", "file://"+f.gh, "elsewhere:main")
		}, exit: 1, stderr: "publish only fast-forwards and never forces"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFx(t)
			a, _ := f.base(c.files)
			if c.setup != nil {
				c.setup(f)
			} else {
				f.tagAndPush(true)
			}
			ghMain := f.ref(f.gh, "refs/heads/main")
			f.releaseRoutes()
			assert.Equal(t, c.exit, f.publish(c.extra...), f.r.err.String())
			assert.Contains(t, f.r.err.String(), c.stderr)
			assert.Equal(t, 1, strings.Count(f.r.err.String(), "\n"), "one refusal line")
			assert.NotContains(t, f.r.out.String()+f.r.err.String(), secret)
			assert.Equal(t, ghMain, f.ref(f.gh, "refs/heads/main"), "GitHub's main is untouched")
			if name != "a non-fast-forward" {
				assert.Equal(t, a, ghMain)
			}
			assert.Equal(t, "", f.ref(f.gh, "refs/tags/v1.0.0"))
			assert.Equal(t, "", f.r.readFile("ledger.tsv"))
		})
	}
}

func TestFunctionalPublishRerunAfterPartialSuccessDoesNotPushAgain(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	_, b := f.base(nil)
	f.tagAndPush(true)
	f.r.h.on("GET "+f.api("/repos/example-org/widget/releases/tags/v1.0.0"), 404, `{"message":"Not Found"}`)
	f.r.h.on("POST "+f.api("/repos/example-org/widget/releases"), 502, `{"message":"Bad Gateway"}`)
	assert.Equal(t, 2, f.publish())
	assert.Equal(t, b, f.ref(f.gh, "refs/heads/main"))
	ledger := f.r.readFile("ledger.tsv")
	require.Equal(t, 4, strings.Count(ledger, "\n"))

	// From here GitHub refuses every push: a second run that pushed would fail.
	hook := filepath.Join(f.gh, "hooks", "pre-receive")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho refused by the test >&2\nexit 1\n"), 0o755))
	f.releaseRoutes()
	require.Equal(t, 0, f.publish(), f.r.err.String())
	assert.Contains(t, f.r.out.String(), "PUSHED none: GitHub holds main at "+b[:12]+" and v1.0.0 already\n")
	assert.Contains(t, f.r.out.String(), "RELEASE created")
	assert.Equal(t, ledger, f.r.readFile("ledger.tsv"))
}

func TestFunctionalWatchFlagsARefTheLedgerDidNotWriteAndMailsEachRecipientOnce(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	a, _ := f.base(nil)
	require.Equal(t, 0, f.r.run("baseline", "example-org/widget", "--ledger", f.r.path("ledger.tsv"), "--github", f.ghBase), f.r.err.String())
	assert.Contains(t, f.r.readFile("ledger.tsv"), "refs/heads/main\t"+a+"\tbaseline\n")
	args := []string{"watch", "--ledger", f.r.path("ledger.tsv"), "--state", f.r.path("state"), "--switched", "example-org/widget", "--github", f.ghBase,
		"--to", "alice@example.com", "--to", "bob@example.com", "--from", "watch@example.com", "--smtp", "mail.example.com:587"}
	require.Equal(t, 0, f.r.run(args...), f.r.err.String())

	f.git(f.work, "push", "-q", "file://"+f.gh, "HEAD:refs/heads/rogue")
	rogue := f.git(f.work, "rev-parse", "HEAD")
	assert.Equal(t, 1, f.r.run(args...))
	assert.Contains(t, f.r.out.String(), "DRIFT repo=example-org/widget ref=refs/heads/rogue github="+rogue+" ledger=-\n")
	require.Len(t, f.r.sent, 2)
	assert.Equal(t, "alice@example.com", f.r.sent[0].to)
	assert.Equal(t, "bob@example.com", f.r.sent[1].to)
	assert.Equal(t, 1, f.r.run(args...))
	assert.Len(t, f.r.sent, 2, "each recipient is mailed once")
	assert.Equal(t, rogue, f.ref(f.gh, "refs/heads/rogue"), "watch never writes to GitHub")
}

func TestFunctionalIntakePushesThePullRequestHeadUnchanged(t *testing.T) {
	t.Parallel()
	f := newFx(t)
	f.base(nil)
	f.git(f.work, "checkout", "-q", "-b", "contribution", "HEAD~1")
	require.NoError(t, os.WriteFile(filepath.Join(f.work, "fix.go"), []byte("package widget\n"), 0o644))
	f.git(f.work, "add", "fix.go")
	f.gitEnv(f.work, []string{"GIT_AUTHOR_NAME=Bob Contributor", "GIT_AUTHOR_EMAIL=bob@example.com", "GIT_AUTHOR_DATE=2026-11-01T12:00:00Z"}, "commit", "-q", "-m", "Fix the frobnicator")
	head := f.git(f.work, "rev-parse", "HEAD")
	f.git(f.work, "push", "-q", "file://"+f.gh, "HEAD:refs/pull/7/head")
	f.r.h.on("GET "+f.api("/repos/example-org/widget/pulls/7"), 200, `{"title":"Fix","html_url":"https://github.example/example-org/widget/pull/7","user":{"login":"bob"},"head":{"sha":"`+head+`"}}`)
	f.r.h.on("POST /api/v1/repos/example-org/widget/pulls", 201, `{"html_url":"https://forge.example.com/example-org/widget/pulls/1"}`)
	f.r.vars["FJ_TOKEN"] = "fj"
	require.Equal(t, 0, f.r.run("intake", "example-org/widget", "7", "--gate", f.gateURL, "--forgejo", "https://forge.example.com", "--forgejo-token-env", "FJ_TOKEN",
		"--intake-ledger", f.r.path("intake.tsv"), "--github", f.ghBase), f.r.err.String())
	assert.Equal(t, head, f.ref(f.gate, "refs/heads/intake/gh-7"), "the same sha")
	assert.Equal(t, "Bob Contributor <bob@example.com> 2026-11-01T12:00:00Z", f.git("", "--git-dir", f.gate, "log", "-1", "--format=%an <%ae> %aI", "refs/heads/intake/gh-7"))
	assert.Contains(t, f.r.readFile("intake.tsv"), "\texample-org/widget\t7\tbob\t"+head+"\n")
}

// syncWriter is a writer one goroutine writes while another waits for a line.
type syncWriter struct {
	mu    sync.Mutex
	b     strings.Builder
	lines chan string
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.b.Write(p)
	for _, l := range strings.SplitAfter(string(p), "\n") {
		if strings.HasSuffix(l, "\n") {
			w.lines <- strings.TrimSuffix(l, "\n")
		}
	}
	return len(p), nil
}

func TestFunctionalAppCreateServesTheManifestAndHandsOverTheKey(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stderr := &syncWriter{lines: make(chan string, 8)}
	r.e.stderr = stderr
	r.e.listen = func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }
	key := "-----BEGIN " + "RSA PRIVATE" + " KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----"
	r.h.on("POST /app-manifests/abc/conversions", 201, `{"id":77,"slug":"widget-release","pem":"`+strings.ReplaceAll(key, "\n", `\n`)+`","client_secret":"cs","webhook_secret":"wh"}`)
	done := make(chan int, 1)
	go func() {
		done <- run([]string{"app-create", "--org", "example-org", "--name", "widget-release", "--listen", "127.0.0.1:0"}, r.e)
	}()
	open := <-stderr.lines
	m := regexp.MustCompile(`^OPEN (http://127\.0\.0\.1:\d+/) in a browser signed in as an owner of example-org, and confirm the app widget-release \(permissions contents=write,issues=write,metadata=read,workflows=write\) once$`).FindStringSubmatch(open)
	require.NotNil(t, m, open)
	page, err := http.Get(m[1])
	require.NoError(t, err)
	body, _ := io.ReadAll(page.Body)
	page.Body.Close()
	assert.Contains(t, string(body), "https://github.com/organizations/example-org/settings/apps/new?state=00000000000000000000000000000000")
	assert.Contains(t, string(body), "redirect_url&#34;:&#34;"+m[1]+"callback")
	cb, err := http.Get(m[1] + "callback?code=abc&state=00000000000000000000000000000000")
	require.NoError(t, err)
	cb.Body.Close()
	assert.Equal(t, 0, <-done)
	assert.Equal(t, key+"\n", r.out.String())
	assert.Equal(t, "APP id=77 slug=widget-release install=https://github.com/apps/widget-release/installations/new", <-stderr.lines)
	assert.NotContains(t, stderr.b.String(), "AAAA")
}
