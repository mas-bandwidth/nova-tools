package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With a runner login of its own the machine is locked down for it (roles/github-runner/tasks/lockdown.yml): the fleet
// login's home is 0750, and a scan run as the runner login over every local filesystem fails the run on any path
// it can write or owns outside its home, the kernel's and the named scratch places; nothing found is adopted.
func TestRunnerLoginLockdown(t *testing.T) {
	t.Parallel()
	login := roleTaskFile(t, "unix-login.yml")
	assert.Equal(t, "lockdown.yml", asText(runnerTask(t, login, "the machine, locked down for the runner login")["ansible.builtin.include_tasks"]))
	// WSL's interop runs wsl.exe -u root for any login: on WSL main.yml proves it off in this distro (wsl-guest-check.yml)
	// for a guest distro or a runner login of its own, before the login is made; the kernel's binfmt entry, which a host
	// distro with interop registers for every distro of the shared kernel, is not what it reads
	main := roleTaskFile(t, "main.yml")
	check := runnerTask(t, main, "WSL's interop is off where the runners are a WSL guest's or a login of their own")
	assert.Equal(t, "wsl-guest-check.yml", asText(check["ansible.builtin.include_tasks"]))
	assert.Contains(t, asText(check["when"]), "nova_wsl_host is defined or github_runner_other | bool")
	assert.Less(t, taskIndex(main, "WSL's interop is off where the runners are a WSL guest's or a login of their own"), taskIndex(main, "the runner login of its own (Linux)"))
	guest := roleTaskFile(t, "wsl-guest-check.yml")
	probe := asText(runnerTask(t, guest, "WSL's interop, as this distro runs now")["ansible.builtin.shell"])
	for _, want := range []string{"/etc/wsl.conf", "interop.enabled", "interop.appendwindowspath", "automount.enabled", "/run/WSL/*_interop", "WSL_INTEROP", "drvfs"} {
		assert.Contains(t, probe, want)
	}
	assert.NotContains(t, probe, "binfmt_misc")
	refuse := runnerTask(t, guest, "a runner here has WSL's interop off")
	assert.Contains(t, asText(refuse["ansible.builtin.fail"].(map[string]any)["msg"]), "RUNNER-LOGIN-WSL-INTEROP")

	tasks := roleTaskFile(t, "lockdown.yml")
	home := runnerTask(t, tasks, "the fleet login's home is closed to other logins (0750)")
	assert.Contains(t, asText(home["ansible.builtin.shell"]), `chmod 0750 "$d"`)
	assert.Contains(t, asText(home["ansible.builtin.shell"]), "d={{ ansible_facts['user_dir'] | quote }}")

	for _, task := range tasks {
		assert.NotContains(t, asText(task["ansible.builtin.shell"]), "chown", "task %q: a file a job planted is never adopted", asText(task["name"]))
	}

	// cloud-init's root temporary directory: a boot-time tmpfiles rule keeps it 0755 root:root (cloud-init makes it 1777
	// only when it is missing), corrected now, and only before the scan, which still names anything inside it
	rule := runnerTask(t, tasks, "cloud-init's root temporary directory is root's at every boot (tmpfiles rule)")
	copied := rule["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "/etc/tmpfiles.d/nova-cloud-init-tmp.conf", asText(copied["dest"]))
	assert.Contains(t, asText(copied["content"]), "d /run/cloud-init/tmp 0755 root root -")
	assert.Equal(t, "github_runner_cloud_init.stat.exists", asText(rule["when"]), "only where cloud-init is")
	now := runnerTask(t, tasks, "cloud-init's root temporary directory corrected now (systemd-tmpfiles --create)")
	assert.Equal(t, "systemd-tmpfiles --create /etc/tmpfiles.d/nova-cloud-init-tmp.conf", asText(now["ansible.builtin.command"]))
	assert.Contains(t, asText(now["when"]), "not ansible_check_mode")
	assert.Less(t, taskIndex(tasks, "cloud-init's root temporary directory corrected now (systemd-tmpfiles --create)"),
		taskIndex(tasks, "the runner login can write no system path"), "the scan runs after, on the corrected directory")

	scan := runnerTask(t, tasks, "the runner login can write no system path")
	sh := asText(scan["ansible.builtin.shell"])
	assert.Contains(t, sh, "for m in $(findmnt --real -rn -o TARGET -t nonfs,nfs4,cifs,smb3,9p,fuse.sshfs); do", "every local filesystem")
	assert.Contains(t, sh, `[ -d "$m" ] || { echo "a mount the scan cannot start from: $m" >&2; exit 1; }`, "a mount find cannot start from never passes")
	assert.Contains(t, sh, "timeout 1800 runuser -u {{ github_runner_user | quote }} -- sh -c '")
	// the two find expressions whole: a prune added, widened or dropped on any line is red
	findAt := strings.Index(sh, `  find "$@" -xdev`)
	require.GreaterOrEqual(t, findAt, 0, "the scan's find over the local mounts")
	findEnd := strings.Index(sh[findAt:], "  r2=$?\n")
	require.GreaterOrEqual(t, findEnd, 0, "the scan's find over /run")
	assert.Equal(t, `  find "$@" -xdev \( -path /proc -o -path /sys -o -path /dev -o -path /run -o -path /tmp -o -path /var/tmp \
      -o -path /var/crash -o -path /var/lib/php/sessions -o -path "/var/mail/$me" -o -path "$home" -o -path "$scratch" \
      -o -path "/snap/*/*/dev" \) -prune \
    -o \( -writable -o -user "$me" \) ! -type l -print 2>/dev/null
  r1=$?
  find /run -xdev \( -path "/run/user/$uid" -o -path "/run/nova-runner/$uid" -o -path /run/lock -o -path /run/screen \) -prune \
    -o \( -writable -o -user "$me" \) ! -type l ! -type s -print 2>/dev/null
`, sh[findAt:findAt+findEnd], "what it can write and what it owns, but its home, the kernel's, the named scratch places and /run's sockets")
	assert.NotContains(t, sh, "-perm -1002", "no sticky directory is shared scratch but the named ones")
	assert.Contains(t, sh, "for s in /run/docker.sock /run/podman/podman.sock /run/containerd/containerd.sock; do")
	assert.Contains(t, sh, "[ $r1 -le 1 ] && [ $r2 -le 1 ] && echo SCAN-DONE")
	assert.Equal(t, false, scan["check_mode"], "read under --check too")
	unfinished := runnerTask(t, tasks, "a scan that did not run to its end fails the run")
	assert.Contains(t, asText(unfinished["when"]), "!= 'SCAN-DONE'")
	writable := runnerTask(t, tasks, "a path the runner login can write or owns fails the run")
	assert.Contains(t, asText(writable["ansible.builtin.fail"].(map[string]any)["msg"]), "RUNNER-LOGIN-WRITABLE")
}

// The runner login's VM tier (roles/github-runner/tasks/vm-tier.yml): root's kernel copies outside its home, readable
// by its group; its ~/vm-kernels made as it; and rocketnet's scripts/vm-tier-missing conditions, checked as it, fail
// the run naming what is missing.
func TestRunnerLoginVMTier(t *testing.T) {
	t.Parallel()
	login := roleTaskFile(t, "unix-login.yml")
	tier := runnerTask(t, login, "the VM tier for the runner login")
	assert.Equal(t, "vm-tier.yml", asText(tier["ansible.builtin.include_tasks"]))
	assert.Equal(t, "nova_runner_vm_kernel | bool and ansible_facts['architecture'] == 'x86_64' and 'microsoft' not in (ansible_facts['kernel'] | lower)", asText(tier["when"]), "an x86_64 kernel, never WSL's")

	tasks := roleTaskFile(t, "vm-tier.yml")
	copies := asText(runnerTask(t, tasks, "the shared kernel copies and the running kernel's")["ansible.builtin.shell"])
	assert.Contains(t, copies, "dir={{ (nova_shared_dir ~ '/vm-kernels') | quote }}")
	assert.Contains(t, copies, `install -o root -g "$group" -m 0640 "/boot/vmlinuz-$r" "$dir/vmlinuz-$r"`)
	hook := asText(runnerTask(t, tasks, "the kernel hook that copies each image the host installs")["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, hook, "install -o root -g {{ github_runner_user | quote }} -m 0640")
	assert.Contains(t, hook, "getent group {{ github_runner_user | quote }} >/dev/null || exit 0", "a kernel package whose hook fails is left half configured")
	assert.NotContains(t, hook, "set -e", "the hook never fails")
	link := runnerTask(t, tasks, "the runner login's ~/vm-kernels names them")
	assert.Equal(t, "{{ github_runner_user }}", link["become_user"])

	check := asText(runnerTask(t, tasks, "the VM tier is whole for the runner login")["ansible.builtin.shell"])
	for _, want := range []string{"runuser -u {{ github_runner_user | quote }}", "command -v vng", "command -v qemu-system-x86_64",
		"[ -w /dev/kvm ]", `[ -r "$HOME/vm-kernels/vmlinuz-$r" ]`, `[ -d "/lib/modules/$r" ]`} {
		assert.Contains(t, check, want)
	}
	fail := runnerTask(t, tasks, "a VM tier that lacks anything fails the run")
	assert.Contains(t, asText(fail["ansible.builtin.fail"].(map[string]any)["msg"]), "VM-TIER-MISSING")
}
