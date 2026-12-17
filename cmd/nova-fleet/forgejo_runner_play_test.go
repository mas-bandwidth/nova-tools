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
	// the enrolled configuration holds the registration's token: read and written, never logged
	for _, name := range []string{"Read the enrolled", "The cache settings", "The cache section wanted", "Set the cache server"} {
		assert.Equal(t, true, roleTask(t, tasks, name)["no_log"], name)
	}
	shape := roleTask(t, tasks, "Require a configuration")["ansible.builtin.assert"].(map[string]any)["that"]
	assert.Equal(t, []any{"fj_config_doc is mapping",
		"'cache' not in fj_config_doc or fj_config_doc.cache is none or fj_config_doc.cache is mapping"}, shape)
	wanted := roleTask(t, tasks, "The cache section wanted")["ansible.builtin.set_fact"].(map[string]any)
	assert.NotContains(t, wanted["fj_cache_now"], "default({}, true)")
	assert.NotContains(t, wanted["fj_cache_want"], "default({}, true)")
	restart := roleTask(t, tasks, "Restart the runner")
	assert.Equal(t, "not ansible_check_mode and fj_cache_file is changed and fj_started is not changed", restart["when"])
	assert.Contains(t, restart["ansible.builtin.shell"], "cgroup.procs", "a runner running a job is never restarted")
}
