package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Tailscale 1.106.3 is the first release with a post-quantum WireGuard handshake, and only between nodes that both run
// it, so the role keeps every machine current by default. The upgrade restarts tailscaled, which carries the run's own
// connection, so it is a detached root job (async, poll 0) the play reconnects after, never a task that dies with the
// connection half way through a package install.
func TestTailscaleRoleUpgradesDetachedByDefault(t *testing.T) {
	t.Parallel()
	const file = "roles/tailscale/tasks/upgrade.yml"
	assert.Equal(t, "true", yamlText(tailscaleDefault(t, "nova_tailscale_upgrade")))
	inc := roleTask(t, "roles/tailscale/tasks/main.yml", "upgrade to the newest release (nova_tailscale_upgrade)")
	assert.Equal(t, "upgrade.yml", yamlText(inc["ansible.builtin.include_tasks"]))
	assert.Equal(t, "nova_tailscale_upgrade | bool", yamlText(inc["when"]))

	job := roleTask(t, file, "the upgrade, detached (tailscaled restarts under this run's connection)")
	assert.Equal(t, "0", yamlText(job["poll"]))
	assert.NotEmpty(t, yamlText(job["async"]))
	assert.Equal(t, "true", yamlText(job["become"]))
	assert.Contains(t, yamlText(job["when"]), "not ansible_check_mode")
	assert.Contains(t, yamlText(job), "--only-upgrade")
	assert.Contains(t, yamlText(job), "DPkg::Lock::Timeout")
	assert.Contains(t, yamlText(job), "launchctl kickstart -k", "brew refuses to run as root, so the root service restarts through launchd")
	assert.NotContains(t, yamlText(job), "services restart")
	running := roleTask(t, file, "the release running now (the daemon's)")
	assert.Contains(t, yamlText(running), "status --json", "the daemon's version, not the CLI's")

	for _, name := range []string{"the old connection dropped", "the machine answers again", "the upgrade's job ended"} {
		assert.Equal(t, "ts_up_job is changed", yamlText(roleTask(t, file, name)["when"]), name)
	}
	landed := roleTask(t, file, "the upgrade landed")
	assert.Contains(t, yamlText(landed), "version(ts_ver_want, '<')")
	auto := roleTask(t, file, "auto-update on (apt)")
	assert.Contains(t, yamlText(auto), "--auto-update=true")
	assert.Contains(t, yamlText(auto["when"]), "ts_os == 'debian'")
}

// A Homebrew step that blocks must end the run loudly: Homebrew 7.0.19 on macOS 27.3 hung in its sandboxed bottle
// extract with no output. The Mac's brew upgrade runs under a deadline (the limit is a variable with a default), in its
// own process group that the deadline stops, and fails by name, never holds the run for ever.
func TestTailscaleMacBrewUpgradeIsBounded(t *testing.T) {
	t.Parallel()
	task := roleTask(t, "roles/tailscale/tasks/upgrade.yml", "the new formula (macOS; the running daemon keeps the old binary until its restart below)")
	text := yamlText(task)
	assert.Contains(t, text, "nova_tailscale_brew_timeout", "the limit is a variable")
	assert.Contains(t, text, "alarm $limit")
	assert.Contains(t, text, "setpgrp(0, 0)", "brew runs in its own process group")
	assert.Contains(t, text, "kill 'TERM', -$pid", "the deadline stops the group, so no orphan stays")
	assert.Contains(t, text, "kill 'KILL', -$pid")
	assert.Contains(t, text, "TAILNET STOP brew upgrade --formula tailscale", "the failure is named")
	assert.Contains(t, text, "exit 124")
	assert.Contains(t, text, "upgrade\n")
	assert.Equal(t, "600", yamlText(tailscaleDefault(t, "nova_tailscale_brew_timeout")))
}

// The receipt names the machine, the version before and after, and the auto-update state, one line per machine.
func TestTailscaleUpgradeReceipt(t *testing.T) {
	t.Parallel()
	r := roleTask(t, "roles/tailscale/tasks/upgrade.yml", "the upgrade's receipt")
	text := yamlText(r)
	require.Contains(t, text, "TAILNET VERSION {{ inventory_hostname }}")
	assert.Contains(t, text, "auto-update=")
}

// yamlText is a task field (or a whole task) as YAML text, so a number, a boolean or a nested map reads as a string.
func yamlText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := yaml.Marshal(v)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// tailscaleDefault is one variable of roles/tailscale/defaults/main.yml.
func tailscaleDefault(t *testing.T, key string) any {
	t.Helper()
	b, err := os.ReadFile("roles/tailscale/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	v, ok := d[key]
	require.True(t, ok, "roles/tailscale/defaults/main.yml has no %s", key)
	return v
}

// A WSL machine whose tailnet node is Windows's (captain) has its Windows Tailscale brought to the distro's release by
// a detached job, and nothing else of the join, the address or the firewall applies to it: a join of the distro's own
// logged-out tailscaled would register a second node under the machine's name.
func TestTailscaleRoleUpdatesWindowsNodeOfWSLMachine(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "true", yamlText(tailscaleDefault(t, "nova_tailscale_wsl_windows")))
	inc := roleTask(t, "roles/tailscale/tasks/main.yml", "Windows's Tailscale brought to the distro's release")
	assert.Equal(t, "wsl.yml", yamlText(inc["ansible.builtin.include_tasks"]))
	assert.Equal(t, "ts_wsl_win | bool", yamlText(inc["when"]))
	end := roleTask(t, "roles/tailscale/tasks/main.yml", "nothing else of the join applies to a WSL machine whose node is Windows's")
	assert.Equal(t, "end_host", yamlText(end["ansible.builtin.meta"]))
	assert.Equal(t, "ts_wsl_win | bool", yamlText(end["when"]))

	job := roleTask(t, "roles/tailscale/tasks/wsl.yml", "Windows's Tailscale updated, detached (its service restarts under this run's connection)")
	assert.Equal(t, "0", yamlText(job["poll"]))
	assert.NotEmpty(t, yamlText(job["async"]))
	assert.Contains(t, yamlText(job["when"]), "not ansible_check_mode")
	assert.Contains(t, yamlText(job), "update --yes --version")
	land := roleTask(t, "roles/tailscale/tasks/wsl.yml", "the update landed")
	assert.Contains(t, yamlText(land), "version(ts_ver_want, '<')")
	fw := roleTask(t, "roles/tailscale/tasks/firewall.yml", "the firewall is wanted")
	assert.Contains(t, yamlText(fw["when"]), "ts_wsl_win")
}

// On a WSL machine whose tailnet node is Windows's, the distro's own tailscaled could only run logged out on random udp
// ports on every address. The role reads the machine before the install, stops and disables that daemon and holds it
// off with a drop-in (the package's postinst unmasks the unit and restarts it), and reads the release from the package,
// so neither the upgrade nor auto-update needs a daemon there.
func TestTailscaleRoleHoldsOffTheDistroDaemonOfWSLMachine(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "false", yamlText(tailscaleDefault(t, "nova_tailscale_wsl_daemon")))
	main := roleFileTasks(t, "roles/tailscale/tasks/main.yml")
	node := taskIndex(main, "the node is Windows's")
	require.GreaterOrEqual(t, node, 0)
	assert.Less(t, node, taskIndex(main, "install (Debian, Ubuntu)"), "read before the install that holds the daemon off")
	assert.Less(t, node, taskIndex(main, "upgrade to the newest release (nova_tailscale_upgrade)"))
	off := yamlText(main[node]["ansible.builtin.set_fact"].(map[string]any)["ts_wsl_daemon_off"])
	assert.Contains(t, off, "not (nova_tailscale_wsl_daemon | bool)")

	const install = "roles/tailscale/tasks/install-debian.yml"
	installTasks := roleFileTasks(t, install)
	dirIdx := taskIndex(installTasks, "the distro's own tailscaled drop-in directory (a WSL machine whose node is Windows's)")
	dropinIdx := taskIndex(installTasks, "the distro's own tailscaled held off (a WSL machine whose node is Windows's)")
	require.GreaterOrEqual(t, dirIdx, 0, "ansible.builtin.copy does not create a missing tailscaled.service.d parent directory")
	assert.Less(t, dirIdx, dropinIdx, "drop-in directory created before copying the drop-in")
	dirFile := installTasks[dirIdx]["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "{{ nova_tailscale_wsl_daemon_dropin | dirname }}", yamlText(dirFile["path"]))
	assert.Equal(t, "directory", yamlText(dirFile["state"]))
	assert.Equal(t, "0755", yamlText(dirFile["mode"]))
	assert.Equal(t, "true", yamlText(installTasks[dirIdx]["become"]))
	assert.Contains(t, yamlText(installTasks[dirIdx]["when"]), "ts_wsl_daemon_off")

	dropin := roleTask(t, install, "the distro's own tailscaled held off (a WSL machine whose node is Windows's)")
	assert.Contains(t, yamlText(dropin), "ConditionVirtualization=!wsl")
	assert.Contains(t, yamlText(dropin["when"]), "ts_wsl_daemon_off")
	stop := roleTask(t, install, "tailscaled stopped and disabled (a WSL machine whose node is Windows's)")
	svc := stop["ansible.builtin.systemd_service"].(map[string]any)
	assert.Equal(t, "false", yamlText(svc["enabled"]))
	assert.Equal(t, "stopped", yamlText(svc["state"]))
	assert.Contains(t, yamlText(stop["when"]), "ts_wsl_daemon_off")
	start := roleTask(t, install, "tailscaled enabled and running")
	assert.Contains(t, yamlText(start["when"]), "not (ts_wsl_daemon_off")
	letStart := roleTask(t, install, "the distro's own tailscaled let start (nova_tailscale_wsl_daemon)")
	assert.Contains(t, yamlText(letStart), "state: absent")
	assert.Contains(t, yamlText(letStart["when"]), "not (ts_wsl_daemon_off")
	assert.NotContains(t, yamlText(letStart["when"]), "ts_wsl_win", "turning nova_tailscale_wsl_windows false must also remove a prior drop-in")

	const upgrade = "roles/tailscale/tasks/upgrade.yml"
	assert.Contains(t, yamlText(roleTask(t, upgrade, "the release running now (the daemon's)")["when"]), "not (ts_wsl_daemon_off")
	pkg := roleTask(t, upgrade, "the release installed now (no daemon here; the node is Windows's)")
	assert.Contains(t, yamlText(pkg), "version")
	assert.Contains(t, yamlText(pkg["when"]), "ts_wsl_daemon_off")
	assert.Contains(t, yamlText(roleTask(t, upgrade, "auto-update on (apt)")["when"]), "not (ts_wsl_daemon_off")
	assert.Contains(t, yamlText(roleTask(t, "roles/tailscale/tasks/wsl.yml", "the receipt")), "distro-tailscaled=")
}
