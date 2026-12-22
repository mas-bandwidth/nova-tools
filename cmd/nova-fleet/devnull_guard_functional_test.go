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
// test's own, and stand-ins for chown/chmod and mknod log what the guard asks of them (a test cannot make a device).

func runDevnull(t *testing.T, path, statSays string, env ...string) (string, string, error) {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	w := func(name, body string) string {
		p := filepath.Join(bin, name)
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/bash\n"+body+"\n"), 0o755))
		return p
	}
	stat := w("stat", "echo '"+statSays+"'")
	fix := w("fix", `echo "fix $*" >> `+calls)
	mknod := w("mknod", `echo "mknod $*" >> `+calls+`; : > "$3"`)
	cmd := exec.Command("bash", "roles/health/files/nova-devnull-guard", path)
	cmd.Env = append(os.Environ(), append([]string{"DISK_NO_LOG=1", "DEVNULL_STAT=" + stat, "DEVNULL_FIX=" + fix,
		"DEVNULL_MKNOD=" + mknod}, env...)...)
	out, err := cmd.CombinedOutput()
	c, _ := os.ReadFile(calls) // ignored: no call leaves no file
	return string(out), string(c), err
}

func TestFunctionalDevnullGuardRealIsOk(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("GNU stat: Linux only")
	}
	out, err := exec.Command("bash", "roles/health/files/nova-devnull-guard").CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, "DEVNULL ok /dev/null\n", string(out))
}

// git-robot, 2026-12-22: `cp -p <forgejo.db> /dev/null` as root left the device forgejo:forgejo 0644. The owner and mode
// go back; a dry run only says so; anything but the device is replaced by a new node renamed over it.
func TestFunctionalDevnullGuardPutsItBack(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "null")
	require.NoError(t, os.WriteFile(p, []byte("leaked\n"), 0o644))

	out, calls, err := runDevnull(t, p, "character special file 1,3 forgejo:forgejo 644", "DEVNULL_DRY=1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "WOULD-HEAL "+p+" was: character special file 1,3 forgejo:forgejo 644")
	assert.Empty(t, calls)

	out, calls, err = runDevnull(t, p, "character special file 1,3 forgejo:forgejo 644")
	require.NoError(t, err, out)
	assert.Contains(t, out, "DEVNULL-HEALED "+p+" owner and mode put back")
	assert.Equal(t, "fix root:root -- "+p+"\nfix 0666 -- "+p+"\n", calls)

	out, calls, err = runDevnull(t, p, "regular file 0,0 root:root 644")
	require.NoError(t, err, out)
	assert.Contains(t, out, "DEVNULL-HEALED "+p+" a new device node 1,3 root:root 0666 in place (was: regular file 0,0 root:root 644)")
	assert.True(t, strings.HasPrefix(calls, "mknod -m 0666 "+filepath.Dir(p)+"/.nova-devnull."), calls)
	assert.Contains(t, calls, " c 1 3\n")
	b, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Empty(t, b, "the new node was not renamed over the path")
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".nova-devnull.*")) // ignored: a pattern of our own
	assert.Empty(t, left)

	out, _, err = runDevnull(t, p, "character special file 1,3 root:root 666")
	require.NoError(t, err, out)
	assert.Equal(t, "DEVNULL ok "+p+"\n", out)
}
