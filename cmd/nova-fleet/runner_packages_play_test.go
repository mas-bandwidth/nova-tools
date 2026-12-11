package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// runner_packages_play_test.go pins the runner-packages play (cmd/nova-fleet/README.md, "runner-packages"): the packages a CI
// runner's tests need, from nova_runner_packages, installed as packages and nothing more. The tests start their own
// PostgreSQL (initdb, pg_ctl), so the role starts no server, runs no `brew services` and enables no unit; and a package
// already on the machine is adopted as it is, so every install task works only on what the presence check found
// missing (mini-m5's postgresql@18 is adopted with changed=0).

const runnerPackagesRole = "roles/runner-packages"

// runnerPackagesTasks is every task of the role, from each of its task files, blocks inlined, keyed by file.
func runnerPackagesTasks(t *testing.T) map[string][]map[string]any {
	t.Helper()
	files, err := filepath.Glob(runnerPackagesRole + "/tasks/*.yml")
	require.NoError(t, err)
	require.NotEmpty(t, files, "the role has no task files")
	out := map[string][]map[string]any{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		var raw []any
		require.NoError(t, yaml.Unmarshal(b, &raw), f)
		out[filepath.Base(f)] = flattenTasks(t, mapsOf(t, raw))
	}
	return out
}

// taskText is everything a task says, as YAML: its module arguments, loop and when.
func taskText(t *testing.T, task map[string]any) string {
	t.Helper()
	b, err := yaml.Marshal(task)
	require.NoError(t, err)
	return string(b)
}

func TestRunnerPackagesPlayTargetsTheBenchAndRunnerGroups(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("runner-packages.yml")
	require.NoError(t, err)
	assert.NotEmpty(t, header(string(b), "purpose"), "the play's purpose line is what nova-fleet plays prints")
	var docs []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &docs))
	require.Len(t, docs, 1)
	assert.Equal(t, "{{ ('bench:runner:&' ~ nova_join_host) if nova_join_host is defined else 'bench:runner' }}", docs[0]["hosts"], "a bench runs the same gates as a runner, so it has the same packages")
	assert.NotContains(t, docs[0], "become", "brew refuses root: the play runs as the login, a task becomes root only where apt needs it")
	roles, _ := docs[0]["roles"].([]any)
	assert.Equal(t, []any{"runner-packages"}, roles)
	assert.True(t, slices.Contains(plays(tree), "runner-packages"), "nova-fleet lists the play")
}

// runnerPackagesVars is what a vars file says about the play: the lists, the switches and the paths.
type runnerPackagesVars struct {
	Packages  map[string][]string `yaml:"nova_runner_packages"`
	Foreign   []string            `yaml:"nova_runner_foreign_architectures"`
	VMKernel  *bool               `yaml:"nova_runner_vm_kernel"`
	PortsURI  string              `yaml:"nova_runner_ports_uri"`
	KernelDir string              `yaml:"nova_runner_vm_kernel_dir"`
}

func readRunnerPackagesVars(t *testing.T, path string) runnerPackagesVars {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var vars runnerPackagesVars
	require.NoError(t, yaml.Unmarshal(b, &vars), path)
	return vars
}

// The defaults: a CI toolchain for Linux and macOS, big-endian builds included. A package of a foreign architecture
// (`libsodium-dev:s390x`) is fetched only once its architecture is enabled, so each `<name>:<arch>` the default list
// names is of an architecture the defaults enable, and the s390x libraries a big-endian build links are there; the VM
// tier's kernel copies are on.
func TestRunnerPackagesDefaults(t *testing.T) {
	t.Parallel()
	vars := readRunnerPackagesVars(t, "group_vars/all.yml")
	assert.Equal(t, []string{"postgresql@18", "cmake", "libsodium", "pkgconf", "ccache", "gh", "git"}, vars.Packages["darwin"])
	debian := vars.Packages["debian"]
	assert.Greater(t, len(debian), 50, "the debian list is the fleet's toolchain, not a stub")
	for _, want := range []string{"build-essential", "cmake", "clang", "golang-go", "valgrind", "podman", "postgresql-client-18", "redis-server", "gh"} {
		assert.Contains(t, debian, want)
	}
	for _, want := range []string{"libwayland-dev", "wayland-protocols", "libxkbcommon-dev", "libdecor-0-dev", "libfontconfig-dev", "pkg-config", "fonts-dejavu-core"} {
		assert.Contains(t, debian, want, "a Linux desktop window's build and its headless screenshots")
	}
	for _, want := range []string{"libvulkan1", "mesa-vulkan-drivers"} {
		assert.Contains(t, debian, want, "headless Vulkan: the loader and Lavapipe")
	}
	assert.Len(t, slices.Compact(slices.Sorted(slices.Values(debian))), len(debian), "a package is listed once")
	require.NotNil(t, vars.Foreign, "nova_runner_foreign_architectures has a default")
	assert.Equal(t, []string{"s390x"}, vars.Foreign, "s390x, for the big-endian build")
	for _, p := range debian {
		if _, arch, ok := strings.Cut(p, ":"); ok {
			assert.Contains(t, vars.Foreign, arch, "%s: a package of an architecture the defaults do not enable", p)
		}
	}
	for _, want := range []string{"libsodium-dev:s390x", "libbpf-dev:s390x", "libxdp-dev:s390x", "libstdc++6:s390x", "gcc-s390x-linux-gnu", "g++-s390x-linux-gnu", "qemu-user", "qemu-user-binfmt"} {
		assert.Contains(t, debian, want, "the big-endian build's toolchain")
	}
	require.NotNil(t, vars.VMKernel, "nova_runner_vm_kernel has a default")
	assert.True(t, *vars.VMKernel, "the VM tier is on for every bench and runner")
	assert.Equal(t, "http://ports.ubuntu.com/ubuntu-ports/", vars.PortsURI)
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}/vm-kernels", vars.KernelDir)
}

// taskNamed is the one task of the role's file whose name is name.
func taskNamed(t *testing.T, file, name string) map[string]any {
	t.Helper()
	for _, task := range runnerPackagesTasks(t)[file] {
		if asText(task["name"]) == name {
			return task
		}
	}
	require.Failf(t, "no such task", "%s has no task %q", file, name)
	return nil
}

// A foreign architecture (libsodium-dev:s390x) is enabled in dpkg only where dpkg lacks it, fetched from its own ports
// source restricted to it, and the apt cache is refreshed after either changes; every step is skipped unless the
// list names one, and only on Debian/Ubuntu.
func TestRunnerPackagesForeignArchitectures(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerPackagesRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "include_tasks: debian-arch.yml\n  when: rp_os == 'debian' and nova_runner_foreign_architectures | length > 0")

	add := taskNamed(t, "debian-arch.yml", "dpkg adds the architectures it lacks")
	text := taskText(t, add)
	assert.Contains(t, text, "dpkg --add-architecture")
	assert.Contains(t, text, "difference(rp_foreign_have.stdout_lines)", "only the architectures dpkg does not print")
	assert.Contains(t, asText(add["when"]), "not ansible_check_mode")

	src := taskNamed(t, "debian-arch.yml", "a ports source for each foreign architecture")
	tmpl, _ := src["ansible.builtin.template"].(map[string]any)
	require.NotNil(t, tmpl)
	assert.Equal(t, "/etc/apt/sources.list.d/ubuntu-ports-{{ item }}.sources", tmpl["dest"])
	assert.Equal(t, "nova_runner_foreign_architectures", strings.Trim(asText(src["loop"]), "{} "))

	refresh := taskNamed(t, "debian-arch.yml", "apt reads the changed sources")
	for _, r := range []string{"rp_native_restricted is changed", "rp_ports_source is changed", "rp_arch_added is changed"} {
		assert.Contains(t, asText(refresh["when"]), r)
	}
}

// A one-line /etc/apt/sources.list (Ubuntu 22.04's form) is never edited: an unrestricted line in it is refused, naming
// the fix. ubuntu.sources (deb822) is edited only when none of its sources names an architecture.
func TestRunnerPackagesNativeSourcesAreRestrictedSafely(t *testing.T) {
	t.Parallel()
	for _, task := range runnerPackagesTasks(t)["debian-arch.yml"] {
		for _, m := range []string{"ansible.builtin.replace", "ansible.builtin.lineinfile", "ansible.builtin.template", "ansible.builtin.copy"} {
			if args, ok := task[m].(map[string]any); ok {
				assert.NotEqual(t, "/etc/apt/sources.list", asText(args["path"])+asText(args["dest"]), "task %q edits the one-line sources", task["name"])
			}
		}
	}
	oneline := taskNamed(t, "debian-arch.yml", "the one-line sources name an architecture")
	assert.Contains(t, taskText(t, oneline), "rp_oneline_open | length == 0")
	mixed := taskNamed(t, "debian-arch.yml", "ubuntu.sources names an architecture in all of its sources or in none")
	assert.NotNil(t, mixed["ansible.builtin.assert"])
	restrict := taskNamed(t, "debian-arch.yml", "the native sources are restricted to the native architecture")
	assert.Equal(t, "rp_stanzas_open | length > 0", asText(restrict["when"]))
}

// The VM tier's kernel image: a postinst hook keeps a copy of every kernel the host installs, the run copies the
// running one's, and the login joins kvm; all of it only under nova_runner_vm_kernel, only on Debian/Ubuntu.
func TestRunnerPackagesVMKernel(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerPackagesRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "include_tasks: debian-vm-kernel.yml\n  when: rp_os == 'debian' and nova_runner_vm_kernel | bool")

	hook := taskNamed(t, "debian-vm-kernel.yml", "the kernel hook that copies each image the host installs")
	tmpl, _ := hook["ansible.builtin.template"].(map[string]any)
	require.NotNil(t, tmpl)
	assert.Equal(t, "/etc/kernel/postinst.d/zz-nova-vm-kernel", tmpl["dest"])
	assert.Equal(t, "0755", tmpl["mode"])
	src, err := os.ReadFile("roles/runner-packages/templates/vm-kernel.postinst.j2")
	require.NoError(t, err)
	assert.NotContains(t, string(src), "set -e", "a kernel package whose hook fails is left half configured")
	assert.True(t, strings.HasSuffix(string(src), "\nexit 0\n"), "the hook never fails")

	img := taskNamed(t, "debian-vm-kernel.yml", "the running kernel's image, readable by the login")
	cp, _ := img["ansible.builtin.copy"].(map[string]any)
	require.NotNil(t, cp)
	assert.Equal(t, "/boot/vmlinuz-{{ ansible_facts['kernel'] }}", cp["src"])
	assert.Equal(t, true, cp["remote_src"])
	assert.Equal(t, "{{ nova_runner_vm_kernel_dir }}/vmlinuz-{{ ansible_facts['kernel'] }}", cp["dest"])
	assert.Equal(t, "0600", cp["mode"])

	kvm := taskNamed(t, "debian-vm-kernel.yml", "the login is in kvm")
	user, _ := kvm["ansible.builtin.user"].(map[string]any)
	require.NotNil(t, user)
	assert.Equal(t, true, user["append"], "joining kvm keeps the login's other groups")
	assert.Equal(t, []any{"kvm"}, user["groups"])

	absent := taskNamed(t, "debian-vm-kernel.yml", "the running kernel has its image")
	msg := asText(absent["ansible.builtin.assert"].(map[string]any)["fail_msg"])
	assert.Contains(t, msg, "add linux-image-{{ ansible_facts['kernel'] }} to nova_runner_packages.debian", "the refusal names the package that provides it")
}

// binfmtTasks are the tasks of debian-binfmt.yml that may name systemd-binfmt: its restart (a oneshot unit that loads
// binfmt.d and exits, no server; TestRunnerPackagesRegistersBinfmt pins it) and the two lines that print the command.
var binfmtTasks = []string{"systemd-binfmt loads binfmt.d again", "would register the handlers", "the kernel runs arm64 binaries through qemu"}

// TestRunnerPackagesStartsNoServer fails when a task starts, enables or registers a service: a service module, a
// LaunchAgent or unit file, `brew services`, pg_ctl, initdb or launchctl.
func TestRunnerPackagesStartsNoServer(t *testing.T) {
	t.Parallel()
	modules := []string{"ansible.builtin.service", "ansible.builtin.systemd", "ansible.builtin.systemd_service", "community.general.launchd",
		"ansible.builtin.cron", "community.general.homebrew_services", "ansible.windows.win_service"}
	// The files the role writes: apt sources, the kernel hook, the VM tier's kernel copies and TLC's jar; never a unit or an agent.
	writes := []string{"/etc/apt/sources.list.d/", "/etc/kernel/postinst.d/", "{{ nova_runner_vm_kernel_dir }}/", "{{ nova_runner_tla_jar }}",
		"/etc/apparmor.d/bwrap-userns-restrict"}
	for file, tasks := range runnerPackagesTasks(t) {
		for _, task := range tasks {
			name := asText(task["name"])
			if file == "debian-binfmt.yml" && slices.Contains(binfmtTasks, name) {
				continue
			}
			for _, m := range modules {
				assert.NotContains(t, task, m, "%s: task %q: the role installs packages and starts nothing", file, name)
			}
			for _, m := range []string{"ansible.builtin.template", "ansible.builtin.copy"} {
				if args, ok := task[m].(map[string]any); ok {
					dest := asText(args["dest"])
					assert.True(t, slices.ContainsFunc(writes, func(w string) bool { return strings.HasPrefix(dest, w) }),
						"%s: task %q writes %s: the role writes only apt sources, the kernel hook, kernel copies, TLC's jar and the bwrap profile", file, name, dest)
				}
			}
			text := taskText(t, task)
			for _, word := range []string{"services", "pg_ctl", "initdb", "launchctl", "systemctl", "postgres -D", "enabled: true"} {
				assert.NotContains(t, text, word, "%s: task %q: the role installs packages and starts nothing", file, name)
			}
		}
	}
}

// TestRunnerPackagesInstallsOnlyWhatIsMissing fails on an install task that does not work from the presence check:
// each one loops over rp_missing (the wanted packages the check did not find), is skipped under --check, and comes
// after the task that registers what is present. The --check twin prints WOULD-INSTALL for the same list.
func TestRunnerPackagesInstallsOnlyWhatIsMissing(t *testing.T) {
	t.Parallel()
	installs, would := 0, 0
	for file, tasks := range runnerPackagesTasks(t) {
		checked := false
		for _, task := range tasks {
			name := asText(task["name"])
			text := taskText(t, task)
			if strings.Contains(text, "rp_present:") {
				checked = true
			}
			// a command that installs, or a package module given names (an apt task with no name only refreshes the cache)
			command := task["ansible.builtin.command"] != nil || task["ansible.builtin.shell"] != nil
			apt, _ := task["ansible.builtin.apt"].(map[string]any)
			installer := (command && (strings.Contains(text, " install ") || strings.Contains(text, " install\n"))) ||
				(apt != nil && apt["name"] != nil && apt["state"] != "absent") || task["ansible.builtin.package"] != nil || task["community.general.homebrew"] != nil
			if strings.Contains(text, "WOULD-INSTALL") {
				would++
				assert.Contains(t, asText(task["when"]), "ansible_check_mode", "%s: task %q", file, name)
				assert.Contains(t, text, "rp_missing", "%s: task %q reports what is missing", file, name)
				continue
			}
			if !installer || file == "debian-bwrap.yml" { // apparmor-profiles, pinned by TestRunnerPackagesBwrapProfile
				continue
			}
			installs++
			assert.True(t, checked, "%s: task %q installs before the presence check", file, name)
			assert.Contains(t, text, "rp_missing", "%s: task %q installs only what the presence check found missing", file, name)
			assert.Contains(t, asText(task["when"]), "not ansible_check_mode", "%s: task %q changes nothing under --check", file, name)
			assert.NotContains(t, text, "upgrade", "%s: task %q never upgrades what is there", file, name)
			assert.NotContains(t, text, "reinstall", "%s: task %q never reinstalls what is there", file, name)
		}
	}
	assert.Equal(t, 2, installs, "one install task per OS (brew on darwin, apt on debian)")
	assert.Equal(t, 2, would, "one WOULD-INSTALL task per OS")
}

// TestRunnerPackagesRemovesOnlyTheNamedAbsent pins the removal: only nova_runner_packages_absent's names that dpkg has,
// apt remove with no purge and no autoremove (nothing else a package pulled in goes with it), skipped under --check with
// a WOULD-REMOVE twin; by default ansible and ansible-core on Debian.
func TestRunnerPackagesRemovesOnlyTheNamedAbsent(t *testing.T) {
	t.Parallel()
	which := taskNamed(t, "debian.yml", "the packages to remove that dpkg has")
	sf, _ := which["ansible.builtin.set_fact"].(map[string]any)
	require.NotNil(t, sf)
	assert.Equal(t, "{{ nova_runner_packages_absent['debian'] | default([]) | select('in', ansible_facts.packages) | list }}", sf["rp_unwanted"])
	rm := taskNamed(t, "debian.yml", "apt remove the unwanted packages")
	apt, _ := rm["ansible.builtin.apt"].(map[string]any)
	require.NotNil(t, apt)
	assert.Equal(t, "{{ rp_unwanted }}", apt["name"])
	assert.Equal(t, "absent", apt["state"])
	assert.Equal(t, false, apt["purge"])
	assert.Equal(t, false, apt["autoremove"])
	assert.Contains(t, asText(rm["when"]), "not ansible_check_mode")
	would := taskNamed(t, "debian.yml", "would remove the unwanted packages")
	assert.Contains(t, taskText(t, would), "WOULD-REMOVE")
	assert.Contains(t, asText(would["when"]), "ansible_check_mode")
	var vars struct {
		Absent map[string][]string `yaml:"nova_runner_packages_absent"`
		GPU    []string            `yaml:"nova_runner_gpu_hosts"`
	}
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(b, &vars))
	assert.Equal(t, map[string][]string{"debian": {"ansible", "ansible-core"}}, vars.Absent,
		"a runner's own ansible-playbook makes its functional tier run the play tests the others skip")
	assert.Empty(t, vars.GPU, "no host joins render by default")
}

// TestRunnerPackagesGPUHostsJoinRender pins the GPU step: only for a host named in nova_runner_gpu_hosts, the fleet login
// joins render (append: its other groups kept) and nothing else; a named host with no render group is refused.
func TestRunnerPackagesGPUHostsJoinRender(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerPackagesRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "include_tasks: debian-gpu.yml\n  when: rp_os == 'debian' and inventory_hostname in nova_runner_gpu_hosts")
	join := taskNamed(t, "debian-gpu.yml", "the login is in render")
	user, _ := join["ansible.builtin.user"].(map[string]any)
	require.NotNil(t, user)
	assert.Equal(t, "{{ ansible_facts['user_id'] }}", user["name"])
	assert.Equal(t, []any{"render"}, user["groups"])
	assert.Equal(t, true, user["append"], "joining render keeps the login's other groups")
	refuse := taskNamed(t, "debian-gpu.yml", "the host has a render group")
	assert.Contains(t, asText(refuse["ansible.builtin.assert"].(map[string]any)["that"]), "rp_render_group.rc == 0")
}

// TestRunnerPackagesReportsOneLinePerHost pins the receipt line.
func TestRunnerPackagesReportsOneLinePerHost(t *testing.T) {
	t.Parallel()
	found := 0
	for _, tasks := range runnerPackagesTasks(t) {
		for _, task := range tasks {
			if text := taskText(t, task); strings.Contains(text, "RUNNER-PACKAGES host=") {
				found++
				for _, field := range []string{"host={{ inventory_hostname }}", "wanted=", "present=", "installed="} {
					assert.Contains(t, text, field)
				}
				assert.Equal(t, false, task["changed_when"], "the receipt changes nothing")
			}
		}
	}
	assert.Equal(t, 1, found, "one RUNNER-PACKAGES line per host")
}

// A WSL2 machine (captain) has no /boot/vmlinuz-<version> and no kvm group, so the VM tier's step is skipped there,
// found the way the github-runner role finds WSL (/proc/sys/fs/binfmt_misc/WSLInterop), instead of stopping the run.
func TestRunnerPackagesVMKernelSkipsWSL(t *testing.T) {
	t.Parallel()
	wsl := taskNamed(t, "main.yml", "a WSL machine (no /boot kernel image, no kvm)")
	stat, _ := wsl["ansible.builtin.stat"].(map[string]any)
	require.NotNil(t, stat)
	assert.Equal(t, "/proc/sys/fs/binfmt_misc/WSLInterop", stat["path"])
	vm := taskNamed(t, "main.yml", "the kernel image a VM of the host's own kernel boots (Debian, Ubuntu; not WSL)")
	assert.Contains(t, asText(vm["when"]), "not rp_wsl.stat.exists")
	assert.Contains(t, asText(vm["when"]), "'microsoft' not in (ansible_facts['kernel'] | lower)", "a WSL guest distro, interop off, by its kernel")
}

// TestRunnerPackagesBwrapProfile pins the bwrap step: on Debian and Ubuntu, only where the sysctl restricts user
// namespaces, /usr/bin/bwrap is there and no bwrap profile is loaded, apparmor-profiles' bwrap-userns-restrict is
// copied into /etc/apparmor.d and loaded (none of it under --check), both its profiles are checked loaded, and bwrap
// with its own network namespace is run as the login (no become). The sysctl is read, never written.
func TestRunnerPackagesBwrapProfile(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerPackagesRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "include_tasks: debian-bwrap.yml\n  when: rp_os == 'debian'")
	assert.Less(t, strings.Index(string(b), "include_tasks: debian.yml"), strings.Index(string(b), "include_tasks: debian-bwrap.yml"), "bwrap comes from the debian list, installed first")
	f, err := os.ReadFile(runnerPackagesRole + "/tasks/debian-bwrap.yml")
	require.NoError(t, err)
	for _, bad := range []string{"sysctl -w", "sysctl:", "ansible.posix.sysctl", "/etc/sysctl", "aa-disable", "aa-complain", "> /proc"} {
		assert.NotContains(t, string(f), bad, "the restriction stays for every other program")
	}
	state := taskNamed(t, "debian-bwrap.yml", "what bwrap needs")
	write := asText(state["ansible.builtin.set_fact"].(map[string]any)["rp_bwrap_write"])
	for _, w := range []string{"restrict=1", "bwrap=present", "profile=none"} {
		assert.Contains(t, write, w)
	}
	for _, name := range []string{"apt install apparmor-profiles (bwrap-userns-restrict is one of its extras)", "bwrap-userns-restrict into /etc/apparmor.d", "load it"} {
		task := taskNamed(t, "debian-bwrap.yml", name)
		assert.Contains(t, asText(task["when"]), "not ansible_check_mode", "%s changes nothing under --check", name)
		assert.Equal(t, true, task["become"], name)
	}
	cp := taskNamed(t, "debian-bwrap.yml", "bwrap-userns-restrict into /etc/apparmor.d")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "/usr/share/apparmor/extra-profiles/bwrap-userns-restrict", cp["src"])
	assert.Equal(t, true, cp["remote_src"])
	loaded := taskText(t, taskNamed(t, "debian-bwrap.yml", "bwrap and unpriv_bwrap are loaded"))
	assert.Contains(t, loaded, "^bwrap (")
	assert.Contains(t, loaded, "^unpriv_bwrap (")
	proof := taskNamed(t, "debian-bwrap.yml", "bwrap makes its own network namespace as the login")
	assert.Nil(t, proof["become"], "the proof runs as the login")
	assert.Equal(t, []any{"/usr/bin/bwrap", "--unshare-net", "--ro-bind", "/", "/", "/bin/true"}, proof["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, asText(proof["when"]), "rp_bwrap_restricted")
}

// TestRunnerPackagesRegistersBinfmt pins the binfmt step: systemd-binfmt registers qemu-user-binfmt's handlers only at
// boot, so a machine that got the package since its last boot runs no arm64 binary. After the apt install, only where
// systemd runs, not on WSL (its interop is a binfmt entry systemd-binfmt's stop drops) and not on arm64, systemd-binfmt
// is restarted only where the package is installed and the kernel's qemu-aarch64 entry is not enabled (so a second run
// changes nothing), never under --check, and the entry is then held to enabled.
func TestRunnerPackagesRegistersBinfmt(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerPackagesRole + "/tasks/main.yml")
	require.NoError(t, err)
	main := string(b)
	assert.Less(t, strings.Index(main, "include_tasks: debian.yml"), strings.Index(main, "include_tasks: debian-binfmt.yml"), "the handlers come from the debian list, installed first")
	include := taskNamed(t, "main.yml", "qemu-user-binfmt's handlers, registered without a reboot (Debian, Ubuntu with systemd; not WSL, not arm64)")
	when := asText(include["when"])
	for _, w := range []string{"rp_os == 'debian'", "ansible_facts['service_mgr'] | default('') == 'systemd'", "ansible_facts['architecture'] != 'aarch64'",
		"not rp_binfmt_wsl.stat.exists", "'microsoft' not in (ansible_facts['kernel'] | lower)"} {
		assert.Contains(t, when, w)
	}
	wsl := taskNamed(t, "main.yml", "a WSL machine (its interop is a binfmt entry)")
	assert.Equal(t, "/proc/sys/fs/binfmt_misc/WSLInterop", asText(wsl["ansible.builtin.stat"].(map[string]any)["path"]))

	facts := taskNamed(t, "debian-binfmt.yml", "the packages installed, after the install above")
	assert.NotNil(t, facts["ansible.builtin.package_facts"], "the package may have come on in this run")
	for _, name := range []string{"the kernel's qemu-aarch64 entry", "the kernel's qemu-aarch64 entry, after the restart"} {
		probe := taskNamed(t, "debian-binfmt.yml", name)
		assert.Equal(t, []any{"head", "-n", "1", "/proc/sys/fs/binfmt_misc/qemu-aarch64"}, probe["ansible.builtin.command"].(map[string]any)["argv"], name)
		assert.Equal(t, false, probe["changed_when"], name)
		assert.Nil(t, probe["become"], "%s: the entry is readable by any login", name)
	}
	restart := taskNamed(t, "debian-binfmt.yml", "systemd-binfmt loads binfmt.d again")
	assert.Equal(t, map[string]any{"name": "systemd-binfmt.service", "state": "restarted"}, restart["ansible.builtin.systemd_service"], "restarted, never enabled or started for good")
	assert.Equal(t, true, restart["become"])
	assert.Equal(t, "not ansible_check_mode and rp_binfmt_package == 'present' and rp_binfmt_entry != 'enabled'", asText(restart["when"]), "only where the entry is not already enabled")
	held := taskNamed(t, "debian-binfmt.yml", "the kernel runs arm64 binaries through qemu")
	a := held["ansible.builtin.assert"].(map[string]any)
	assert.Contains(t, asText(a["that"]), "rp_binfmt_after.stdout == 'enabled'")
	assert.Contains(t, asText(a["fail_msg"]), "BINFMT FAIL host=")
	assert.Contains(t, asText(a["fail_msg"]), "; run: ")
	would := taskNamed(t, "debian-binfmt.yml", "would register the handlers")
	assert.Contains(t, taskText(t, would), "WOULD-REGISTER-BINFMT")
	assert.Contains(t, asText(would["when"]), "ansible_check_mode")
	receipt := taskText(t, taskNamed(t, "debian-binfmt.yml", "the binfmt receipt"))
	for _, field := range []string{"BINFMT host={{ inventory_hostname }}", "package=", "entry=", "registered="} {
		assert.Contains(t, receipt, field)
	}

	var reqs []string
	for _, f := range requirementLines(t) {
		if f[0] == "qemu-aarch64 binfmt" {
			reqs = f
		}
	}
	require.NotNil(t, reqs, "the audit holds every runner to the entry")
	assert.Equal(t, []string{"qemu-aarch64 binfmt", "amd64,not-wsl", "runner-packages", "grep -qx enabled /proc/sys/fs/binfmt_misc/qemu-aarch64"}, reqs)
}
