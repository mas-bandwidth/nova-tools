package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nexus_bwrap_apparmor_play_test.go is the structural half of the nexus-bwrap-apparmor play: one root-owned bwrap at
// a fixed path, whose profile allows userns to that path alone and stacks a walled profile, which denies it, onto
// everything bwrap runs; every other nexus-bwrap profile is removed; the chain is checked root's; the sysctl is never
// touched.

const nbwRole = "roles/nexus-bwrap-apparmor"

// nbwName is drivers/claude/src/tools.ts appArmorProfile's name for a bwrap path.
func nbwName(path string) string {
	h := sha256.Sum256([]byte(path))
	return "nexus-bwrap-" + hex.EncodeToString(h[:])[:16]
}

func nbwRules(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(nbwRole + "/templates/nexus-bwrap.j2")
	require.NoError(t, err)
	var rules []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rules = append(rules, l)
		}
	}
	return rules
}

// The default folder is root's and fixed, never under a login's home, and its name is the one nexus's driver gives.
func TestNexusBwrapIsOneRootOwnedPath(t *testing.T) {
	t.Parallel()
	d, err := os.ReadFile(nbwRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "nova_nexus_bwrap_dir: /usr/local/libexec/nexus/sandbox\n")
	assert.NotContains(t, string(d), "github_runner_home")
	assert.NotContains(t, string(d), ".cache/nexus-ci")
	assert.Len(t, nbwName("/usr/local/libexec/nexus/sandbox/bwrap/bwrap"), len("nexus-bwrap-")+16)
}

// userns for bwrap's own path; everything it runs is stacked with a walled profile that denies it; no other exec rule.
func TestNexusBwrapProfileStacksAWalledProfile(t *testing.T) {
	t.Parallel()
	rules := nbwRules(t)
	walled := -1
	for i, r := range rules {
		if strings.HasPrefix(r, "profile {{ nbw_name }}-walled ") {
			walled = i
		}
	}
	require.Positive(t, walled)
	own, rest := rules[:walled], rules[walled:]
	assert.Contains(t, own, `profile {{ nbw_name }} "{{ nbw_path }}" flags=(attach_disconnected,mediate_deleted) {`)
	assert.Contains(t, own, "allow userns,")
	assert.Contains(t, own, "allow pix /** -> &{{ nbw_name }}//&{{ nbw_name }}-walled,")
	assert.Contains(t, rest, "audit deny userns,")
	assert.NotContains(t, rest, "allow userns,")
	assert.Contains(t, rest, "allow pix /** -> &{{ nbw_name }}-walled,")
	for _, r := range rules {
		assert.NotContains(t, r, "unconfined", "no unconfined profile: a child would leave the stack")
		assert.False(t, strings.HasPrefix(r, "allow all"), r)
	}
}

// The role installs root's copy, checks the chain, sets only kernel.apparmor_restrict_unprivileged_unconfined and
// requires ptrace_scope >= 2, removes every other nexus-bwrap profile (files and loaded ones, its own too when a guard or
// the chain fails) with no error swallowed, proves aa-exec onto it and an unprivileged unshare refused, and fails closed.
func TestNexusBwrapRoleRemovesTheOthersAndLeavesTheSysctl(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(nbwRole + "/tasks/main.yml")
	require.NoError(t, err)
	s := string(b)
	for _, bad := range []string{"sysctl -w", "ansible.posix.sysctl", "aa-disable", "aa-complain", "apparmor_restrict_unprivileged_userns = 0",
		"ptrace_scope =", "github_runner_home", "|| true"} {
		assert.NotContains(t, s, bad)
	}
	for _, want := range []string{
		"owner: root, group: root, mode: \"0755\"",
		"item.stat.uid == 0 and not item.stat.wgrp and not item.stat.woth",
		`patterns: "nexus-bwrap-*"`,
		"/sys/kernel/security/apparmor/.remove",
		"kernel.apparmor_restrict_unprivileged_unconfined = 1",
		"(nbw_ptrace | int(default=0)) >= 2",
		"argv: [aa-exec, -p,",
		"failed_when: nbw_aaexec.rc == 0",
		"ansible.builtin.fail:",
		`argv: [unshare, -Urn, "true"]`,
		"failed_when: nbw_unshare.rc == 0",
	} {
		assert.Contains(t, s, want)
	}
}
