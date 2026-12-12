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

// The role checks the whole chain, never touches the sysctl, refuses a non-plain path and proves an unprivileged
// unshare is still refused after.
func TestSandboxAppArmorRoleChecksTheChainAndLeavesTheSysctl(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(nsaRole + "/tasks/main.yml")
	require.NoError(t, err)
	s := string(b)
	for _, bad := range []string{"sysctl -w", "sysctl:", "ansible.posix.sysctl", "aa-disable", "aa-complain", "/etc/sysctl"} {
		assert.NotContains(t, s, bad)
	}
	for _, want := range []string{
		"item.stat.uid == 0 and not item.stat.wgrp and not item.stat.woth", // every link of the chain is root's alone
		"not item.stat.islnk",
		"^/[A-Za-z0-9._/-]+$",
		`argv: [unshare, -Urn, "true"]`,
		"failed_when: nsa_unshare.rc == 0",
		`dest: "/etc/apparmor.d/{{ item.name }}"`,
		"product(['', '-walled'])",
		`contains: "^# nova-fleet sandbox-apparmor:"`, // only this play's own files are pruned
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
