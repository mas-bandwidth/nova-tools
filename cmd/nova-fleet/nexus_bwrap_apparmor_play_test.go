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

// nexus_bwrap_apparmor_play_test.go is the structural half of the nexus-bwrap-apparmor play: the profile name is the
// one nexus's driver computes (sha256 of the path, 16 hex), the text is only userns on one quoted path, and the role
// never touches the sysctl that lifts the restriction for every program.

const nbwRole = "roles/nexus-bwrap-apparmor"

// nbwName is drivers/claude/src/tools.ts appArmorProfile's name for a bwrap path.
func nbwName(path string) string {
	h := sha256.Sum256([]byte(path))
	return "nexus-bwrap-" + hex.EncodeToString(h[:])[:16]
}

// Two profiles nexus's driver wrote on amd-1 (2026-11-15) give the name the play must reproduce, so a runner whose
// driver already loaded its profile sees no change.
func TestNexusBwrapNamesMatchTheDriversOnAmd1(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "nexus-bwrap-be7f7804e0301e22", nbwName("/home/ghrunner/.cache/nexus-ci/amd-1-1/sandbox-build/sandbox/bwrap/bwrap"))
	assert.Equal(t, "nexus-bwrap-9faa27446ecb3d54", nbwName("/home/ghrunner/.cache/nexus-ci/amd-1-2/sandbox-build/sandbox/bwrap/bwrap"))
}

// The text lets one path make user namespaces and nothing else: no capability, file, network or other rule, and the
// path is quoted, not a pattern.
func TestNexusBwrapProfileGrantsUsernsOnly(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(nbwRole + "/templates/nexus-bwrap.j2")
	require.NoError(t, err)
	var rules []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		rules = append(rules, l)
	}
	assert.Equal(t, []string{
		"abi <abi/4.0>,",
		"include <tunables/global>",
		`profile {{ nbw_name }} "{{ nbw_path }}" flags=(unconfined) {`,
		"userns,",
		"}",
	}, rules)
	assert.True(t, strings.HasSuffix(string(b), "}\n"), "the file ends with one newline, as the driver's does")
}

// The role writes only /etc/apparmor.d/nexus-bwrap-* and never the sysctl, which would lift the restriction for every
// program; the path is under the runner login's home, and a runner name is checked before it goes into a profile.
func TestNexusBwrapRoleNeverTouchesTheSysctl(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(nbwRole + "/tasks/main.yml")
	require.NoError(t, err)
	s := string(b)
	for _, bad := range []string{"sysctl -w", "sysctl:", "ansible.posix.sysctl", "aa-disable", "aa-complain", "/etc/sysctl", "rm -"} {
		assert.NotContains(t, s, bad)
	}
	assert.Contains(t, s, `dest: "/etc/apparmor.d/{{ item.name }}"`)
	assert.Contains(t, s, "^[A-Za-z0-9._-]+$")
	d, err := os.ReadFile(nbwRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "{{ github_runner_home }}/.cache/nexus-ci")
}
