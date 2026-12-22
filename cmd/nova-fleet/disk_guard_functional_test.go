//go:build functional

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roles/health/files/nova-disk-guard and nova-sites-keep, run on disposable trees with fake ccache, podman and docker
// binaries and a passwd file of the test's own: what each guard removes, what it keeps, and that a dry run removes
// nothing. Time is an argument (DISK_GUARD_NOW): a tree made now is "old" by a clock set days ahead and "fresh" by one
// set a day back; nothing here waits on the real clock.

func guardLinux(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-guard reads /proc and uses GNU find and stat: Linux only")
	}
}

// ahead is DISK_GUARD_NOW the given time from now: a positive one makes what exists now that much older.
func ahead(d time.Duration) string {
	return "DISK_GUARD_NOW=" + strconv.FormatInt(time.Now().Add(d).Unix(), 10)
}

func runGuard(t *testing.T, env ...string) string {
	t.Helper()
	cmd := exec.Command("bash", "roles/health/files/nova-disk-guard")
	cmd.Env = append(os.Environ(), append([]string{"DISK_NO_LOG=1", "DISK_GUARD_UNITS=" + t.TempDir(),
		"DISK_GUARD_STATE=" + filepath.Join(t.TempDir(), "state")}, env...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "GUARD-DONE ")
	return string(out)
}

func put(t *testing.T, p, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// hold starts a process working in dir; it is ended by its pid when the test ends.
func hold(t *testing.T, dir string, argv ...string) {
	t.Helper()
	if len(argv) == 0 {
		argv = []string{"sleep", "120"}
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = dir
	require.NoError(t, c.Start())
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() }) // ignored: the test is over
}

// Every login's scratch: an entry nothing changed for the age goes whole, whoever made it; a .keep, a fence name, a
// socket, a held entry and a fresh one stay, and a dry run says WOULD and removes nothing.
func TestFunctionalDiskGuardScratchAgesEveryEntryButTheKept(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	d := t.TempDir()
	for _, e := range []string{"stale/a/b.txt", "kept/.keep", "kept/x", "stella-top.1/x", "held/x", "sock/x"} {
		put(t, filepath.Join(d, e), "x")
	}
	put(t, filepath.Join(d, "stale-file.bundle"), "x")
	require.NoError(t, syscall.Mknod(filepath.Join(d, "sock", "s"), syscall.S_IFSOCK|0o600, 0))
	hold(t, filepath.Join(d, "held"))
	env := []string{"DISK_GUARD_DO=scratch", "DISK_GUARD_SCRATCH=" + d + "=2880", "DISK_GUARD_NEVER=tmux-*:stella-*"}

	out := runGuard(t, append(env, ahead(-24*time.Hour))...)
	assert.NotContains(t, out, "CLEAN /", "a tree changed within the age went")
	out = runGuard(t, append(env, ahead(72*time.Hour), "DISK_GUARD_DRY=1")...)
	for _, e := range []string{"stale", "stale-file.bundle"} {
		assert.Contains(t, out, "WOULD "+filepath.Join(d, e)+" ")
		assert.True(t, exists(filepath.Join(d, e)), "the dry run removed %s", e)
	}
	out = runGuard(t, append(env, ahead(72*time.Hour))...)
	for _, e := range []string{"stale", "stale-file.bundle"} {
		assert.False(t, exists(filepath.Join(d, e)), "%s kept: %s", e, out)
		assert.Contains(t, out, "CLEAN "+filepath.Join(d, e)+" ")
	}
	for _, e := range []string{"kept", "stella-top.1", "held", "sock"} {
		assert.True(t, exists(filepath.Join(d, e)), "%s removed: %s", e, out)
	}
	left, err := filepath.Glob(filepath.Join(d, ".nova-disk-guard-gone.*"))
	require.NoError(t, err)
	assert.Empty(t, left, "a renamed entry was left behind")
}

// A root that is / or a system directory is refused whole.
func TestFunctionalDiskGuardScratchRefusesSystemDirs(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	out := runGuard(t, "DISK_GUARD_DO=scratch", "DISK_GUARD_SCRATCH=/=0:/etc=0:/opt/nova=0:/home=0:/var=0", ahead(72*time.Hour), "DISK_GUARD_DRY=1")
	assert.NotContains(t, out, "WOULD /")
	assert.Equal(t, 5, strings.Count(out, "GUARD-REFUSED scratch"), out)
}

// fakeBin writes an executable shell script that logs each call (its arguments and the named variables) to calls.
func fakeBin(t *testing.T, dir, name, calls, body string, vars ...string) string {
	t.Helper()
	logv := ""
	for _, v := range vars {
		logv += fmt.Sprintf(` %s=${%s:-}`, v, v)
	}
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/bash\necho \""+name+" $*"+logv+"\" >> "+calls+"\n"+body+"\n"), 0o755))
	return p
}

// ccache: every cache in a home is cleaned to its own max_size, with no CCACHE_* from the caller; a dry run only says it.
func TestFunctionalDiskGuardCcacheCleansEachCacheToItsOwnMax(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	home, bin := t.TempDir(), t.TempDir()
	calls := filepath.Join(bin, "calls")
	put(t, filepath.Join(home, ".cache/rocketnet-ccache/ccache.conf"), "max_size = 5G\n")
	put(t, filepath.Join(home, ".cache/nexus-ci/ccache/0/stats"), "")
	put(t, filepath.Join(home, ".cache/pip/x"), "")
	cc := fakeBin(t, bin, "ccache", calls, `case "$1" in --print-stats) printf 'cache_size_kibibyte\t100\n' ;; -k) echo 5.0 GB ;; esac`,
		"CCACHE_DIR", "CCACHE_MAXSIZE")
	env := []string{"DISK_GUARD_DO=ccache", "DISK_GUARD_HOMES=" + home, "DISK_GUARD_CCACHE=" + cc, "CCACHE_MAXSIZE=50G"}

	out := runGuard(t, append(env, "DISK_GUARD_DRY=1")...)
	assert.Contains(t, out, "WOULD ccache -c "+filepath.Join(home, ".cache/rocketnet-ccache")+" ")
	assert.Contains(t, out, "WOULD ccache -c "+filepath.Join(home, ".cache/nexus-ci/ccache")+" ")
	b, _ := os.ReadFile(calls) // ignored: no call leaves no file
	assert.NotContains(t, string(b), "ccache -c ", "a dry run cleaned")

	out = runGuard(t, env...)
	b, err := os.ReadFile(calls)
	require.NoError(t, err)
	for _, c := range []string{".cache/rocketnet-ccache", ".cache/nexus-ci/ccache"} {
		assert.Contains(t, string(b), "ccache -c CCACHE_DIR="+filepath.Join(home, c)+" CCACHE_MAXSIZE=\n", out)
		assert.Contains(t, out, "CLEAN ccache -c "+filepath.Join(home, c)+" ")
	}
	assert.NotContains(t, string(b), ".cache/pip")
	assert.NotContains(t, string(b), "CCACHE_MAXSIZE=50G")
}

type runnerRig struct{ home, dir, units, passwd, login string }

// newRunnerRig: one GitHub runner (its unit, run by the test's own login under the passwd name "ghtest") with a
// finished repo's workspace, nexus's build trees, a tool cache, a log, and its login's home caches.
func newRunnerRig(t *testing.T) runnerRig {
	t.Helper()
	me, err := user.Current()
	require.NoError(t, err)
	r := runnerRig{home: t.TempDir(), units: t.TempDir(), login: "ghtest"}
	r.dir = filepath.Join(r.home, "actions-runner", "robotgamedevelopers-nexus-1")
	for _, p := range []string{"_work/oldrepo/oldrepo/a", "_work/nexus/nexus/src", "_work/nexus/v1-build/pr-1/obj",
		"_work/nexus/v2-build/pr-2/obj", "_work/_tool/go/1.25/x", "_work/_temp/x", "_diag/Runner_20261201.log",
		"bin/x"} {
		put(t, filepath.Join(r.dir, p), "x")
	}
	for _, p := range []string{".cache/vg-android/x", ".rust-homes/robotgamedevelopers-nexus-1/x", ".rust-homes/gone-runner-3/x"} {
		put(t, filepath.Join(r.home, p), "x")
	}
	put(t, filepath.Join(r.units, "github-runner-robotgamedevelopers-nexus-1.service"),
		"[Service]\nUser="+r.login+"\nWorkingDirectory="+r.dir+"\nEnvironment=XDG_RUNTIME_DIR=/run/nova-runner/"+me.Uid+"\n")
	put(t, filepath.Join(r.units, "github-runner-robotgamedevelopers-nexus-1-dirs.service"), "[Service]\nUser=root\nWorkingDirectory=/\n")
	r.passwd = filepath.Join(r.units, "passwd")
	put(t, r.passwd, fmt.Sprintf("%s:x:%s:%s::%s:/bin/sh\n", r.login, me.Uid, me.Gid, r.home))
	return r
}

func (r runnerRig) env(extra ...string) []string {
	return append([]string{"DISK_GUARD_DO=runners", "DISK_GUARD_UNITS=" + r.units, "DISK_GUARD_PASSWD=" + r.passwd,
		"DISK_GUARD_FLEET_LOGIN=nova"}, extra...)
}

// A runner with a job (a Runner.Worker of its bin/, or a process working in its _work) is not touched at all.
func TestFunctionalDiskGuardRunnersLeaveABusyRunner(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	for _, how := range []string{"worker", "cwd"} {
		r := newRunnerRig(t)
		if how == "worker" {
			w := filepath.Join(r.dir, "bin", "Runner.Worker")
			require.NoError(t, os.WriteFile(w, []byte("#!/bin/sh\nsleep 120\n"), 0o755))
			hold(t, r.dir, "/bin/sh", w)
		} else {
			hold(t, filepath.Join(r.dir, "_work/nexus/nexus"))
		}
		out := runGuard(t, r.env(ahead(30*24*time.Hour))...)
		assert.Contains(t, out, "KEEP-BUSY "+r.dir, how)
		assert.NotContains(t, out, "CLEAN /", how)
		for _, p := range []string{"_work/oldrepo", "_work/nexus/v1-build/pr-1", "_work/_tool/go", "_diag/Runner_20261201.log"} {
			assert.True(t, exists(filepath.Join(r.dir, p)), "%s: %s removed", how, p)
		}
		assert.True(t, exists(filepath.Join(r.home, ".rust-homes/gone-runner-3")), how)
	}
}

// An idle runner: each tree goes at its own age, a dry run first says WOULD.
func TestFunctionalDiskGuardRunnersAgeAnIdleRunnersTrees(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	r := newRunnerRig(t)
	keepWork := "DISK_GUARD_WORK_AGE_MIN=" + strconv.Itoa(60*24*60) // workspaces held at 60 days for the first runs

	out := runGuard(t, r.env(keepWork, ahead(8*24*time.Hour), "DISK_GUARD_DRY=1")...)
	assert.Contains(t, out, "WOULD "+filepath.Join(r.dir, "_work/nexus/v1-build/pr-1")+" ")
	assert.Contains(t, out, "WOULD "+r.dir+"/_diag 1 files ")
	assert.True(t, exists(filepath.Join(r.dir, "_work/nexus/v1-build/pr-1")), "the dry run removed a build tree")

	// 8 days: build trees (7d) and logs (7d) go; tool caches (14d) and workspaces stay
	out = runGuard(t, r.env(keepWork, ahead(8*24*time.Hour))...)
	for _, p := range []string{"_work/nexus/v1-build/pr-1", "_work/nexus/v2-build/pr-2", "_diag/Runner_20261201.log"} {
		assert.False(t, exists(filepath.Join(r.dir, p)), "%s kept: %s", p, out)
	}
	for _, p := range []string{"_work/nexus/nexus", "_work/nexus/v1-build", "_work/_tool/go", "_work/_temp/x", "_work/oldrepo"} {
		assert.True(t, exists(filepath.Join(r.dir, p)), "%s removed: %s", p, out)
	}
	assert.True(t, exists(filepath.Join(r.home, ".cache/vg-android")), out)

	// 15 days: tool caches, the login's caches and a gone runner's rust home go; a live runner's rust home stays
	out = runGuard(t, r.env(keepWork, ahead(15*24*time.Hour))...)
	assert.False(t, exists(filepath.Join(r.dir, "_work/_tool/go")), out)
	assert.False(t, exists(filepath.Join(r.home, ".cache/vg-android")), out)
	assert.False(t, exists(filepath.Join(r.home, ".rust-homes/gone-runner-3")), out)
	assert.True(t, exists(filepath.Join(r.home, ".rust-homes/robotgamedevelopers-nexus-1")), out)
	assert.True(t, exists(filepath.Join(r.dir, "_work/_temp/x")), "a _-named work dir went")

	// workspaces at their default age (2 days)
	out = runGuard(t, r.env(ahead(3*24*time.Hour))...)
	assert.False(t, exists(filepath.Join(r.dir, "_work/oldrepo")), out)
	assert.True(t, exists(filepath.Join(r.dir, "bin/x")), "the runner itself was touched")
}

// The fleet login's own home caches are never aged by the runner guard (an AI's work lives under it).
func TestFunctionalDiskGuardRunnersLeaveTheFleetLoginsHome(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	r := newRunnerRig(t)
	out := runGuard(t, append(r.env(ahead(30*24*time.Hour)), "DISK_GUARD_FLEET_LOGIN="+r.login)...)
	assert.True(t, exists(filepath.Join(r.home, ".cache/vg-android")), out)
	assert.True(t, exists(filepath.Join(r.home, ".rust-homes/gone-runner-3")), out)
}

// Images: weekly, as each named login and each runner login with a podman store, with its runner unit's run dir; docker
// where its daemon answers; a dry run prunes nothing.
func TestFunctionalDiskGuardImagesPrunePerLogin(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	r := newRunnerRig(t)
	me, err := user.Current()
	require.NoError(t, err)
	nova := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(nova, ".local/share/containers/storage"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(r.home, ".local/share/containers/storage"), 0o755))
	f, err := os.OpenFile(r.passwd, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = fmt.Fprintf(f, "novatest:x:%s:%s::%s:/bin/sh\nemmatest:x:%s:%s::%s:/bin/sh\n", me.Uid, me.Gid, nova, me.Uid, me.Gid, nova)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	pm := fakeBin(t, bin, "podman", calls, `[ "$1" = images ] && echo aaaaaaaaaaaa1111; [ "$1" = ps ] && echo bbbbbbbbbbbb2222; true`, "HOME", "XDG_RUNTIME_DIR")
	dk := fakeBin(t, bin, "docker", calls, "true")
	env := []string{"DISK_GUARD_DO=images", "DISK_GUARD_UNITS=" + r.units, "DISK_GUARD_PASSWD=" + r.passwd,
		"DISK_GUARD_IMAGE_LOGINS=novatest", "DISK_GUARD_PODMAN=" + pm, "DISK_GUARD_DOCKER=" + dk}

	out := runGuard(t, append(env, "DISK_GUARD_DRY=1")...)
	assert.Contains(t, out, "WOULD podman image prune -a --filter until=168h as novatest: at most 1 images")
	assert.Contains(t, out, "WOULD podman image prune -a --filter until=168h as ghtest:")
	assert.Contains(t, out, "WOULD docker image prune")
	b, _ := os.ReadFile(calls) // ignored: written above
	assert.NotContains(t, string(b), "prune")

	out = runGuard(t, env...)
	b, err = os.ReadFile(calls)
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, "podman image prune -a -f --filter until=168h HOME="+nova+" XDG_RUNTIME_DIR=", out)
	assert.Contains(t, s, "podman image prune -a -f --filter until=168h HOME="+r.home+" XDG_RUNTIME_DIR=/run/nova-runner/"+me.Uid+"\n", out)
	assert.Contains(t, s, "docker image prune -a -f --filter until=168h\n")
	assert.Equal(t, 2, strings.Count(s, "podman image prune"), "a login neither named nor a runner's was pruned: %s", s)
}

// The alert: over the warn line one DISK-TOP line names the largest directories and their owners, kept for the
// receipt; over the hold line ci-hold is written, and it stays until every mount is under the warn line.
func TestFunctionalDiskGuardAlertNamesTheTopAndHoldsCI(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	m, state := t.TempDir(), filepath.Join(t.TempDir(), "state")
	for i, n := range []string{"small", "big", "mid"} {
		put(t, filepath.Join(m, n, "f"), strings.Repeat("x", []int{1, 3, 2}[i]<<20))
	}
	run := func(pct int, extra ...string) string {
		return runGuard(t, append([]string{"DISK_GUARD_DO=alert", "DISK_GUARD_MOUNTS=" + m, "DISK_GUARD_TOP=2",
			fmt.Sprintf("DISK_GUARD_USED_PCT=%s=%d", m, pct), "DISK_GUARD_STATE=" + state}, extra...)...)
	}
	me, err := user.Current()
	require.NoError(t, err)

	out := run(80)
	assert.NotContains(t, out, "DISK-TOP")
	assert.False(t, exists(filepath.Join(state, "top")))

	out = run(86)
	assert.Regexp(t, `DISK-TOP \S+ `+m+` 86%: [0-9.]+G `+filepath.Join(m, "big")+` \(`+me.Username+`\), [0-9.]+G `+filepath.Join(m, "mid")+` \(`, out)
	assert.NotContains(t, out, filepath.Join(m, "small"))
	assert.True(t, exists(filepath.Join(state, "top")))
	assert.False(t, exists(filepath.Join(state, "ci-hold")))

	out = run(91, "DISK_GUARD_DRY=1")
	assert.Contains(t, out, "WOULD-HOLD")
	assert.False(t, exists(filepath.Join(state, "ci-hold")), "a dry run wrote the hold")

	out = run(91)
	assert.Contains(t, out, "DISK-HOLD ")
	assert.True(t, exists(filepath.Join(state, "ci-hold")))
	run(87)
	assert.True(t, exists(filepath.Join(state, "ci-hold")), "the hold went between the lines")
	out = run(84)
	assert.Contains(t, out, "DISK-HOLD-LIFTED")
	assert.False(t, exists(filepath.Join(state, "ci-hold")))
	assert.False(t, exists(filepath.Join(state, "top")))
}

// The site builds: the linked ones and the two newest others are kept, every other one is named, none removed.
func TestFunctionalSitesKeepOnlyProposes(t *testing.T) {
	t.Parallel()
	guardLinux(t)
	www := t.TempDir()
	sites := filepath.Join(www, "virtualgo-sites")
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for i, n := range []string{"b0-v20", "b1", "b2", "b3", "b4", "b5-live"} {
		p := filepath.Join(sites, n)
		put(t, filepath.Join(p, "index.html"), "x")
		at := base.Add(time.Duration(i) * 24 * time.Hour)
		require.NoError(t, os.Chtimes(p, at, at))
	}
	require.NoError(t, os.Symlink(filepath.Join(sites, "b5-live"), filepath.Join(www, "virtualgo.net")))
	require.NoError(t, os.Symlink(filepath.Join(sites, "b0-v20"), filepath.Join(www, "virtualgo-v20")))
	out, err := exec.Command("bash", "roles/health/files/nova-sites-keep", sites, www).CombinedOutput()
	require.NoError(t, err, string(out))
	s := string(out)
	assert.Contains(t, s, "SITES-KEEP "+filepath.Join(sites, "b5-live")+" (linked: virtualgo.net)")
	assert.Contains(t, s, "SITES-KEEP "+filepath.Join(sites, "b0-v20")+" (linked: virtualgo-v20)")
	assert.Contains(t, s, "SITES-KEEP "+filepath.Join(sites, "b4")+" (newest 1 of 2)")
	assert.Contains(t, s, "SITES-KEEP "+filepath.Join(sites, "b3")+" (newest 2 of 2)")
	assert.Contains(t, s, "WOULD "+filepath.Join(sites, "b2")+" ")
	assert.Contains(t, s, "WOULD "+filepath.Join(sites, "b1")+" ")
	assert.Contains(t, s, "builds=6 keep=4 would=2 ")
	for _, n := range []string{"b0-v20", "b1", "b2", "b3", "b4", "b5-live"} {
		assert.True(t, exists(filepath.Join(sites, n)), "%s removed", n)
	}
}
