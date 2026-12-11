package main

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Rootless podman inside a Linux runner's sandbox (roles/github-runner/tasks/containers.yml): a runner login of its own's
// per-boot run root comes from systemd-tmpfiles and podman's settings are root's; podman's storage directory exists
// before a unit names it; a database made with another run root is reset once, by the play, as the login, against the
// run root that database names (made for the reset when it is gone) and guarded by a marker. The login's user manager
// goes only after the units (user-manager-off.yml), once every unit of the login, file and process, is on the new run dir
// and the database reset; a failure while it goes puts it back (amd-1, 2026-12-11: masked first, the reset failed
// "RunRoot ... is not writable", and the runners lost their run dir; amd-1 and hulk 2026-12-04: "boot ID differs").
func TestRunnerContainersRunRootAndOneReset(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "containers.yml")
	assert.Equal(t, -1, taskIndex(tasks, "the runner login lingers"), "a runner login never lingers")

	own := runnerTask(t, tasks, "the per-boot run dir and podman's settings of a runner login of its own (Linux)")
	assert.Equal(t, "github_runner_other | bool", asText(own["when"]))
	block := fmt.Sprint(own["block"])
	for _, want := range []string{
		"d {{ github_runner_run_dir }} 0700 {{ github_runner_user }} {{ github_runner_user }} -",
		"systemd-tmpfiles --create",
		`cgroup_manager = "cgroupfs"`,
	} {
		assert.Contains(t, block, want)
	}
	for _, never := range []string{"disable-linger", "systemctl mask", "systemctl stop"} {
		assert.NotContains(t, fmt.Sprint(tasks), never, "the user manager is not taken before the units and the reset")
	}

	dirs := runnerTask(t, tasks, "podman's storage directory of the runner login")
	assert.Equal(t, "{{ github_runner_user }}", dirs["become_user"])
	assert.Contains(t, fmt.Sprint(dirs["loop"]), "/.local/share/containers")

	old := runnerTask(t, tasks, "the run root the database names, there for the reset (a runner login of its own)")
	assert.Equal(t, "{{ github_runner_podman_old_run_dir }}", asText(old["ansible.builtin.file"].(map[string]any)["path"]))
	reset := runnerTask(t, tasks, "podman system reset, as the runner login")
	assert.Equal(t, "{{ github_runner_user }}", reset["become_user"], "as the login, never root")
	sh := asText(reset["ansible.builtin.shell"])
	assert.Contains(t, sh, "podman system reset --force")
	assert.Contains(t, sh, "{{ github_runner_podman_marker }}", "the marker is written after the reset")
	assert.Contains(t, sh, `*"boot ID differs"*`, "a database from an earlier boot is unstuck, then reset")
	assert.Contains(t, sh, `"$HOME"/*/storage-run-*) rm -rf`, "only a run root under the login's home is removed")
	env := reset["environment"].(map[string]any)
	assert.Equal(t, "{{ github_runner_podman_old_run_dir }}", env["XDG_RUNTIME_DIR"], "reset against the run root the database names")
	assert.Contains(t, asText(env["PATH"]), "/usr/bin", "crun on PATH")
	when := asText(reset["when"])
	assert.Contains(t, when, "not ansible_check_mode")
	assert.Contains(t, when, "'marker=no'", "once: a marked login is never reset again")
	assert.Less(t, taskIndex(tasks, "podman's storage directory of the runner login"), taskIndex(tasks, "the run root the database names"))
	assert.Less(t, taskIndex(tasks, "the run root the database names"), taskIndex(tasks, "podman system reset, as the runner login"))

	unix := roleTaskFile(t, "unix.yml")
	assert.Less(t, taskIndex(unix, "rootless containers in the runner sandbox (Linux)"), taskIndex(unix, "each wanted runner"))
	assert.Less(t, taskIndex(unix, "each wanted runner"), taskIndex(unix, "the runner login's user manager, once its units no longer use it (Linux)"), "units rewritten before the manager goes")

	um := roleTaskFile(t, "user-manager-off.yml")
	ready := asText(runnerTask(t, um, "is every runner unit of the login on its per-boot run dir, file and process")["ansible.builtin.shell"])
	for _, want := range []string{"podman database not reset yet", "unit not rewritten", "/proc/$pid/environ", "restart owed"} {
		assert.Contains(t, ready, want)
	}
	off := runnerTask(t, um, "the user manager goes (lingering off, stopped, masked), put back on any failure")
	assert.Contains(t, asText(off["when"]), "github_runner_um_ready.stdout | length == 0")
	body, rescue := fmt.Sprint(off["block"]), fmt.Sprint(off["rescue"])
	for _, want := range []string{"loginctl disable-linger", "systemctl mask", "RUNNER-LOGIN-USER-UNITS"} {
		assert.Contains(t, body, want)
	}
	for _, want := range []string{"systemctl unmask user@", "loginctl enable-linger", "systemctl start user@", "USER-MANAGER-RESTORED"} {
		assert.Contains(t, rescue, want)
	}
}
