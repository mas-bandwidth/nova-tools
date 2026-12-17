package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const testControlKeyMLDSA44 = "ssh-mldsa44-ed25519 AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAZuBa8LezcHj0k1NNarJYNGQ5 control@node"

// The controlkey role accepts OpenSSH 10.6's standard ssh-mldsa44-ed25519 post-quantum public key line alongside
// classical and hardware-backed keys, and refuses 10.5's retired experimental ssh-mldsa44-ed25519@openssh.com spelling.
func TestControlKeyAcceptsPostQuantumMLDSA44AndRefusesRetiredSpelling(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/controlkey/tasks/main.yml")
	require.NoError(t, err)
	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &tasks))
	assertTask := runnerTask(t, tasks, "the control node has one public key to authorize")
	that := asText(assertTask["ansible.builtin.assert"].(map[string]any)["that"])
	_, after, ok := strings.Cut(that, "is match('")
	require.True(t, ok, that)
	pattern, _, ok := strings.Cut(after, "')")
	require.True(t, ok, that)
	re := regexp.MustCompile(pattern)

	for _, accepted := range []string{
		testControlKeyMLDSA44,
		"ssh-mldsa44-ed25519 AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAZuBa8LezcHj0k1NNarJYNGQ5",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIcontrolKey control@node",
		"ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTY= control@node",
		"sk-ssh-ed25519@openssh.com AAAAGnNrLXNzaC1lZDI1NTE5QG9wZW5zc2guY29t control@node",
	} {
		assert.True(t, re.MatchString(accepted), "want accepted: %s", accepted)
	}

	for _, refused := range []string{
		"ssh-mldsa44-ed25519@openssh.com AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAZuBa8LezcHj0k1NNarJYNGQ5 control@node",
		"ssh-mldsa44-ed25519-cert AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAZuBa8LezcHj0k1NNarJYNGQ5 control@node",
		"SHA256:abcdef0123456789abcdef0123456789abcdef01234",
		testControlKeyMLDSA44 + "\n" + testControlKeyMLDSA44,
		"",
	} {
		assert.False(t, re.MatchString(refused), "want refused: %s", refused)
	}
}
