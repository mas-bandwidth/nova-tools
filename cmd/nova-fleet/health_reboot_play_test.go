package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The nightly drained reboot is the health role's on every Linux machine but WSL: the script, its busy patterns, a
// oneshot unit carrying the window and a timer at the machine's own minute inside it, turned off where it is not wanted.
func TestHealthInstallsTheNightlyDrainedReboot(t *testing.T) {
	t.Parallel()
	const file = "roles/health/tasks/main.yml"
	sw := roleTask(t, file, "the reboot's switch and minute")["ansible.builtin.set_fact"].(map[string]any)
	assert.Contains(t, asText(sw["health_reboot"]), "'microsoft' not in (ansible_facts['kernel'] | lower)", "not on WSL")
	at := asText(sw["health_reboot_at"])
	assert.Contains(t, at, "(groups['all'] | sort).index(inventory_hostname) * slot", "the whole inventory: -l never moves a machine's minute")
	assert.Contains(t, at, "span // ([nova_health_reboot_slots | int, groups['all'] | length] | max)", "distinct for up to that many machines")

	units := roleTask(t, file, "the reboot's unit and timer")
	text := ""
	for _, u := range units["loop"].([]any) {
		text += asText(u.(map[string]any)["content"])
	}
	assert.Contains(t, text, "ExecStart=/usr/local/sbin/nova-reboot-drained")
	assert.Contains(t, text, "Environment=NOVA_REBOOT_START_HOUR={{ nova_health_reboot_start_hour }}")
	assert.Contains(t, text, "OnCalendar=*-*-* {{ health_reboot_at }}:00 {{ nova_health_reboot_timezone }}")
	assert.Contains(t, text, "Environment=TZ={{ nova_health_reboot_timezone }}", "the script's window in the same zone")
	assert.Contains(t, text, "Persistent=false", "a night missed is not made up in the day")
	assert.Equal(t, "not health_reboot", asText(roleTask(t, file, "the reboot's timer, off")["when"]))

	b, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	d := map[string]any{}
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, true, d["nova_health_reboot"])
	assert.Equal(t, 2, d["nova_health_reboot_start_hour"])
	assert.Equal(t, 6, d["nova_health_reboot_end_hour"])
	assert.Equal(t, "America/New_York", d["nova_health_reboot_timezone"])
	assert.Equal(t, 32, d["nova_health_reboot_slots"])

	script, err := os.ReadFile("roles/health/files/nova-reboot-drained")
	require.NoError(t, err)
	assert.Contains(t, string(script), `REQUIRED=${NOVA_REBOOT_REQUIRED:-/var/run/reboot-required}`)
	assert.Contains(t, string(script), `grep -q 'Runner\.Worker'`)
}
