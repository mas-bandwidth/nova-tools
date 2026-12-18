package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const forgejoRole = "roles/forgejo-runner"

func TestForgejoRunnerInstall(t *testing.T) {
	t.Parallel()
	const tasks = forgejoRole + "/tasks/install.yml"
	const config = forgejoRole + "/tasks/config.yml"
	const binaryTasks = forgejoRole + "/tasks/binary.yml"
	metadata := roleTask(t, config, "Check enrollment")["ansible.builtin.stat"].(map[string]any)
	for _, k := range []string{"follow", "get_checksum", "get_mime", "get_attributes"} {
		assert.Equal(t, false, metadata[k], k)
	}
	binary := roleTask(t, binaryTasks, "Install the verified")["ansible.builtin.get_url"].(map[string]any)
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
		assert.Equal(t, true, roleTask(t, config, name)["no_log"], name)
	}
	shape := roleTask(t, config, "Require a configuration")["ansible.builtin.assert"].(map[string]any)["that"]
	assert.Equal(t, []any{"fj_config_doc is mapping",
		"'cache' not in fj_config_doc or fj_config_doc.cache is none or fj_config_doc.cache is mapping",
		"'runner' not in fj_config_doc or fj_config_doc.runner is none or fj_config_doc.runner is mapping"}, shape)
	wanted := roleTask(t, config, "The cache section wanted")["ansible.builtin.set_fact"].(map[string]any)
	assert.NotContains(t, wanted["fj_cache_now"], "default({}, true)")
	assert.NotContains(t, wanted["fj_cache_want"], "default({}, true)")
	assert.Contains(t, wanted["fj_runner_want"], "product([':host'])", "every label runs on the host executor")
	restart := roleTask(t, tasks, "Restart the runner")
	assert.Equal(t, "not ansible_check_mode and fj_config_file is changed and fj_started is not changed", restart["when"])
	assert.Contains(t, restart["ansible.builtin.shell"], "cgroup.procs", "a runner running a job is never restarted")
	// a local build from the control node is checked by digest before the copy, and again on the machine after it
	src := roleTask(t, binaryTasks, "Check the control node")
	assert.Equal(t, "localhost", src["delegate_to"])
	assert.Equal(t, "sha256", src["ansible.builtin.stat"].(map[string]any)["checksum_algorithm"])
	assert.Contains(t, asText(roleTask(t, binaryTasks, "Inspect the locally")["when"]), "forgejo_runner_binary_src != ''")
}

// TestForgejoRunnerDarwin: on a Mac the runner is one LaunchDaemon run as its own hidden login, never as the person
// whose Mac it is: no admin group, no password, no shell, a home of its own; its configuration is a 0400 copy the login
// owns. A restart waits for no job, found by the daemon's children (pgrep -P), and signals nothing but launchd's job.
func TestForgejoRunnerDarwin(t *testing.T) {
	t.Parallel()
	const darwin = forgejoRole + "/tasks/darwin.yml"
	main := roleTask(t, forgejoRole+"/tasks/main.yml", "Install and start one instance on a Mac")
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", main["when"])
	assert.Equal(t, "darwin.yml", main["ansible.builtin.include_tasks"])
	login := roleTask(t, darwin, "The runner login")
	script := asText(login["ansible.builtin.shell"])
	for _, want := range []string{"IsHidden 1", "UserShell /usr/bin/false", "Password '*'", "AuthenticationAuthority",
		"for g in admin staff com.apple.access_ssh nexus-ai", "CLASH uid", "mkdir -m 0700"} {
		assert.Contains(t, script, want)
	}
	assert.Equal(t, false, login["check_mode"], "check mode runs it with DRY=1, which writes nothing")
	assert.Contains(t, asText(login["environment"].(map[string]any)["DRY"]), "ansible_check_mode")
	copied := roleTask(t, darwin, "The login's own copy")
	assert.Equal(t, true, copied["no_log"])
	args := copied["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "0400", args["mode"])
	assert.Equal(t, "{{ fj_unit }}", args["owner"])
	plist := roleTask(t, darwin, "Install the LaunchDaemon")["ansible.builtin.template"].(map[string]any)
	assert.Equal(t, "plutil -lint %s", plist["validate"])
	restart := asText(roleTask(t, darwin, "Restart the runner")["ansible.builtin.shell"])
	assert.Contains(t, restart, `pgrep -P "$pid"`)
	for _, never := range []string{"pkill", "killall", "kill "} {
		assert.NotContains(t, restart, never)
	}
	tmpl, err := os.ReadFile(forgejoRole + "/templates/runner.plist.j2")
	require.NoError(t, err)
	for _, want := range []string{"<key>UserName</key>\n\t<string>{{ fj_unit }}</string>", "<key>InitGroups</key>\n\t<false/>",
		"<string>{{ forgejo_runner_darwin_path }}</string>", "<key>Nice</key>", "/Users/{{ fj_unit }}/runner.yml"} {
		assert.Contains(t, string(tmpl), want)
	}
	assert.NotContains(t, strings.ToLower(string(tmpl)), "/users/glenn")
}
