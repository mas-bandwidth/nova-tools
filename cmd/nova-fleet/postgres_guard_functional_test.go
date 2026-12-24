//go:build functional

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// postgres_guard_functional_test.go runs the postgres role's stale-lock guard for macOS
// (roles/postgres/files/postgres-guard.sh) on a throwaway cluster made by initdb: a lock written before this boot whose
// pid another program has is set aside and the server starts; a running server, a lock of this boot, a clean stop and a
// server that starts while the guard looks are each left alone. The guard takes the boot time from PG_GUARD_BOOT, so
// nothing here needs a reboot.

// guardCluster is a cluster, and what its lock file said while the server ran.
type guardCluster struct {
	pgCluster
	lock  string
	pid   int
	began int64
}

func startGuardCluster(t *testing.T) guardCluster {
	t.Helper()
	c := guardCluster{pgCluster: startTrustCluster(t)}
	c.lock = filepath.Join(c.data, "postmaster.pid")
	b, err := os.ReadFile(c.lock)
	require.NoError(t, err)
	lines := strings.Split(string(b), "\n")
	require.Greater(t, len(lines), 3, string(b))
	c.pid, err = strconv.Atoi(strings.TrimSpace(lines[0]))
	require.NoError(t, err)
	c.began, err = strconv.ParseInt(strings.TrimSpace(lines[2]), 10, 64)
	require.NoError(t, err)
	return c
}

func (c guardCluster) stop(t *testing.T) {
	t.Helper()
	pgRun(t, c.bin+"/pg_ctl", "-D", c.data, "-m", "fast", "-w", "stop")
	require.NoFileExists(t, c.lock, "a clean stop leaves no lock")
}

// guard runs the guard as if the machine booted at boot, with first (when given) ahead of PATH. Its start command
// starts the cluster and leaves a mark, so a run that starts nothing is told from one that does.
func (c guardCluster) guard(t *testing.T, boot int64, first string) (out string, started bool) {
	t.Helper()
	script, err := filepath.Abs("roles/postgres/files/postgres-guard.sh")
	require.NoError(t, err)
	mark := filepath.Join(t.TempDir(), "started")
	start := fmt.Sprintf(`: >'%s'; '%s/pg_ctl' -D '%s' -l '%s.log' -w -o '-c listen_addresses=127.0.0.1 -c port=%s -c unix_socket_directories=%s' start >/dev/null`,
		mark, c.bin, c.data, c.data, c.port, c.socket)
	cmd := exec.Command("/bin/sh", script, c.data, "/bin/sh", "-c", start)
	cmd.Env = append(os.Environ(), "LC_ALL=C", fmt.Sprintf("PG_GUARD_BOOT=%d", boot))
	if first != "" {
		cmd.Env = append(cmd.Env, "PATH="+first+":"+os.Getenv("PATH"))
	}
	b, err := cmd.CombinedOutput()
	require.NoError(t, err, string(b))
	_, err = os.Stat(mark)
	return string(b), err == nil
}

// foreignPid is the pid of a live program that is no postgres, as macOS hands a dead server's pid out again.
func foreignPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) // ignored: the program is only a pid
	return cmd.Process.Pid
}

func (c guardCluster) writeLock(t *testing.T, pid int, began int64) string {
	t.Helper()
	text := fmt.Sprintf("%d\n%s\n%d\n%s\n%s\n127.0.0.1\n", pid, c.data, began, c.port, c.socket)
	require.NoError(t, os.WriteFile(c.lock, []byte(text), 0o600))
	c.dropAtEnd(t, text)
	return text
}

// dropAtEnd removes a lock this test made up before the cluster's own cleanup, whose pg_ctl signals the pid it reads.
func (c guardCluster) dropAtEnd(t *testing.T, text string) {
	t.Helper()
	t.Cleanup(func() {
		if b, err := os.ReadFile(c.lock); err == nil && string(b) == text {
			assert.NoError(t, os.Remove(c.lock))
		}
	})
}

func (c guardCluster) aside(t *testing.T) []string {
	t.Helper()
	m, err := filepath.Glob(c.lock + ".stale-*")
	require.NoError(t, err)
	return m
}

func TestFunctionalPostgresGuardLeavesARunningServer(t *testing.T) {
	t.Parallel()
	c := startGuardCluster(t)
	out, started := c.guard(t, c.began+100, "") // the lock looks older than the boot: the clock moved
	assert.Empty(t, out)
	assert.False(t, started)
	assert.FileExists(t, c.lock)
	assert.Empty(t, c.aside(t))
	_, err := c.try("postgres", "", "", "select 1")
	assert.NoError(t, err)
}

func TestFunctionalPostgresGuardStartsPastAStaleLockOnAReusedPid(t *testing.T) {
	t.Parallel()
	c := startGuardCluster(t)
	c.stop(t)
	pid := foreignPid(t)
	stale := c.writeLock(t, pid, c.began)
	refused, err := exec.Command(c.bin+"/postgres", "-D", c.data, "-p", c.port, "-k", c.socket).CombinedOutput()
	require.Error(t, err, "PostgreSQL refuses the lock by itself")
	require.Contains(t, string(refused), "already exists")

	out, started := c.guard(t, c.began+100, "")
	assert.True(t, started, out)
	assert.Contains(t, out, fmt.Sprintf("lock of pid %d was written before this boot", pid))
	assert.Contains(t, out, "start command exit 0")
	_, err = c.try("postgres", "", "", "select 1")
	assert.NoError(t, err, "the server is up")
	aside := c.aside(t)
	require.Len(t, aside, 1, "the lock is set aside, never deleted")
	kept, err := os.ReadFile(aside[0])
	require.NoError(t, err)
	assert.Equal(t, stale, string(kept))

	// the next power cut keeps the first lock too
	c.stop(t)
	c.writeLock(t, pid, c.began)
	_, started = c.guard(t, c.began+100, "")
	assert.True(t, started)
	assert.Len(t, c.aside(t), 2)
}

func TestFunctionalPostgresGuardLeavesALockOfThisBoot(t *testing.T) {
	t.Parallel()
	c := startGuardCluster(t)
	c.stop(t)
	lock := c.writeLock(t, foreignPid(t), c.began)
	for _, boot := range []int64{c.began - 100, c.began} {
		out, started := c.guard(t, boot, "")
		assert.Empty(t, out)
		assert.False(t, started)
	}
	kept, err := os.ReadFile(c.lock)
	require.NoError(t, err)
	assert.Equal(t, lock, string(kept))
	assert.Empty(t, c.aside(t))
}

func TestFunctionalPostgresGuardLeavesACleanlyStoppedDatabaseStopped(t *testing.T) {
	t.Parallel()
	c := startGuardCluster(t)
	c.stop(t)
	out, started := c.guard(t, c.began+100, "")
	assert.Empty(t, out)
	assert.False(t, started)
	assert.NoFileExists(t, c.lock)
}

func TestFunctionalPostgresGuardGivesBackTheLockOfAServerThatStartsInBetween(t *testing.T) {
	t.Parallel()
	c := startGuardCluster(t)
	c.stop(t)
	c.writeLock(t, foreignPid(t), c.began)
	// mv, the first time: a server's new lock is there by the time the guard moves it
	fresh := fmt.Sprintf("%d\n%s\n%d\n", foreignPid(t), c.data, c.began+200)
	c.dropAtEnd(t, fresh)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fresh"), []byte(fresh), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mv"), []byte(fmt.Sprintf(
		"#!/bin/sh\n[ -e '%[1]s/done' ] || { : >'%[1]s/done'; /bin/cp '%[1]s/fresh' '%[2]s'; }\nexec /bin/mv \"$@\"\n", dir, c.lock)), 0o755))
	out, started := c.guard(t, c.began+100, dir)
	assert.Contains(t, out, "a server just started; its lock was put back")
	assert.False(t, started)
	kept, err := os.ReadFile(c.lock)
	require.NoError(t, err)
	assert.Equal(t, fresh, string(kept))
	assert.Empty(t, c.aside(t))
}
