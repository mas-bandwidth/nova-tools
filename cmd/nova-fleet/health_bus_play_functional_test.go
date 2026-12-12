//go:build functional && fleetplay

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// health_bus_play_functional_test.go runs the health play's bus steps with the real ansible-playbook under --check
// over testdata/health/bus-play.yml, with a stand-in nova-bus on PATH: an entry a hook dropped unread fails the run
// with a HEALTH FAIL line on the bus's machine (what health-watch pages on), after the summary names it; none fails
// nothing; a run without NOVA_BUS_REDIS says the bus was not read. No network, no Redis, no clock.

const busInventory = `fleet:
  hosts:
    store-1: {}
    bench-1: {}
  vars:
    ansible_connection: local
    ansible_python_interpreter: "{{ ansible_playbook_python }}"
services:
  hosts:
    store-1: {}
`

func runBusPlay(t *testing.T, dropped string, redis bool) (string, string) {
	t.Helper()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the health play's tests")
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	out := filepath.Join(dir, "dropped.out")
	require.NoError(t, os.WriteFile(out, []byte(dropped), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "nova-bus"), []byte("#!/bin/sh\n[ \"$1 $2 $3\" = 'dropped --since 2h' ] || exit 2\ncat '"+out+"'\n"), 0o755))
	inv := filepath.Join(dir, "inventory.yml")
	require.NoError(t, os.WriteFile(inv, []byte(busInventory), 0o644))
	summary := filepath.Join(dir, "summary.txt")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", inv, filepath.Join(fleet, "testdata", "health", "bus-play.yml"), "--check",
		"-e", "nova_health_summary_host=bench-1", "-e", "nova_health_summary_path="+summary)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "ANSIBLE_NOCOLOR=1", "ANSIBLE_ROLES_PATH="+filepath.Join(fleet, "roles"),
		"ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_REMOTE_TEMP="+filepath.Join(dir, "rtmp"), "TMPDIR="+dir, "NOVA_BUS_REDIS=")
	if redis {
		cmd.Env = append(cmd.Env, "NOVA_BUS_REDIS=127.0.0.1:1")
	}
	b, _ := cmd.CombinedOutput() // a drop makes the run's exit non-zero on purpose
	require.NoError(t, ctx.Err(), string(b))
	s, err := os.ReadFile(summary)
	require.NoError(t, err, string(b))
	return string(b), string(s)
}

func TestFunctionalHealthPagesOnABusDrop(t *testing.T) {
	t.Parallel()
	out, summary := runBusPlay(t, "DROPPED OK count=1 since=2026-12-12T00:00:00Z\n1797092769999-0\tnexus/victim\t1797092769480-0\tinvalid=re\thost-a\tre is not a message id of at most 64 bytes\n", true)
	assert.Contains(t, out, "BUS-DROPPED name=nexus/victim id=1797092769480-0 invalid=re")
	assert.Contains(t, out, "BUS dropped=1 window=2h")
	assert.Regexp(t, `fatal: \[[^]]*\]: FAILED! => \{.*"msg": "HEALTH FAIL store-1: bus entries dropped: 1 in the last 2h \(run: nova-bus dropped\)"`, out)
	assert.Contains(t, summary, "HEALTH FAIL store-1: bus entries dropped: 1 in the last 2h (run: nova-bus dropped)\n", "the summary was written first, and names it")
	assert.Contains(t, summary, "HEALTH bench-1 ok\n")
}

func TestFunctionalHealthQuietWithoutABusDrop(t *testing.T) {
	t.Parallel()
	out, summary := runBusPlay(t, "DROPPED OK count=0 since=2026-12-12T00:00:00Z\n", true)
	assert.Contains(t, out, "BUS dropped=0 window=2h")
	assert.NotContains(t, out, "HEALTH FAIL")
	assert.NotContains(t, out, "FAILED!")
	assert.NotContains(t, summary, "HEALTH FAIL")

	out, _ = runBusPlay(t, "DROPPED OK count=5 since=x\n", false)
	assert.Contains(t, out, "BUS dropped=? window=2h | bus not read: no NOVA_BUS_REDIS in the environment")
	assert.NotContains(t, out, "FAILED!", "a run without the bus fails nothing")
}

// A read that ran and failed (the bus down, the login refused) pages: a watch that cannot see drops says so.
func TestFunctionalHealthPagesWhenTheBusCannotBeRead(t *testing.T) {
	t.Parallel()
	out, summary := runBusPlay(t, "", true) // the stand-in prints nothing: no DROPPED OK line
	assert.Contains(t, out, "BUS dropped=? window=2h | bus not read: ")
	assert.Contains(t, out, `"msg": "HEALTH FAIL store-1: the bus was not read (run: nova-bus dropped)"`)
	assert.Contains(t, summary, "HEALTH FAIL store-1: the bus was not read (run: nova-bus dropped)\n")
}
