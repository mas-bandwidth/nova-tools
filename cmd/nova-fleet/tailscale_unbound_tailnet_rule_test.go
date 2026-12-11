package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A ufw rule from the tailnet's range on no interface admits a packet claiming a tailnet source on every interface,
// the public one too, and adds nothing tailscale0's own rule does not. The firewall plans its deletion, deletes it
// with the rest of the set, and refuses one in nova_firewall_allow_in.
func TestFirewallDeletesTheTailnetRangeOnNoInterface(t *testing.T) {
	t.Parallel()
	const file = "roles/tailscale/tasks/firewall.yml"
	filter := asText(roleTask(t, file, "the address this run came in on")["ansible.builtin.set_fact"].(map[string]any)["fw_unbound_tailnet"])
	assert.Contains(t, filter, `grep -v -E '(^| )on '`, "a rule bound to an interface stays")
	assert.Contains(t, filter, "nova_firewall_tailnet_cidrs")
	assert.Contains(t, asText(roleTask(t, file, "what ufw has now")["ansible.builtin.shell"]), `want+=("unbound-tailnet:`)
	set := asText(roleTask(t, file, "ufw, set")["ansible.builtin.shell"])
	assert.Contains(t, set, "ufw show added | {{ fw_unbound_tailnet }} | while IFS= read -r r; do ufw delete allow $r; done")
	that := anyList(roleTask(t, file, "nova_firewall_allow_in is a list of ufw allow rules")["ansible.builtin.assert"].(map[string]any)["that"])
	require.Len(t, that, 3)
	assert.Contains(t, asText(that[2]), "reject('search', ' on ')")
	assert.Equal(t, []any{"100.64.0.0/10", "fd7a:115c:a1e0::/48"}, tailscaleDefaults(t)["nova_firewall_tailnet_cidrs"])
}
