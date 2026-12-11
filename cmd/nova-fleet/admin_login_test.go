package main

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdminLoginIsShipped: the connection nova-config's inventory names for a machine with an admin login
// (ansible_connection: nova_ssh) is in the tree a run extracts, beside the plays, where ansible finds it; and the
// admin-login play proves the admin login before it removes a grant and keeps a copy for the rollback.
func TestAdminLoginIsShipped(t *testing.T) {
	t.Parallel()
	require.Contains(t, files(tree), "connection_plugins/nova_ssh.py")
	b, err := fs.ReadFile(tree, "connection_plugins/nova_ssh.py")
	require.NoError(t, err)
	py := string(b)
	assert.Contains(t, py, `_doc["name"] = "nova_ssh"`, "the name the inventory gives")
	assert.Contains(t, py, `"vars": [{"name": "nova_admin_login"}]`, "the variable the inventory sets")
	assert.Contains(t, py, `!= "sudo"`, "another become method is plain ssh")
	assert.Contains(t, py, "def reset(self):", "reset_connection stops the admin login's connection too")
	assert.True(t, slices.Contains(plays(tree), "admin-login"))
	b, err = fs.ReadFile(tree, "admin-login.yml")
	require.NoError(t, err)
	play := string(b)
	proof := strings.Index(play, "- name: no change without the proof")
	change := strings.Index(play, "- name: the grants and groups removed")
	require.Positive(t, proof)
	assert.Greater(t, change, proof, "nothing is removed before the admin login is proven")
	assert.Contains(t, play, `"$b/latest/sudoers.d/" && cp -p`, "each file is kept before it is edited, latest and dated")
	assert.Contains(t, play, "nova_ssh_privileged_groups | difference(['kvm', 'render'])", "every privileged group but kvm and render")
	assert.Contains(t, play, "LEFT wsl-interop=on", "WSL with interop on is never passed")
	assert.Contains(t, play, "it is the control node", "the control node is refused")
	assert.Contains(t, play, "visudo -cqf", "and read by visudo before it lands")
	assert.Contains(t, play, "nova_admin_login_rollback", "and can be put back")
	assert.Contains(t, play, "ADMIN-LOGIN RUNNERS", "a runner still running as the login stops it")
}
