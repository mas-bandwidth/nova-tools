package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// On a Mac the programs the machine serves the tailnet with are allowed before the application firewall goes on, a
// missing one stops the run before it does, and a LaunchDaemon allows them again at boot and hourly.
func TestMacFirewallAllowsTheServicesBeforeItGoesOn(t *testing.T) {
	t.Parallel()
	const file = "roles/tailscale/tasks/firewall.yml"
	tasks := roleFileTasks(t, file)
	idx := func(n string) int { i := taskIndex(tasks, n); require.GreaterOrEqual(t, i, 0, n); return i }
	assert.Less(t, idx("the programs the firewall lets in (the list)"), idx("the programs, allowed now"))
	assert.Less(t, idx("the programs, allowed now"), idx("every program the list names is there"))
	assert.Less(t, idx("every program the list names is there"), idx("turned on"))
	list := tasks[idx("the programs the firewall lets in (the list)")]
	assert.Contains(t, asText(list["vars"].(map[string]any)["fw_mac_apps"]), "nova_firewall_mac_apps + (nova_services")
	plist := asText(tasks[idx("its LaunchDaemon (at boot and hourly)")]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, plist, "<key>RunAtLoad</key><true/>")
	assert.Contains(t, plist, "<key>StartInterval</key><integer>{{ nova_firewall_mac_apps_interval }}</integer>")
	apps := asText(tailscaleDefaults(t)["nova_firewall_mac_apps"])
	assert.Contains(t, apps, "'/opt/homebrew/opt/postgresql@' ~ (nova_pg_version | default('18')) ~ '/bin/postgres', '/opt/homebrew/opt/redis/bin/redis-server'")
	assert.Contains(t, apps, "if inventory_hostname in (groups['services'] | default([])) else []", "the store and bus on the services machine only")
}
