//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFunctionalGateSyncPython runs the Python unit tests of gate_sync.py and gate-sync-watch (pure logic: time is an
// argument; no sockets, network, git or systemd) with the interpreter the git hosts run them with.
func TestFunctionalGateSyncPython(t *testing.T) {
	t.Parallel()
	py := "/usr/bin/python3"
	if _, err := os.Stat(py); err != nil {
		if runtime.GOOS == "linux" {
			t.Fatal("gate-sync runs as /usr/bin/python3, which a Linux runner must have:", err)
		}
		t.Skip("no /usr/bin/python3 on this", runtime.GOOS, "runner")
	}
	cmd := exec.Command(py, "-I", "-B", "-m", "unittest", "discover", "-s", gateSyncRole+"/files", "-p", "test_*.py", "-v")
	cmd.Dir, _ = os.Getwd()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "OK")
}

// gateSyncSite is a disposable gate and Forgejo, each with org/example.git and org/other.git, and the role's scripts
// with their fixed paths pointed at it.
type gateSyncSite struct {
	t   *testing.T
	dir string
}

func newGateSyncSite(t *testing.T, forgeMain string) gateSyncSite {
	t.Helper()
	for _, p := range []string{"git", "bash"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no", p, "on PATH")
		}
	}
	s := gateSyncSite{t, t.TempDir()}
	for _, d := range []string{"bin", "lib", "gate/org", "forge/org", "forge-main"} {
		require.NoError(t, os.MkdirAll(filepath.Join(s.dir, d), 0o755))
	}
	s.names(forgeMain)
	paths := strings.NewReplacer("/etc/gate-sync.conf", s.dir+"/conf", "/srv/forgejo/repos", s.dir+"/forge", "/var/lib/forge-main", s.dir+"/forge-main",
		"/usr/local/lib/gate-sync", s.dir+"/lib", `AS="runuser -u git --"`, `AS=""`)
	for _, f := range []string{"forge-main", "update-main-by-pr", "prep", "post-receive"} {
		require.NoError(t, os.WriteFile(filepath.Join(s.dir, "lib", f), []byte(paths.Replace(gateSyncFile(t, "files/"+f))), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, "bin/chown"), []byte("#!/bin/sh\n"), 0o755)) // prep gives its links to the git login
	s.git("init", "-q", "-b", "main", "work")
	s.commit("one")
	s.commit("two")
	for _, r := range []string{"example", "other"} {
		for _, side := range []string{"gate", "forge"} {
			s.git("clone", "-q", "--bare", "work", side+"/org/"+r+".git")
		}
	}
	return s
}

func (s gateSyncSite) names(forgeMain string) {
	s.t.Helper()
	conf := "ORG=org\nSRC_ROOT=" + s.dir + "/gate\nDOMAIN=forge.example\n"
	if forgeMain != "" {
		conf += "FORGE_MAIN=\"" + forgeMain + "\"\n"
	}
	require.NoError(s.t, os.WriteFile(filepath.Join(s.dir, "conf"), []byte(conf), 0o644))
}

func (s gateSyncSite) try(argv ...string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = s.dir
	cmd.Env = append(os.Environ(), "PATH="+s.dir+"/bin:"+os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (s gateSyncSite) git(args ...string) string {
	s.t.Helper()
	out, err := s.try(append([]string{"git"}, args...)...)
	require.NoError(s.t, err, "git %v: %s", args, out)
	return out
}

func (s gateSyncSite) commit(message string) {
	s.t.Helper()
	s.git("-C", "work", "commit", "-q", "--allow-empty", "-m", message)
}

func (s gateSyncSite) main(side string) string {
	s.t.Helper()
	return s.git("-C", side+"/org/example.git", "rev-parse", "main")
}

// status is forge-main's line for example: its state, and whether it was ever good.
func (s gateSyncSite) status() (state, lastOK string) {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "forge-main/status"))
	require.NoError(s.t, err)
	f := strings.Fields(string(b))
	require.Len(s.t, f, 5, "one repo named, one line: %q", b)
	require.Equal(s.t, "example", f[0])
	return f[1], f[2]
}

// TestFunctionalGateSyncForgeMain runs forge-main on real repositories: Forgejo's main comes to the gate, forward only,
// past the hook that refuses a push of it.
func TestFunctionalGateSyncForgeMain(t *testing.T) {
	t.Parallel()
	s := newGateSyncSite(t, "example")
	out, err := s.try("bash", "lib/prep")
	require.NoError(t, err, out)

	out, err = s.try("bash", "lib/forge-main")
	require.NoError(t, err, out)
	assert.Empty(t, out, "equal mains: nothing to say")
	state, good := s.status()
	assert.Equal(t, "ok", state)
	assert.NotEqual(t, "0", good)

	s.commit("merged in Forgejo")
	s.git("-C", "work", "push", "-q", "../forge/org/example.git", "main")
	out, err = s.try("git", "-C", "work", "push", "-q", "../gate/org/example.git", "main")
	require.Error(t, err, "a push to the gate's main is refused")
	assert.Contains(t, out, "main takes pull requests only: push a branch and open one in Forgejo (https://forge.example).")
	s.git("-C", "work", "push", "-q", "../gate/org/example.git", "main:topic")
	out, err = s.try("bash", "lib/forge-main")
	require.NoError(t, err, out)
	assert.Contains(t, out, " -> ")
	assert.Equal(t, s.main("forge"), s.main("gate"))

	s.git("-C", "forge/org/example.git", "update-ref", "refs/heads/main", "main~1")
	before := s.main("gate")
	out, err = s.try("bash", "lib/forge-main")
	require.NoError(t, err, out)
	assert.Contains(t, out, "the gate is ahead")
	state, _ = s.status()
	assert.Equal(t, "ahead", state)
	assert.Equal(t, before, s.main("gate"))

	s.git("-C", "work", "checkout", "-q", "-b", "side", "HEAD~1")
	s.commit("another way")
	s.git("-C", "work", "push", "-q", "-f", "../forge/org/example.git", "side:main")
	forge := s.main("forge")
	out, err = s.try("bash", "lib/forge-main")
	require.Error(t, err, "parted mains fail the run")
	assert.Contains(t, out, "the two mains have parted")
	state, last := s.status()
	assert.Equal(t, "parted", state)
	assert.NotEqual(t, "0", last, "the last good time is kept")
	assert.Equal(t, before, s.main("gate"))
	assert.Equal(t, forge, s.main("forge"))
}

// TestFunctionalGateSyncPrepUpdateHook: prep gives the hook to the repos named alone, takes it away from one that
// leaves the list, and leaves a repo's own hook as it is.
func TestFunctionalGateSyncPrepUpdateHook(t *testing.T) {
	t.Parallel()
	s := newGateSyncSite(t, "")
	prep := func() string {
		out, err := s.try("bash", "lib/prep")
		require.NoError(t, err, out)
		return out
	}
	hook := func(repo string) string { return filepath.Join(s.dir, "gate/org", repo+".git/hooks/update") }
	prep()
	assert.NoFileExists(t, hook("example"))

	s.names("example")
	assert.Contains(t, prep(), "main of example.git takes pull requests only")
	to, err := os.Readlink(hook("example"))
	require.NoError(t, err)
	assert.Equal(t, s.dir+"/lib/update-main-by-pr", to)
	assert.NoFileExists(t, hook("other"))
	assert.Empty(t, prep(), "a second run has nothing to do")

	s.names("other")
	require.NoError(t, os.WriteFile(hook("other"), []byte("#!/bin/sh\n"), 0o755))
	out := prep()
	assert.Contains(t, out, "main of example.git takes pushes")
	assert.Contains(t, out, "ERROR other.git has its own update hook")
	_, err = os.Lstat(hook("example"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	own, err := os.ReadFile(hook("other"))
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\n", string(own))
}
