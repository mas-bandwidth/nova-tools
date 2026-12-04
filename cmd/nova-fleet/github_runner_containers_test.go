package main

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Rootless podman inside a Linux runner's sandbox (roles/github-runner/tasks/containers.yml): the login lingers, so its
// /run/user/<uid> is a per-boot tmpfs; podman's storage directory exists before a unit names it; and a database made
// with the old run root on disk is reset once, by the play, as the login, guarded by a marker (amd-1 and hulk,
// 2026-12-04: "boot ID differs" after a reboot, and a read-only ~/.local/share/containers under ProtectHome).
func TestRunnerContainersRunRootAndOneReset(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "containers.yml")

	linger := runnerTask(t, tasks, "the runner login lingers, so its /run/user/<uid> is made at every boot")["ansible.builtin.command"].(map[string]any)
	assert.Equal(t, []any{"loginctl", "enable-linger", "{{ github_runner_user }}"}, linger["argv"])
	assert.Equal(t, "/var/lib/systemd/linger/{{ github_runner_user }}", linger["creates"], "a second run changes nothing")

	dirs := runnerTask(t, tasks, "podman's storage directory of the runner login")
	assert.Equal(t, "{{ github_runner_user }}", dirs["become_user"])
	assert.Contains(t, fmt.Sprint(dirs["loop"]), "/.local/share/containers")

	reset := runnerTask(t, tasks, "podman system reset, as the runner login")
	assert.Equal(t, "{{ github_runner_user }}", reset["become_user"], "as the login, never root")
	sh := asText(reset["ansible.builtin.shell"])
	assert.Contains(t, sh, "podman system reset --force")
	assert.Contains(t, sh, "nova-podman-runroot-reset", "the marker is written after the reset")
	assert.Contains(t, sh, `*"boot ID differs"*`, "a database from an earlier boot is unstuck, then reset")
	assert.Contains(t, sh, `"$HOME"/*/storage-run-*) rm -rf`, "only a run root under the login's home is removed")
	assert.Equal(t, "/run/user/{{ github_runner_uid }}", reset["environment"].(map[string]any)["XDG_RUNTIME_DIR"], "the new database takes the per-boot run root")
	when := asText(reset["when"])
	assert.Contains(t, when, "not ansible_check_mode")
	assert.Contains(t, when, "'marker=no'", "once: a marked login is never reset again")
	assert.Less(t, taskIndex(tasks, "podman's storage directory of the runner login"), taskIndex(tasks, "podman system reset, as the runner login"))
}
