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

// roles/health/files/nova-devnull-guard: the real /dev/null reads as ok; a stand-in stat says what is at a path of the
// test's own (numbers: mode bits, device, uid:gid), and stand-ins for chown, chmod and mknod log what the guard asks of
// them (a test cannot make a device). Linux only: GNU stat for the real read, mv -T.

type devnullRig struct{ dir, path, calls, state string }

func newDevnullRig(t *testing.T) devnullRig {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("GNU stat and mv -T: Linux only")
	}
	d := t.TempDir()
	return devnullRig{dir: d, path: filepath.Join(d, "dev", "null"), calls: filepath.Join(d, "calls"), state: filepath.Join(d, "state", "last-heal")}
}

func (r devnullRig) run(t *testing.T, statSays, uidMap string, env ...string) (string, string, error) {
	t.Helper()
	bin := filepath.Join(r.dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	w := func(name, body string) string {
		p := filepath.Join(bin, name)
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/bash\n"+body+"\n"), 0o755))
		return p
	}
	stat := w("stat", "[ '"+statSays+"' = missing ] && exit 1; echo '"+statSays+"'")
	chown := w("chown", `echo "chown $*" >> `+r.calls)
	chmod := w("chmod", `echo "chmod $*" >> `+r.calls)
	mknod := w("mknod", `echo "mknod $*" >> `+r.calls+`; : > "$3"`)
	restorecon := w("restorecon", `echo "restorecon $*" >> `+r.calls)
	uid := filepath.Join(r.dir, "uid_map")
	require.NoError(t, os.WriteFile(uid, []byte(uidMap+"\n"), 0o644))
	_ = os.Remove(r.calls) // ignored: absent on the first run
	cmd := exec.Command("bash", "roles/health/files/nova-devnull-guard", r.path)
	cmd.Env = append(os.Environ(), append([]string{"DISK_NO_LOG=1", "DEVNULL_STAT=" + stat, "DEVNULL_CHOWN=" + chown,
		"DEVNULL_CHMOD=" + chmod, "DEVNULL_MKNOD=" + mknod, "DEVNULL_RESTORECON=" + restorecon, "DEVNULL_UIDMAP=" + uid, "DEVNULL_STATE=" + r.state}, env...)...)
	out, err := cmd.CombinedOutput()
	c, _ := os.ReadFile(r.calls) // ignored: no call leaves no file
	return string(out), string(c), err
}

const wholeMap = "         0          0 4294967295"

func TestFunctionalDevnullGuardRealIsOk(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("GNU stat: Linux only")
	}
	out, err := exec.Command("bash", "roles/health/files/nova-devnull-guard").CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Regexp(t, `^DEVNULL (ok|skipped) /dev/null`, string(out))
}

// git-robot, 2026-12-22: `cp -p <forgejo.db> /dev/null` as root left the device forgejo:forgejo 0644. The owner and mode
// go back (chown 0:0, chmod 0666, each its own call) and the heal is kept for the health run; a dry run only says so.
func TestFunctionalDevnullGuardPutsTheOwnerAndModeBack(t *testing.T) {
	t.Parallel()
	r := newDevnullRig(t)
	out, calls, err := r.run(t, "21a4 1,3 997:997", wholeMap, "DEVNULL_DRY=1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "WOULD-HEAL "+r.path+" was: 21a4 1,3 997:997")
	assert.Empty(t, calls)
	assert.NoFileExists(t, r.state)

	out, calls, err = r.run(t, "21a4 1,3 997:997", wholeMap)
	require.NoError(t, err, out)
	assert.Contains(t, out, "DEVNULL-HEALED "+r.path+" owner and mode put back (was: 21a4 1,3 997:997)")
	assert.Equal(t, "chown 0:0 -- "+r.path+"\nchmod 0666 -- "+r.path+"\n", calls)
	b, err := os.ReadFile(r.state)
	require.NoError(t, err)
	assert.Contains(t, string(b), "DEVNULL-HEALED "+r.path)

	out, _, err = r.run(t, "21b6 1,3 0:0", wholeMap)
	require.NoError(t, err, out)
	assert.Equal(t, "DEVNULL ok "+r.path+"\n", out)
}

// A regular file (a redirect after an rm) or nothing at the path: a new node is made beside it and renamed over it.
func TestFunctionalDevnullGuardReplacesAFileOrNothing(t *testing.T) {
	t.Parallel()
	for _, was := range []string{"81a4 0,0 0:0", "missing", "21b6 1,5 0:0"} { // a file, nothing, /dev/zero moved over it
		r := newDevnullRig(t)
		require.NoError(t, os.MkdirAll(filepath.Dir(r.path), 0o755))
		if was != "missing" {
			require.NoError(t, os.WriteFile(r.path, []byte("leaked\n"), 0o644))
		}
		out, calls, err := r.run(t, was, wholeMap)
		require.NoError(t, err, out)
		assert.Contains(t, out, "DEVNULL-HEALED "+r.path+" a new device node 1,3 root:root 0666 in place (was: "+was+")")
		assert.True(t, strings.HasPrefix(calls, "mknod -m 0666 "+filepath.Dir(r.path)+"/.nova-devnull."), calls)
		assert.Contains(t, calls, " c 1 3\nchown 0:0 -- ")
		assert.Contains(t, calls, "restorecon -- "+r.path+"\n", "the null device's SELinux label")
		assert.FileExists(t, r.state, "the heal was not kept for the health run")
		b, err := os.ReadFile(r.path)
		require.NoError(t, err)
		assert.Empty(t, b, "the new node was not renamed over the path")
		left, _ := filepath.Glob(filepath.Join(filepath.Dir(r.path), ".nova-devnull.*")) // ignored: a pattern of our own
		assert.Empty(t, left)
	}
}

// A directory or a link at the path is never entered or replaced: a DEVNULL-FAIL to look at by hand. In a user namespace
// (a container's /dev/null is the host's) nothing is changed.
func TestFunctionalDevnullGuardLeavesADirectoryAndAUserNamespace(t *testing.T) {
	t.Parallel()
	r := newDevnullRig(t)
	require.NoError(t, os.MkdirAll(r.path, 0o755))
	out, _, err := r.run(t, "41ed 0,0 0:0", wholeMap, "DEVNULL_DRY=1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "WOULD-FAIL "+r.path+" is a link or a directory")
	out, calls, err := r.run(t, "41ed 0,0 0:0", wholeMap)
	require.Error(t, err, out)
	assert.Contains(t, out, "DEVNULL-FAIL "+r.path)
	assert.Empty(t, calls)
	entries, _ := os.ReadDir(r.path) // ignored: made above
	assert.Empty(t, entries, "something was put inside the directory")

	r = newDevnullRig(t)
	out, calls, err = r.run(t, "21b6 1,3 65534:65534", "         0     100000      65536")
	require.NoError(t, err, out)
	assert.Contains(t, out, "DEVNULL skipped "+r.path+": a user namespace")
	assert.Empty(t, calls)
}
