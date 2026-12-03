package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// health_failed_units_test.go pins the health role's settling of failed units from the machine's own facts (hulk, vision,
// hetzner1/2, intel and space showed openipmi.service and systemd-networkd-wait-online.service failed, 2026-12-03).
func TestHealthFailedUnitsDecidedFromFactsNotNames(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/health/tasks/failed-units.yml")
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, "ls /dev/ipmi*", "no IPMI device")
	assert.Contains(t, s, "^ipmi_si ", "no ipmi_si module")
	assert.Contains(t, s, "(health_ipmi.stdout | trim) == ''", "openipmi is masked only without IPMI")
	assert.Contains(t, s, "health_nm | bool and not (health_networkd | bool)", "wait-online is masked only where NetworkManager owns the links")
	assert.Contains(t, s, "ExecStart={{ health_wait_exec }} --any", "networkd hosts wait for any link")
	assert.Contains(t, s, "99-nova-any.conf", "after netplan's generated drop-in")
	assert.Contains(t, s, "ExecStart=\n", "the generated ExecStart is replaced, not appended")
	assert.Contains(t, s, "reset-failed")
	assert.Contains(t, s, "(not-found|masked)$", "a ghost of a retired unit, or a masked one still failed from before")
	assert.Contains(t, s, "health_still_failed.stdout_lines | length == 0", "the run proves systemctl --failed is empty")
	for _, host := range []string{"hulk", "vision", "hetzner1", "space"} {
		assert.NotContains(t, s, host, "decided from facts, never by name")
	}
	task := roleTask(t, "roles/health/tasks/main.yml", "failed units settled by the machine's own facts (failed-units.yml)")
	assert.Equal(t, "nova_health_failed_units | bool", yamlText(task["when"]))
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "nova_health_failed_units: true")
}
