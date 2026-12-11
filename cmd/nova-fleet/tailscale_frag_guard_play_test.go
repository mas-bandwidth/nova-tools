package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// tailscale_frag_guard_play_test.go: the IPv6 fragment guard is the tailscale role's, on every Linux machine (a WSL one,
// and one whose firewall is left as it is, too), dropping fragments at prerouting -450, ahead of conntrack's defrag, with
// only the loopback and the tailnet interface exempt; nft checks the file before it is installed, the unit loads it
// before the network at boot, and the kernel's table is read back.

const fragGuardFile = "roles/tailscale/tasks/frag-guard.yml"

func tailscaleDefaults(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("roles/tailscale/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	return d
}

func TestFragGuardRunsOnEveryLinuxMachineBeforeTheFirewallIsLeft(t *testing.T) {
	t.Parallel()
	tasks := roleFileTasks(t, "roles/tailscale/tasks/firewall.yml")
	guard := taskIndex(tasks, "the IPv6 fragment guard (Linux)")
	left := taskIndex(tasks, "the firewall is wanted")
	require.GreaterOrEqual(t, guard, 0)
	assert.Less(t, guard, left, "a WSL machine and one with nova_firewall false get the guard too")
	assert.Equal(t, "frag-guard.yml", tasks[guard]["ansible.builtin.include_tasks"])
	assert.Contains(t, asText(tasks[guard]["when"]), "== 'Linux'")
	d := tailscaleDefaults(t)
	assert.Equal(t, true, d["nova_ipv6_frag_guard"])
	assert.Equal(t, []any{"lo", "tailscale0"}, d["nova_ipv6_frag_guard_exempt"])
}

func TestFragGuardDropsFragmentsBeforeDefrag(t *testing.T) {
	t.Parallel()
	file := roleTask(t, fragGuardFile, "the guard's table")["ansible.builtin.copy"].(map[string]any)
	content := asText(file["content"])
	assert.Contains(t, content, "type filter hook prerouting priority -450; policy accept;", "conntrack's defrag is -400")
	assert.Contains(t, content, "exthdr frag exists counter drop")
	assert.Less(t, strings.Index(content, "iifname {"), strings.Index(content, "exthdr frag exists"), "the exempt interfaces are accepted first")
	assert.Less(t, strings.Index(content, "delete table ip6 nova_frag_guard"), strings.Index(content, "table ip6 nova_frag_guard {"),
		"a reload replaces the table in one transaction")
	assert.Equal(t, "/usr/sbin/nft -c -f %s", file["validate"])

	unit := asText(roleTask(t, fragGuardFile, "the unit that loads it at boot")["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, unit, "Before=network-pre.target")
	assert.Contains(t, unit, "DefaultDependencies=no")
	assert.Contains(t, unit, "WantedBy=multi-user.target")

	svc := roleTask(t, fragGuardFile, "the unit, enabled")["ansible.builtin.systemd_service"].(map[string]any)
	assert.Equal(t, true, svc["enabled"])
	assert.Contains(t, asText(svc["state"]), "'restarted' if (fg_file is changed or fg_unit is changed)")

	read := roleTask(t, fragGuardFile, "the kernel drops fragments before defrag")
	that := anyList(read["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, that, "'hook prerouting priority -450' in fg_live.stdout")
	assert.Contains(t, asText(read["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "run: sudo systemctl restart nova-ipv6-frag-guard.service")
	assert.Contains(t, asText(roleTask(t, fragGuardFile, "the guard's receipt")["ansible.builtin.debug"].(map[string]any)["msg"]), "WOULD-SET")
}
