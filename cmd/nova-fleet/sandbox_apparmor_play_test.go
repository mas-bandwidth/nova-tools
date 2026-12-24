package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sandbox_apparmor_play_test.go is the structural half of the sandbox-apparmor play: the profile allows userns to one
// quoted root-owned path and stacks a walled profile that denies it onto everything that path runs; every path in the
// chain is checked root's and writable by no one else before a profile is written; the sysctl is never touched, and an
// unprivileged unshare is proven still refused after.

const nsaRole = "roles/sandbox-apparmor"

func nsaRules(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(nsaRole + "/templates/nova-sandbox.j2")
	require.NoError(t, err)
	var rules []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rules = append(rules, l)
		}
	}
	return rules
}

// The binary's profile is the only one with userns; the walled one, stacked on everything it runs, denies it, and
// neither has any other exec rule.
func TestSandboxAppArmorProfileAllowsUsernsToTheBinaryOnly(t *testing.T) {
	t.Parallel()
	rules := nsaRules(t)
	walled := -1
	for i, r := range rules {
		if strings.HasPrefix(r, "profile {{ nsa_name }}-walled ") {
			walled = i
		}
	}
	require.Positive(t, walled, "a walled profile follows the binary's")
	binary, rest := rules[:walled], rules[walled:]
	assert.Contains(t, binary, `profile {{ nsa_name }} "{{ nsa_path }}" flags=(attach_disconnected,mediate_deleted) {`, "attached to one quoted path, never a pattern")
	assert.Contains(t, binary, "allow userns,")
	assert.Contains(t, binary, `allow "{{ nsa_path }}" ix,`, "the binary's own hidden child keeps the profile")
	assert.Contains(t, binary, "allow pix /** -> &{{ nsa_name }}//&{{ nsa_name }}-walled,", "everything else it runs is stacked with the walled profile")
	assert.Contains(t, rest, "audit deny userns,")
	assert.NotContains(t, rest, "allow userns,")
	assert.Contains(t, rest, "allow pix /** -> &{{ nsa_name }}-walled,")
	for _, r := range rules {
		if strings.Contains(r, " ux") || strings.Contains(r, "Ux") || strings.Contains(r, "unconfined") || strings.HasPrefix(r, "allow all") {
			t.Errorf("rule %q would let a child leave the stack", r)
		}
		if f := strings.Fields(strings.TrimSuffix(r, ",")); len(f) >= 2 && f[0] == "allow" && slices.ContainsFunc(f[1:], isExecPerm) {
			assert.True(t, strings.HasPrefix(r, "allow pix ") || r == `allow "{{ nsa_path }}" ix,`, "the only exec rules: %q", r)
		}
	}
}

// The role fails closed: it sets only kernel.apparmor_restrict_unprivileged_unconfined (never the userns sysctl itself),
// requires ptrace_scope at 2 or more, checks the whole chain, unloads every profile of its own that no passing path
// names (and proves it gone, with no error swallowed), proves aa-exec onto each loaded profile is refused and an
// unprivileged unshare too.
func TestSandboxAppArmorRoleFailsClosed(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(nsaRole + "/tasks/main.yml")
	require.NoError(t, err)
	s := string(b)
	for _, bad := range []string{"sysctl -w", "ansible.posix.sysctl", "aa-disable", "aa-complain", "apparmor_restrict_unprivileged_userns = 0",
		"apparmor_restrict_unprivileged_userns=0", "ptrace_scope =", "|| true"} {
		assert.NotContains(t, s, bad)
	}
	for _, want := range []string{
		"kernel.apparmor_restrict_unprivileged_unconfined = 1",
		"/etc/sysctl.d/60-nova-sandbox-apparmor.conf",
		"(nsa_ptrace | int(default=0)) >= 2",
		"rejectattr('stat.uid', 'equalto', 0)",
		"selectattr('stat.wgrp')",
		"selectattr('stat.woth')",
		"selectattr('stat.islnk')",
		"argv: [aa-exec, -p,",
		"failed_when: nsa_aaexec.rc == 0",
		`argv: [unshare, -Urn, "true"]`,
		"failed_when: nsa_unshare.rc == 0",
		`! grep -q "^$name\(-walled\)\? (" /sys/kernel/security/apparmor/profiles`,
		`contains: "^# nova-fleet sandbox-apparmor:"`,
		"ansible.builtin.fail:",
	} {
		assert.Contains(t, s, want)
	}
	tmpl, err := os.ReadFile(nsaRole + "/templates/nova-sandbox.j2")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(tmpl), "# nova-fleet sandbox-apparmor:"), "the marker the prune looks for")
	d, err := os.ReadFile(nsaRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "- /opt/nova/bin/nova-sandbox")
	assert.Contains(t, string(d), "- /opt/nova/trial/bin/nova-sandbox")
	for _, l := range strings.Split(string(d), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			assert.NotContains(t, l, ".local/bin", "a login-owned copy is never profiled")
		}
	}
}

// isExecPerm says whether an AppArmor rule word is an exec permission (ix, px, pix, cx, ux and their kin).
func isExecPerm(w string) bool {
	switch strings.ToLower(strings.TrimSuffix(w, ",")) {
	case "ix", "px", "pix", "cx", "cix", "ux", "x":
		return true
	}
	return false
}
