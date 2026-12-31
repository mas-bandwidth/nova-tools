package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// healthTask is the text of the health role's task of this name, up to the next task.
func healthTask(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	_, task, found := strings.Cut(string(b), "- name: "+name+"\n")
	require.True(t, found, name)
	task, _, _ = strings.Cut(task, "\n- name: ")
	return task
}

// The sweep of a tmpfs /tmp is part of the disk clean's /tmp: with /tmp taken out of nova_health_disk_clean_dirs it does
// not run (2026-12-31: it did, and took files an operator had switched the clean off to keep).
func TestHealthTmpSweepObeysTheCleanDirs(t *testing.T) {
	t.Parallel()
	assert.Contains(t, healthTask(t, "each login's leftovers in a tmpfs /tmp, swept now"), "'/tmp' in nova_health_disk_clean_dirs")
}

// The clean of old work clones in the login's home is held on the machines nova_health_disk_clean_work_hold_hosts names, so
// that a run without extra variables cannot switch it on there.
func TestHealthWorkCleanIsHeldPerMachine(t *testing.T) {
	t.Parallel()
	assert.Contains(t, healthTask(t, "the cleans' units and timers"),
		"nova_health_disk_clean_work | bool and inventory_hostname not in nova_health_disk_clean_work_hold_hosts and item.0.unit == 'nova-disk-clean'")
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\nnova_health_disk_clean_work_hold_hosts: [hetzner-2, hetzner-3]\n")
}
