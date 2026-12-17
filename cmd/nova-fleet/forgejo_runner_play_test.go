package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const forgejoRole = "roles/forgejo-runner"

func TestForgejoRunnerInstall(t *testing.T) {
	t.Parallel()
	const tasks = forgejoRole + "/tasks/install.yml"
	metadata := roleTask(t, tasks, "Check enrollment")["ansible.builtin.stat"].(map[string]any)
	for _, k := range []string{"follow", "get_checksum", "get_mime", "get_attributes"} {
		assert.Equal(t, false, metadata[k], k)
	}
	binary := roleTask(t, tasks, "Install the verified")["ansible.builtin.get_url"].(map[string]any)
	assert.Equal(t, "sha256:{{ forgejo_runner_sha256 }}", binary["checksum"])
	assert.Equal(t, "root", binary["owner"])
	assert.Equal(t, false, binary["use_netrc"])
	unit := roleTask(t, tasks, "Enable and start")
	service := unit["ansible.builtin.systemd_service"].(map[string]any)
	assert.Equal(t, "started", service["state"], "reapplying must not restart an active job")
	assert.Equal(t, true, service["enabled"])
	assert.Equal(t, "not ansible_check_mode or not fj_service.changed", unit["when"])
}
