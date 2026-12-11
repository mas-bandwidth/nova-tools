package main

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Rootless podman inside a Linux runner's sandbox (roles/github-runner/tasks/containers.yml): a runner login of its own
// has no user manager (never lingering, user@<uid>.service masked, no user unit, else RUNNER-LOGIN-USER-UNITS), so no job
// reaches a systemd of its own outside the unit's sandbox; its per-boot run root comes from systemd-tmpfiles; podman's
// storage directory exists before a unit names it; and a database made with another run root is reset once, by the
// play, as the login, guarded by a marker (amd-1 and hulk, 2026-12-04: "boot ID differs" after a reboot, and a
// read-only ~/.local/share/containers under ProtectHome).
func TestRunnerContainersRunRootAndOneReset(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "containers.yml")
	assert.Equal(t, -1, taskIndex(tasks, "the runner login lingers"), "a runner login never lingers")

	own := runnerTask(t, tasks, "a runner login of its own has no user manager (Linux)")
	assert.Equal(t, "github_runner_other | bool", asText(own["when"]))
	block := fmt.Sprint(own["block"])
	for _, want := range []string{
		"d {{ github_runner_run_dir }} 0700 {{ github_runner_user }} {{ github_runner_user }} -",
		"systemd-tmpfiles --create",
		"loginctl disable-linger",
		"systemctl mask",
		`cgroup_manager = "cgroupfs"`,
		"RUNNER-LOGIN-USER-UNITS",
		".config/systemd/user",
	} {
		assert.Contains(t, block, want)
	}
	assert.NotContains(t, block, "enable-linger")

	dirs := runnerTask(t, tasks, "podman's storage directory of the runner login")
	assert.Equal(t, "{{ github_runner_user }}", dirs["become_user"])
	assert.Contains(t, fmt.Sprint(dirs["loop"]), "/.local/share/containers")

	reset := runnerTask(t, tasks, "podman system reset, as the runner login")
	assert.Equal(t, "{{ github_runner_user }}", reset["become_user"], "as the login, never root")
	sh := asText(reset["ansible.builtin.shell"])
	assert.Contains(t, sh, "podman system reset --force")
	assert.Contains(t, sh, "{{ github_runner_podman_marker }}", "the marker is written after the reset")
	assert.Contains(t, sh, `*"boot ID differs"*`, "a database from an earlier boot is unstuck, then reset")
	assert.Contains(t, sh, `"$HOME"/*/storage-run-*) rm -rf`, "only a run root under the login's home is removed")
	assert.Equal(t, "{{ github_runner_run_dir }}", reset["environment"].(map[string]any)["XDG_RUNTIME_DIR"], "the new database takes the per-boot run root")
	when := asText(reset["when"])
	assert.Contains(t, when, "not ansible_check_mode")
	assert.Contains(t, when, "'marker=no'", "once: a marked login is never reset again")
	assert.Less(t, taskIndex(tasks, "podman's storage directory of the runner login"), taskIndex(tasks, "podman system reset, as the runner login"))
}
