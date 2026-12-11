package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tailscale_wsl_firewall_play_test.go: a WSL machine whose node is Windows's is no longer left unfirewalled. Windows
// blocks inbound to WSL's VM but the tailnet, its sshd rule is scoped to the tailnet, the distro drops input but the
// tailnet, loopback, replies and ICMPv6; --check reads and diffs only; a run arms a dead-man's switch before any change
// and keeps the change only once the control node logs in again on a new connection and claims the decision.

const wslFirewallFile = "roles/tailscale/tasks/firewall-wsl.yml"

func TestWSLFirewallIsIncludedBeforeTheFirewallIsLeft(t *testing.T) {
	t.Parallel()
	tasks := roleFileTasks(t, "roles/tailscale/tasks/firewall.yml")
	inc := taskIndex(tasks, "the firewall of a WSL machine whose node is Windows's")
	require.GreaterOrEqual(t, inc, 0)
	assert.Less(t, inc, taskIndex(tasks, "the firewall is wanted"), "before the end_host that leaves a WSL machine")
	assert.Contains(t, asText(tasks[inc]["when"]), "ts_wsl_win")
	assert.Contains(t, asText(tasks[inc]["when"]), "nova_firewall | bool")
	d := tailscaleDefaults(t)
	assert.Equal(t, "{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}", d["nova_wsl_vmcreator"])
	assert.Equal(t, "WSL sshd", d["nova_wsl_sshd_rule"])
}

func TestWSLFirewallClosesWindowsAndTheDistroButTheTailnet(t *testing.T) {
	t.Parallel()
	argv := anyList(roleTask(t, wslFirewallFile, "Windows, closed to all but the tailnet")["ansible.builtin.command"].(map[string]any)["argv"])
	set := asText(argv[len(argv)-1])
	for _, want := range []string{"Set-NetFirewallHyperVVMSetting -Name $id -DefaultInboundAction Block",
		"New-NetFirewallHyperVRule -Name 'nova-wsl-tailnet'", "-Direction Inbound -VMCreatorId $id -RemoteAddresses $cidrs -Action Allow",
		"Get-NetFirewallRule -DisplayName '{{ nova_wsl_sshd_rule }}' -ErrorAction SilentlyContinue | Set-NetFirewallRule -RemoteAddress $cidrs"} {
		assert.Contains(t, set, want)
	}
	assert.Less(t, strings.Index(set, "nova-wsl-tailnet"), strings.Index(set, "-DefaultInboundAction Block"), "the tailnet is admitted before the default closes")

	nft := asText(roleTask(t, wslFirewallFile, "the distro's input chain, as it should be")["ansible.builtin.set_fact"].(map[string]any)["wfw_nft_content"])
	for _, want := range []string{"type filter hook input priority 0; policy drop;", `iifname { "lo", "loopback0" } accept`, "ip saddr 127.0.0.0/8 accept", "ct state established,related accept",
		"{{ 'ip6' if ':' in c else 'ip' }} saddr {{ c }} accept", "meta l4proto ipv6-icmp accept"} {
		assert.Contains(t, nft, want)
	}
	plan := roleTask(t, wslFirewallFile, "the distro's input chain, compared")
	assert.Equal(t, true, plan["check_mode"], "compared, never written, by the plan")
	assert.Equal(t, "/usr/sbin/nft -c -f %s", plan["ansible.builtin.copy"].(map[string]any)["validate"])
}

func TestWSLFirewallChangesOnlyUnderTheDeadMansSwitch(t *testing.T) {
	t.Parallel()
	tasks := roleFileTasks(t, wslFirewallFile)
	order := func(n string) int { i := taskIndex(tasks, n); require.GreaterOrEqual(t, i, 0, n); return i }
	assert.Less(t, order("the revert (the settings as they were)"), order("the dead-man's switch, armed"))
	assert.Less(t, order("the dead-man's switch, armed"), order("Windows, closed to all but the tailnet"))
	assert.Less(t, order("the chain loaded"), order("the old connection dropped"))
	assert.Less(t, order("the old connection dropped"), order("the control node logs in again on a new connection"))
	assert.Less(t, order("the control node logs in again on a new connection"), order("the decision, claimed by the play"))
	revert := asText(roleTask(t, wslFirewallFile, "the revert (the settings as they were)")["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, revert, "-DefaultInboundAction {{ wfw_have.DEFAULT_IN | default('Allow') }}")
	assert.Contains(t, revert, "nft delete table inet nova_wsl_input")
	armed := roleTask(t, wslFirewallFile, "the dead-man's switch, armed")
	argv := anyList(armed["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, asText(argv[2]), `if mkdir "$2/decided" 2>/dev/null; then sh "$2/revert"`, "whichever side makes the directory decides")
	assert.Equal(t, 0, armed["poll"], "detached, as sshd.yml's switch")
	assert.Less(t, order("the control node logs in again on a new connection"), order("Windows reaches WSL's sshd on 127.0.0.1"))
	assert.Less(t, order("Windows reaches WSL's sshd on 127.0.0.1"), order("the decision, claimed by the play"))
	probe := anyList(roleTask(t, wslFirewallFile, "Windows reaches WSL's sshd on 127.0.0.1")["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, asText(probe[len(probe)-1]), "ConnectAsync('127.0.0.1', {{ github_runner_wsl_sshd_port | default(22) | int }})", "the watchdog's own probe")
	assert.Contains(t, asText(roleTask(t, wslFirewallFile, "the decision, claimed by the play")["when"]), "(wfw_probe.rc | default(1)) == 0")
	assert.Contains(t, revert, "Set-NetFirewallHyperVRule -Name nova-wsl-tailnet -RemoteAddresses {{ wfw_have.HVRULE.split(';')[0] }}", "a rule that was there gets its ranges back")
	assert.Contains(t, asText(roleTask(t, wslFirewallFile, "the decision, claimed by the play")["ansible.builtin.command"]), "mkdir /var/tmp/nova-wsl-firewall/{{ wfw_run }}/decided")
	assert.Contains(t, asText(roleTask(t, wslFirewallFile, "kept, or put back")["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "FIREWALL ROLLED-BACK")
	assert.Equal(t, "ansible_check_mode", asText(roleTask(t, wslFirewallFile, "the change a run would make (--check)")["when"]))
}
