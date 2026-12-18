//go:build functional

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nexus_bwrap_owned_functional_test.go runs roles/nexus-bwrap-apparmor/tasks/owned.yml on localhost through
// ansible-core, with bwrap paths in a temp dir: the guard passes a path whose every directory is a trusted uid's and
// writable by no one else, and refuses (naming it) one under a directory another uid owns or group/other may write.
// nexus_bwrap_apparmor_play_test.go is the structural half.

const nbwOwnedPlay = `- hosts: localhost
  connection: local
  gather_facts: false
  tasks:
    - ansible.builtin.include_tasks: "{{ owned }}"
    - ansible.builtin.debug: { msg: "NBW-GUARD-PASSED" }
`

func runNbwOwned(t *testing.T, paths []string, trusted []int) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; nexus_bwrap_apparmor_play_test.go still runs")
	}
	owned, err := filepath.Abs(nbwRole + "/tasks/owned.yml")
	require.NoError(t, err)
	dir := t.TempDir()
	play := filepath.Join(dir, "owned.yml")
	require.NoError(t, os.WriteFile(play, []byte(nbwOwnedPlay), 0o644))
	var profiles []map[string]string
	for _, p := range paths {
		profiles = append(profiles, map[string]string{"runner": "r", "path": p, "name": nbwName(p)})
	}
	vars, err := json.Marshal(map[string]any{"owned": owned, "nbw_profiles": profiles, "nova_nexus_bwrap_trusted_uids": trusted})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", string(vars), play)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A base whose own chain from / is closed to other logins, given the trusted uids; the test of the passing case needs
// one (a Linux /tmp is 1777, so there it is skipped, and the refusing cases still run).
func nbwClosedBase(t *testing.T, trusted []int) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for p := base; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		require.NoError(t, err)
		uid := fileUID(fi)
		ok := false
		for _, u := range trusted {
			ok = ok || u == uid
		}
		if !ok || (fi.Mode()&os.ModeSymlink == 0 && fi.Mode().Perm()&0o022 != 0) {
			t.Skipf("%s (uid %d, %v) is open to other logins, so no path under it can pass", p, uid, fi.Mode())
		}
		if p == "/" {
			return base
		}
	}
}

func TestFunctionalNexusBwrapGuardPassesAClosedPath(t *testing.T) {
	t.Parallel()
	trusted := []int{0, os.Getuid()}
	base := nbwClosedBase(t, trusted)
	sub := filepath.Join(base, "sdk", "sandbox", "bwrap")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	require.NoError(t, os.Chmod(filepath.Join(base), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "bwrap"), []byte("#!/bin/sh\n"), 0o755))
	out, err := runNbwOwned(t, []string{filepath.Join(sub, "bwrap")}, trusted)
	require.NoError(t, err, out)
	assert.Contains(t, out, "NBW-GUARD-PASSED")
}

// A part of the path that is not there yet (the runner login's home before useradd, the bwrap before nexus builds it)
// refuses: whoever makes it later owns it, so nothing can be judged.
func TestFunctionalNexusBwrapGuardRefusesAMissingPart(t *testing.T) {
	t.Parallel()
	trusted := []int{0, os.Getuid()}
	base := nbwClosedBase(t, trusted)
	missing := filepath.Join(base, "home", "ghrunner")
	p := filepath.Join(missing, ".cache", "nexus-ci", "r-1", "sandbox-build", "sandbox", "bwrap", "bwrap")
	require.NoError(t, os.MkdirAll(filepath.Join(base, "home"), 0o755))
	out, err := runNbwOwned(t, []string{p}, trusted)
	require.Error(t, err, out)
	assert.Contains(t, out, "NEXUS-BWRAP REFUSED host=localhost")
	assert.Contains(t, out, missing+" (missing", "the first missing part is named")
	assert.NotContains(t, out, "NBW-GUARD-PASSED")
}

// The vision shape: a runner login's home (here a uid the guard does not trust) holds the path.
func TestFunctionalNexusBwrapGuardRefusesAPathUnderAnUntrustedOwner(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	p := filepath.Join(base, "nexus-ci", "vision-1", "sandbox-build", "sandbox", "bwrap", "bwrap")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	out, err := runNbwOwned(t, []string{p}, []int{0})
	require.Error(t, err, out)
	assert.Contains(t, out, "NEXUS-BWRAP REFUSED host=localhost")
	assert.Contains(t, out, base+" (", "the first untrusted directory is named")
	assert.NotContains(t, out, "NBW-GUARD-PASSED")
}

// A directory group or other may write refuses the path below it even when its owner is trusted.
func TestFunctionalNexusBwrapGuardRefusesAWritableDirectory(t *testing.T) {
	t.Parallel()
	trusted := []int{0, os.Getuid()}
	base := nbwClosedBase(t, trusted)
	open := filepath.Join(base, "open")
	p := filepath.Join(open, "sandbox", "bwrap", "bwrap")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.Chmod(open, 0o777))
	out, err := runNbwOwned(t, []string{p}, trusted)
	require.Error(t, err, out)
	assert.Contains(t, out, "NEXUS-BWRAP REFUSED host=localhost")
	assert.Contains(t, out, open+" (", "the writable directory is named")
	assert.NotContains(t, out, "NBW-GUARD-PASSED")
}

// amd-3's drift lane, 2026-12-17: the walk ends at the bwrap file itself, so a closed chain holding a bwrap any login
// may rewrite is refused too, naming the file.
func TestFunctionalNexusBwrapGuardRefusesAWritableBwrapFile(t *testing.T) {
	t.Parallel()
	trusted := []int{0, os.Getuid()}
	base := nbwClosedBase(t, trusted)
	p := filepath.Join(base, "sandbox", "bwrap", "bwrap")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.Chmod(p, 0o757))
	out, err := runNbwOwned(t, []string{p}, trusted)
	require.Error(t, err, out)
	assert.Contains(t, out, "NEXUS-BWRAP REFUSED host=localhost")
	assert.Contains(t, out, p+" (", "the writable bwrap file is named")
	assert.NotContains(t, out, "NBW-GUARD-PASSED")
}

func fileUID(fi os.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}
