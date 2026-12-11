package main

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Rootless podman inside a Linux runner's sandbox: containers.yml makes a runner login of its own's per-boot run dir and
// root's podman settings, and podman's storage directory, and resets only the fleet login's database. A runner login
// of its own's database is reset, and its user manager taken, in user-manager-off.yml after the units, in this order:
// every unit (unit files) on the new run dir in file and process; the reset as the login against the run root the
// database names (made as root when gone, removed again), whenever the marker is missing or podman, in the units'
// environment, names another run root; podman's run root required to be <run dir>/containers; the mask, whose failure
// alone is put back; then the user-unit check after the block, which never restores (amd-1, 2026-12-11).
func TestRunnerContainersRunRootAndOneReset(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "containers.yml")
	assert.Equal(t, -1, taskIndex(tasks, "the runner login lingers"), "a runner login never lingers")
	own := runnerTask(t, tasks, "the per-boot run dir and podman's settings of a runner login of its own (Linux)")
	assert.Equal(t, "github_runner_other | bool", asText(own["when"]))
	block := fmt.Sprint(own["block"])
	for _, want := range []string{"d {{ github_runner_run_dir }} 0700 {{ github_runner_user }} {{ github_runner_user }} -", "systemd-tmpfiles --create", `cgroup_manager = "cgroupfs"`} {
		assert.Contains(t, block, want)
	}
	for _, never := range []string{"disable-linger", "systemctl mask", "systemctl stop"} {
		assert.NotContains(t, fmt.Sprint(tasks), never, "the user manager is not taken here")
	}
	assert.Contains(t, asText(runnerTask(t, tasks, "podman system reset, as the runner login")["when"]), "not github_runner_other | bool", "containers.yml resets the fleet login's database only")
	dirs := runnerTask(t, tasks, "podman's storage directory of the runner login")
	assert.Contains(t, fmt.Sprint(dirs["loop"]), "/.local/share/containers")

	unix := roleTaskFile(t, "unix.yml")
	assert.Less(t, taskIndex(unix, "each wanted runner"), taskIndex(unix, "the runner login's user manager, once its units no longer use it (Linux)"), "units rewritten before the manager goes")

	um := roleTaskFile(t, "user-manager-off.yml")
	ready := asText(runnerTask(t, um, "is every runner unit of the login on its per-boot run dir, file and process")["ansible.builtin.shell"])
	for _, want := range []string{"systemctl list-unit-files", "unit not rewritten", "/proc/$pid/environ", "restart owed"} {
		assert.Contains(t, ready, want)
	}
	assert.NotContains(t, ready, "list-units --all")
	main := runnerTask(t, um, "the database reset onto the new run dir, then the user manager goes")
	assert.Contains(t, asText(main["when"]), "github_runner_um_ready.stdout | length == 0")
	steps := main["block"].([]any)
	names := []string{}
	for _, s := range steps {
		names = append(names, asText(s.(map[string]any)["name"]))
	}
	order := []string{
		"is podman here, the marker, and the run root its database names now (as the login, the units' environment)",
		"the run root the database names, there for the reset (made as root when the user manager no longer keeps it)",
		"podman system reset, as the runner login, against the run root the database names",
		"the run root made for the reset, gone again",
		"podman's run root, as the login in the units' environment",
		"podman is on the new run dir before the user manager goes",
		"the user manager goes (lingering off, stopped, masked), put back if this step fails",
	}
	last := -1
	for _, n := range order {
		i := slices.Index(names, n)
		require.Positive(t, i+1, n)
		assert.Greater(t, i, last, n)
		last = i
	}
	facts := fmt.Sprint(steps[slices.Index(names, "the facts of it")])
	assert.Contains(t, facts, "'marker=no' in github_runner_um_podman.stdout", "reset when never reset")
	assert.Contains(t, facts, "'runroot=' ~ github_runner_run_dir ~ '/containers'", "and when the database was made again on another run root")
	reset := steps[slices.Index(names, order[2])].(map[string]any)
	assert.Contains(t, asText(reset["environment"]), "github_runner_um_podman_env | combine({'XDG_RUNTIME_DIR': github_runner_podman_old_run_dir})", "the units' environment, CONTAINERS_CONF_OVERRIDE too, on the old run root")
	gate := fmt.Sprint(steps[slices.Index(names, order[5])])
	assert.Contains(t, gate, "github_runner_run_dir ~ '/containers'")
	assert.Contains(t, gate, "PODMAN-RUNROOT")
	mask := steps[slices.Index(names, order[6])].(map[string]any)
	inner, rescue := fmt.Sprint(mask["block"]), fmt.Sprint(mask["rescue"])
	assert.Contains(t, inner, "systemctl mask")
	assert.NotContains(t, inner, "RUNNER-LOGIN-USER-UNITS", "the check is not inside what the rescue restores")
	for _, want := range []string{`echo "unmask=$?"`, `echo "enable-linger=$?"`, `echo "start=$?"`, "USER-MANAGER-RESTORED"} {
		assert.Contains(t, rescue, want)
	}
	check := taskIndex(um, "the login has no user manager, no lingering and no user unit")
	assert.Greater(t, check, taskIndex(um, "the database reset onto the new run dir, then the user manager goes"), "after the block")
	assert.Contains(t, asText(runnerTask(t, um, "a runner login with a user manager or a user unit fails the run")["ansible.builtin.fail"].(map[string]any)["msg"]), "stays masked")
}
