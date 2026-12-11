//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tag a machine joins with, rendered by ansible-core from the role's default over an inventory as nova-config
// prints it: a machine with the record's role git (group git, also managed) tag:git, any other managed machine (no
// worker role, or the role infra) tag:infra, and every other machine tag:runner, a bench with no runners and the
// services machine too. No machine is given tag:nova. (The control node and nova_tailscale_keep keep the tags they have
// when running: the role's tasks, tailscale_*_play_test.go.)
func TestFunctionalTailscaleTagsFollowTheMachinesRole(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	dir := t.TempDir()
	inv := `[bench]
bench-1
bench-2
[runner]
bench-1
[services]
store
[managed]
forge
front
mail
[git]
forge
[infra]
front
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hosts"), []byte(inv), 0o644))
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	play := `- hosts: all
  connection: local
  gather_facts: false
  vars_files: ["` + fleet + `/roles/tailscale/defaults/main.yml"]
  tasks:
    - ansible.builtin.debug: { msg: "TAGS {{ inventory_hostname }}={{ nova_tailscale_tags | join(',') }}" }
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "play.yml"), []byte(play), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", filepath.Join(dir, "hosts"), filepath.Join(dir, "play.yml"))
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	for _, want := range []string{"TAGS forge=tag:git\"", "TAGS front=tag:infra\"", "TAGS mail=tag:infra\"", "TAGS bench-1=tag:runner\"",
		"TAGS bench-2=tag:runner\"", "TAGS store=tag:runner\""} {
		assert.Contains(t, string(out), want)
	}
	assert.NotContains(t, string(out), "tag:nova")
}
