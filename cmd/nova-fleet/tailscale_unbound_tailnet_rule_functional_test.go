//go:build functional

package main

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The firewall's filter, as the role writes it with the default ranges, run by bash on `ufw show added` output: it
// names the rules from the tailnet's range on no interface, and only those.
func TestFunctionalFirewallFindsOnlyUnboundTailnetRules(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	filter := asText(roleTask(t, "roles/tailscale/tasks/firewall.yml", "the address this run came in on")["ansible.builtin.set_fact"].(map[string]any)["fw_unbound_tailnet"])
	var cidrs []string
	for _, c := range tailscaleDefaults(t)["nova_firewall_tailnet_cidrs"].([]any) {
		cidrs = append(cidrs, regexp.QuoteMeta(c.(string)))
	}
	filter = regexp.MustCompile(`\{\{ nova_firewall_tailnet_cidrs [^}]*\}\}`).ReplaceAllString(strings.TrimSpace(filter), strings.Join(cidrs, "|"))
	cmd := exec.Command(bash, "-c", filter)
	cmd.Stdin = strings.NewReader(strings.Join([]string{
		"Added user rules (see 'ufw status' for running firewall):",
		"ufw allow in on tailscale0",
		"ufw allow 41641/udp",
		"ufw allow from 100.64.0.0/10 comment 'tailnet v4'",
		"ufw allow proto tcp from 100.64.0.0/10 to any port 22",
		"ufw allow in on tailscale0 from 100.64.0.0/10",
		"ufw allow in on eno2 proto udp from 10.0.0.0/24",
		"ufw allow from fd7a:115c:a1e0::/48",
		"ufw allow from 100.64.0.0/100",
	}, "\n") + "\n")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, "from 100.64.0.0/10\nproto tcp from 100.64.0.0/10 to any port 22\nfrom fd7a:115c:a1e0::/48\n", string(out))
}
