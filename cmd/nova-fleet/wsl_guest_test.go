package main

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Unit tests of a WSL guest distro (README "A WSL guest distro"; record wsl_host): made, set and held from its host
// distro, which keeps interop; skipped by every play that would touch Windows, the tailnet node or port 22 from the
// guest; reached on its own port. They read the embedded plays and scripts as data: nothing is run.

// dump is a task's value as YAML text, for a map or list asText leaves empty.
func dump(v any) string {
	b, _ := yaml.Marshal(v) // ignored: decoded YAML always marshals
	return string(b)
}

func fileText(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(tree, name)
	require.NoError(t, err)
	return string(b)
}

// TestWSLGuestMadeFromItsHost: windows-runners ends a guest's own run first, then on the host makes and sets each guest
// (wsl-guest.yml) before the keepalive holds it; the import is the pinned root file system by its sha256, through the
// staged, proved runner-windows.ps1; the guest's settings go in as root on stdin, and a change stops it so it comes back
// on them.
func TestWSLGuestMadeFromItsHost(t *testing.T) {
	t.Parallel()
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(fileText(t, "windows-runners.yml")), &plays))
	tasks := tasksOf(t, plays[0])
	end := tasks[0]
	assert.Contains(t, end, "ansible.builtin.meta")
	assert.Equal(t, "nova_wsl_host is defined", asText(end["when"]), "a guest's own run sets nothing of Windows")
	guest := taskIndex(tasks, "the WSL guest distros (interop off) made and set")
	require.Positive(t, guest)
	assert.Less(t, guest, taskIndex(tasks, "WSL held running from boot"))
	assert.Contains(t, asText(tasks[guest]["when"]), "nova_wsl_guests")

	g := roleTaskFile(t, "wsl-guest.yml")
	imp := asText(runnerTask(t, g, "each guest distro, imported where it is missing")["ansible.builtin.shell"])
	for _, want := range []string{"{{ github_runner_win_stage_check }} &&", "-Action guest", "-Sha {{ github_runner_wsl_guest_rootfs_sha256 | quote }}"} {
		assert.Contains(t, imp, want)
	}
	setup := runnerTask(t, g, "each guest's own settings (interop off, its login and keys, its sshd port)")
	argv := dump(setup["ansible.builtin.command"])
	for _, want := range []string{"github_runner_wsl_exe", "root", "/bin/sh", "-s"} {
		assert.Contains(t, argv, want)
	}
	assert.Contains(t, asText(setup["ansible.builtin.command"].(map[string]any)["stdin"]), "wsl-guest-setup.sh")
	stop := runnerTask(t, g, "a guest whose settings changed stops, to come back on them (its keepalive starts it)")
	assert.Contains(t, dump(stop["ansible.builtin.command"]), "--terminate")
	assert.Contains(t, asText(stop["when"]), "restart=owed")

	d := fileText(t, roleDir+"/defaults/main.yml")
	assert.Contains(t, d, "github_runner_wsl_guest_rootfs_url: https://cloud-images.ubuntu.com/wsl/releases/24.04/20240423/")
	assert.Contains(t, d, "github_runner_wsl_guest_rootfs_sha256: 8251e27ffff381a4af5f41dcb94d867de3e0d9774a9241908ab34555d99315ea")

	ps := fileText(t, roleDir+"/files/runner-windows.ps1")
	i := strings.Index(ps, "  'guest' {")
	require.Positive(t, i)
	act := ps[i : i+strings.Index(ps[i:], "\n  'pagefile' {")]
	for _, want := range []string{"'--list --quiet'", "Seal-Dir $root @()", "Seal-Dir $Dir @()", "Get-FileHash", "GUEST-ROOTFS-SHA", "--import $Distro", "--version 2", "GUEST-IMPORT-FAILED"} {
		assert.Contains(t, act, want)
	}
	assert.Less(t, strings.Index(act, "Seal-Dir $Dir"), strings.Index(act, "Invoke-WebRequest"), "sealed before anything is put in it")
	assert.Less(t, strings.Index(act, "GUEST-ROOTFS-SHA"), strings.Index(act, "--import"), "checked before it is used")
}

// TestWSLGuestSetupTurnsInteropOff: the guest's /etc/wsl.conf is written whole with interop, the Windows PATH and the
// Windows drives off, its sshd on the port it is given (never 22), and its login takes keys added, never taken away.
func TestWSLGuestSetupTurnsInteropOff(t *testing.T) {
	t.Parallel()
	sh := fileText(t, roleDir+"/files/wsl-guest-setup.sh")
	for _, want := range []string{
		"[interop]\nenabled=false\nappendWindowsPath=false\n",
		"[automount]\nenabled=false\nmountFsTab=false\n",
		"[network]\nhostname=$name\n",
		"[user]\ndefault=$user\n",
		"Port $port",
		"'' | 22) echo \"GUEST-SETUP BAD-ARGS port=$port\"; exit 2",
		"for who in \"$user\" root; do",
		"grep -qxF \"$k\" \"$ak\" || printf",
		"systemctl disable ssh.socket",
		"/usr/sbin/sshd -t",
	} {
		assert.Contains(t, sh, want)
	}
	assert.NotContains(t, sh, "NOPASSWD", "the login gets no sudo: root is the guest's admin login")
}

// TestWSLGuestSetupLeavesSwitchedSSHD: once openssh.yml has switched a guest to nova-sshd (enabled, the distro units
// disabled, /etc/ssh/sshd_not_to_be_run), the setup leaves the distro units alone: no ssh.service enabled again and no
// restart owed for it, so a windows-runners run neither undoes the switch nor terminates the guest (captain-ci,
// 2026-12-17: every run re-enabled ssh.service and terminated the guest).
func TestWSLGuestSetupLeavesSwitchedSSHD(t *testing.T) {
	t.Parallel()
	sh := fileText(t, roleDir+"/files/wsl-guest-setup.sh")
	i := strings.Index(sh, "/usr/sbin/sshd -t\n")
	require.Positive(t, i)
	units := sh[i:strings.Index(sh, "echo \"GUEST-SETUP $name")]
	switched := "if [ -e /etc/ssh/sshd_not_to_be_run ] && systemctl is-enabled nova-sshd.service >/dev/null 2>&1; then\n\t:\nelif "
	require.Contains(t, units, switched)
	assert.Less(t, strings.Index(units, switched), strings.Index(units, "systemctl enable ssh.service"), "the distro unit is enabled only on the branch after it")
	assert.Equal(t, 1, strings.Count(units, "restart=owed"), "the one restart is the distro unit's own branch")
	assert.Equal(t, 1, strings.Count(sh, "systemctl enable ssh.service"))
}

// TestWSLGuestHeldByItsHost: each guest gets its own keepalive task (found by name, since its interop is off), its
// sshd is waited for on its port, and the host's watchdog is given every guest to watch.
func TestWSLGuestHeldByItsHost(t *testing.T) {
	t.Parallel()
	ka := fileText(t, roleDir+"/tasks/wsl-keepalive.yml")
	assert.Contains(t, ka, "-Action keepalive -Distro {{ item.name | quote }} -User {{ item.user | quote }}")
	assert.Contains(t, ka, "ansible.builtin.wait_for: { host: 127.0.0.1, port: \"{{ item.port }}\"")
	wd := fileText(t, roleDir+"/tasks/wsl-watchdog.yml")
	assert.Contains(t, wd, "-Guests {{ nova_wsl_guests | default([])")
	ps := fileText(t, roleDir+"/files/runner-windows.ps1")
	assert.Contains(t, ps, "$Distro -notmatch '^[A-Za-z0-9._-]+$'")
	assert.Contains(t, ps, "if ($Distro) { '--list --quiet' } else { '--list --running --quiet' }")
}

// TestWSLWatchdogWatchesEveryDistro: the tick probes the host distro and every guest of config.json (its keepalive, an
// exec in it, its sshd's port), WSL2 is up only when all answer (WslUp, WslWatch.tla), and rung 1 ends and starts every
// distro's keepalive around the one wsl --shutdown; install refuses a guest that is not registered or takes a port
// already used.
func TestWSLWatchdogWatchesEveryDistro(t *testing.T) {
	t.Parallel()
	ps := fileText(t, roleDir+"/files/wsl-watchdog.ps1")
	for _, want := range []string{
		"public static bool WslUp(bool[] distros)",
		"$wslOk = [NovaWslWatch]::WslUp($oks)",
		"if ($cfg.PSObject.Properties['guests']) { $watched += @($cfg.guests | Where-Object { $_ }) }",
		"[NovaWslWatch]::ProbeSshBanner('127.0.0.1', [int]$wd.sshPort, 5000)",
		"\"`\"$wslExe`\" -d $($wd.distro) -u $($wd.user) --exec /bin/true\"",
		"\"/End /TN `\"\\WSL2 keepalive ($($wd.distro))`\"\"",
		"\"/Run /TN `\"\\WSL2 keepalive ($($wd.distro))`\"\"",
		"guests = @($guestList)",
		"ConvertTo-Json -Compress -Depth 4",
		"\"NO-DISTRO guest=$($f[0])",
		"$ports -contains $gp",
	} {
		assert.Contains(t, ps, want)
	}
	assert.NotContains(t, ps, "$kaTask", "no keepalive is named for the host distro alone")
}

// TestWSLGuestSkipsWhatIsItsHosts: on a guest the tailscale role and the firewall do nothing (its node and its network
// are its host's), the audit leaves its Windows side to the host, openssh leaves WSL unless nova_openssh_wsl is set
// (and then switches the guest on its own ansible_port), the VM tier sees WSL by its kernel, and its runner login takes a uid of its own.
func TestWSLGuestSkipsWhatIsItsHosts(t *testing.T) {
	t.Parallel()
	ts := fileText(t, "roles/tailscale/tasks/main.yml")
	assert.Less(t, strings.Index(ts, "when: nova_wsl_host is defined"), strings.Index(ts, "- name: the platform"))
	fw := fileText(t, "roles/tailscale/tasks/firewall.yml")
	assert.Less(t, strings.Index(fw, "when: nova_wsl_host is defined"), strings.Index(fw, "- name: the IPv6 fragment guard (Linux)"), "the guard and the input chain are the host's")
	assert.Contains(t, fileText(t, "audit.yml"), "when: audit_wsl and nova_wsl_host is not defined")
	assert.Contains(t, fileText(t, "openssh.yml"), "(nova_wsl_host is defined or 'microsoft' in (ansible_facts['kernel'] | lower)) and not (nova_openssh_wsl | default(false) | bool)")
	login := roleTaskFile(t, "unix-login.yml")
	user := runnerTask(t, login, "the runner login (locked, its own group and kvm only)")
	assert.Equal(t, "{{ github_runner_wsl_guest_uid if nova_wsl_host is defined else omit }}", asText(user["ansible.builtin.user"].(map[string]any)["uid"]))
}

// TestWSLGuestReachedOnItsPort: ssh-names writes a guest's block under its name alone (its address is its host's) with
// its port, knows its keys at [address]:port, and the control node's check and the AIs' hops use the port; sshd's
// proofs connect on it.
func TestWSLGuestReachedOnItsPort(t *testing.T) {
	t.Parallel()
	cfg := fileText(t, "templates/ssh-names.config.j2")
	assert.Contains(t, cfg, "Host {{ h }}{{ (' ' ~ address) if address != h and port == 22 else '' }}")
	assert.Contains(t, cfg, "  Port {{ port }}")
	kh := fileText(t, "templates/ssh-names.known_hosts.j2")
	assert.Contains(t, kh, "'[' ~ hostvars[h].ansible_host ~ ']:' ~ port")
	sn := fileText(t, "ssh-names.yml")
	assert.Contains(t, sn, "{{ ('-p ' ~ hostvars[h].ansible_port ~ ' ') if (hostvars[h].ansible_port | default(22) | int) != 22 else '' }}{{ hostvars[h].ansible_host | quote }} true")
	assert.Contains(t, sn, "hostvars[a].ansible_port | default(22) | string, a, b, deny")
	assert.Contains(t, fileText(t, "sshd.yml"), `ConnectTimeout=15, -p, "{{ ansible_port | default(22) | string }}"]`)
}

// TestTailnetPolicyTestsGuestSSH: the policy's own tests (checked by Tailscale on every save) hold a guest's sshd port,
// tcp:2022, open from the control node and shut from every runner (a machine never logs in to another).
func TestTailnetPolicyTestsGuestSSH(t *testing.T) {
	t.Parallel()
	var accept, deny bool
	for _, r := range fleetPolicy()["tests"].([]any) {
		c := r.(map[string]any)
		acc, _ := c["accept"].([]any)
		den, _ := c["deny"].([]any)
		switch c["src"] {
		case "tag:control":
			accept = slices.Contains(acc, any("tag:runner:2022"))
		case "tag:runner":
			deny = slices.Contains(den, any("tag:runner:2022"))
		}
	}
	assert.True(t, accept, "the control node reaches a guest's sshd")
	assert.True(t, deny, "a runner does not")
}

// TestWSLGuestReviewGuards: the cold review's guards, each held as data. A guest's jobs open no AF_VSOCK socket (each
// unit denies the family, and the play proves it as the login under that property, with a witness); the guest's login
// and root authorize the control node's key alone; the guests' runner uid is free in the host distro; WSLg is off for
// the VM and the lockdown scan reads the WSL tmpfs mounts; the guest upgrades its packages and keeps them upgraded; its
// folder on Windows is proved closed on every run; and every runner group a scope names is read back from GitHub.
func TestWSLGuestReviewGuards(t *testing.T) {
	t.Parallel()
	unit := fileText(t, roleDir+"/templates/runner.service.j2")
	assert.Contains(t, unit, "{% if github_runner_deny_vsock | bool %}")
	assert.Contains(t, unit, "RestrictAddressFamilies=~AF_VSOCK")
	assert.Contains(t, fileText(t, roleDir+"/defaults/main.yml"), `github_runner_deny_vsock: "{{ 'microsoft' in (ansible_facts['kernel'] | lower) }}"`)
	vs := fileText(t, roleDir+"/tasks/wsl-vsock-check.yml")
	for _, want := range []string{"RestrictAddressFamilies=~AF_VSOCK", "SystemCallArchitectures=native", "SystemCallFilter=~io_uring_setup io_uring_enter io_uring_register",
		"{ name: witness, props: [] }", "RUNNER-VSOCK-OPEN", `$1 == "Seccomp:"`, "(restart owed)", "lookup('ansible.builtin.file', 'vsock-probe.py')"} {
		assert.Contains(t, vs, want)
	}
	probe := fileText(t, roleDir+"/files/vsock-probe.py")
	for _, want := range []string{"socket.AF_VSOCK", `\xcd\x80`, "0x40", "libc.syscall(425, 4, params)", "os.fork()"} {
		assert.Contains(t, probe, want, "each route tried in a child: socket(2), the 32-bit socketcall, io_uring")
	}
	for _, want := range []string{"SystemCallArchitectures=native", "SystemCallFilter=~io_uring_setup io_uring_enter io_uring_register"} {
		assert.Contains(t, unit, want)
	}
	unix := roleTaskFile(t, "unix.yml")
	assert.Less(t, taskIndex(unix, "each wanted runner"), taskIndex(unix, "no job reaches the Windows host's vsock services (WSL2)"), "proved once the units are written")

	g := roleTaskFile(t, "wsl-guest.yml")
	assert.Equal(t, "controlkey", asText(runnerTask(t, g, "the control node's key (the guest's login and root authorize it alone)")["ansible.builtin.include_role"].(map[string]any)["name"]))
	assert.Contains(t, asText(runnerTask(t, g, "the guests' runner uid is free here")["ansible.builtin.assert"].(map[string]any)["that"]), "rc == 2")
	assert.Equal(t, "guiApplications=false", asText(runnerTask(t, g, "WSLg off in .wslconfig")["ansible.builtin.lineinfile"].(map[string]any)["line"]))
	assert.NotContains(t, fileText(t, roleDir+"/tasks/wsl-guest.yml"), "NOPASSWD")

	sh := fileText(t, roleDir+"/files/wsl-guest-setup.sh")
	assert.Contains(t, sh, "full-upgrade")
	assert.Contains(t, sh, `APT::Periodic::Unattended-Upgrade "1";`)

	ps := fileText(t, roleDir+"/files/runner-windows.ps1")
	i := strings.Index(ps, "  'guest' {")
	act := ps[i : i+strings.Index(ps[i:], "\n  'pagefile' {")]
	assert.Less(t, strings.Index(act, "[NovaTree]::OpenPath($Disk, [string[]]@($root, $Dir), $Openers)"), strings.Index(act, `"GUEST $Distro ok dir=$Dir"`), "a registered guest's folder is proved closed on every run")

	lock := fileText(t, roleDir+"/tasks/lockdown.yml")
	assert.Contains(t, lock, "grep -E '^/mnt/wslg?(/|$)'")

	scope := roleTaskFile(t, "scope.yml")
	assert.Less(t, taskIndex(scope, "the scope's GitHub runner group, read back before any runner is set"), taskIndex(scope, "Linux and macOS"))
	gc := fileText(t, roleDir+"/tasks/group-check.yml")
	for _, want := range []string{"actions/runner-groups", "--paginate", "@refs/heads/main$", "RUNNER-GROUP-REFUSED", "github_runner_group_workflows"} {
		assert.Contains(t, gc, want)
	}
}

// TestWindowsAdminRunnerDriveRootSealed: on a machine with an administrator runner the drive root lets ordinary accounts
// make folders only, and the folders every build reads above it (.cargo, .git, node_modules) are made sealed and empty
// before the admin root is trusted; the job-started hook refuses every administrator job unless each is in exactly that
// state (absent too), the same list in both scripts.
func TestWindowsAdminRunnerDriveRootSealed(t *testing.T) {
	t.Parallel()
	ps := fileText(t, roleDir+"/files/runner-windows.ps1")
	assert.Contains(t, ps, "$DriveRootFolders = @('.cargo', '.git', 'node_modules')")
	i := strings.Index(ps, "      Close-DriveRoot (Split-Path $Dir)\n      Assert-Above (Split-Path $Dir)\n      Seal-DriveRootFolders (Split-Path $Dir)\n      Seal-Dir (Split-Path $Dir) @()\n")
	assert.Positive(t, i, "the root closed, then proved, then its build folders sealed, before the admin root")
	hook := fileText(t, roleDir+"/files/ci-rules/nova-ci-rules.ps1")
	assert.Contains(t, hook, "return Get-RootFolderRefusal ([IO.Path]::GetPathRoot($here))")
	assert.Contains(t, hook, "foreach ($n in '.cargo', '.git', 'node_modules')")
	for _, want := range []string{"owner=$owner", "'inherits'", "ace=", "'not empty'", "missing or unreadable"} {
		assert.Contains(t, hook, want)
	}
}
