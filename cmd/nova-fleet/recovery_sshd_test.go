package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// recovery_sshd_test.go: the recovery sshd is the way in when nova-sshd is broken (space, 2026-12-15: /opt/nova
// removed, every new connection reset). The failures these pin: a recovery path that shares anything with nova-sshd
// (its tree under /opt/nova, its config, its /run/sshd, its port), that takes a password or a classical key, that
// listens off the tailnet, or whose build drifts from openssh.yml's verified one.

func recoveryPlay(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("recovery-sshd.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	require.Len(t, plays, 1)
	return plays[0]
}

// recoveryTasks is every task by name, a block's tasks too.
func recoveryTasks(t *testing.T) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, raw := range anyList(recoveryPlay(t)["tasks"]) {
		task := raw.(map[string]any)
		out[asText(task["name"])] = task
		for _, b := range anyList(task["block"]) {
			out[asText(b.(map[string]any)["name"])] = b.(map[string]any)
		}
	}
	return out
}

func recoveryTask(t *testing.T, name string) map[string]any {
	t.Helper()
	task, ok := recoveryTasks(t)[name]
	require.True(t, ok, "no task named %q", name)
	return task
}

func recoveryContent(t *testing.T, name string) string {
	t.Helper()
	return asText(secondMap(recoveryTask(t, name)["ansible.builtin.copy"])["content"])
}

// The build is openssh.yml's own, task for task: the same pinned, checksummed, signature-checked release, so the two
// plays share the control node's cache and never drift.
func TestRecoverySSHDBuildIsOpenSSHs(t *testing.T) {
	t.Parallel()
	_, byName, _ := opensshOrder(t)
	theirs := anyList(byName["build from the verified release"]["block"])
	ours := anyList(recoveryTask(t, "build from the verified release")["block"])
	require.NotEmpty(t, theirs)
	assert.Equal(t, theirs, ours)
	vars := recoveryPlay(t)["vars"].(map[string]any)
	ovars := opensshPlay(t)["vars"].(map[string]any)
	for _, k := range []string{"openssh_prefix", "openssh_artifact_name", "openssh_artifact", "openssh_build_host", "openssh_build_dir", "openssh_build_packages"} {
		assert.Equal(t, ovars[k], vars[k], k)
	}
	assert.Equal(t, ovars["openssh_writable_test"], vars["recovery_writable_test"])
}

// Nothing of /opt/nova: the prefix is under /usr/local/lib, no task writes, reads as a path or runs from the build's
// prefix, and the config, socket and unit name none of it. The build's prefix appears only as the build's own
// (configure, the tarball's member name, which is stripped).
func TestRecoverySSHDNeverUsesOptNova(t *testing.T) {
	t.Parallel()
	d := opensshDefaults(t)
	assert.Equal(t, "/usr/local/lib/nova-recovery-ssh", d["nova_recovery_root"])
	assert.NotContains(t, asText(d["nova_recovery_root"]), "/opt/nova")
	vars := recoveryPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "{{ nova_recovery_root }}/openssh-{{ nova_openssh_version }}", vars["recovery_prefix"])
	for _, k := range []string{"recovery_sshd", "recovery_conf", "recovery_keys", "recovery_hostkey", "recovery_socket", "recovery_instance"} {
		v := asText(vars[k])
		assert.NotContains(t, v, "openssh_prefix", k)
		assert.NotContains(t, v, "/opt/nova", k)
	}
	for name, task := range recoveryTasks(t) {
		if strings.Contains(name, "build") || strings.Contains(name, "configure") || strings.Contains(name, "signature") || strings.Contains(name, "release tarball") {
			continue // openssh.yml's build block, on the build host's /var/tmp
		}
		for mod, raw := range task {
			args, ok := raw.(map[string]any)
			if !ok || !strings.HasPrefix(mod, "ansible.builtin.") {
				continue
			}
			for _, k := range []string{"dest", "path", "creates", "chdir"} {
				v := asText(args[k])
				assert.NotContains(t, v, "openssh_prefix", "%s: %s", name, k)
				assert.NotContains(t, v, "/opt/nova", "%s: %s", name, k)
			}
		}
		text := asText(task["ansible.builtin.shell"]) + listText(anyList(secondMap(task["ansible.builtin.command"])["argv"]))
		assert.NotContains(t, text, "/opt/nova", name)
		assert.NotContains(t, text, "{{ openssh_prefix", name)
	}
	for _, n := range []string{"its config, whole (no Include, so nothing of nova-sshd's or the distro's is read)", "its socket, the tailnet addresses only", "its per-connection unit"} {
		c := recoveryContent(t, n)
		assert.NotContains(t, c, "/opt/nova", n)
		assert.NotContains(t, c, "openssh_prefix", n)
	}
	// the unpack strips the tarball's prefix path and lands under the recovery prefix only
	unpack := asText(recoveryTask(t, "unpacked under {{ recovery_prefix }} (the tarball's {{ recovery_member }} stripped)")["ansible.builtin.shell"])
	assert.Contains(t, unpack, "--strip-components={{ recovery_strip }} {{ recovery_member | quote }}")
	assert.Contains(t, unpack, "mv -T -- \"$n\" {{ recovery_prefix | quote }}")
	that := listText(anyList(secondMap(recoveryTask(t, "the recovery keys, the port and the prefix are ones this play may use")["ansible.builtin.assert"])["that"]))
	assert.Contains(t, that, "not (recovery_prefix is match('^/opt/nova(/|$)'))")
}

// The config is whole: tailnet addresses, its own host key and keys file, root by the post-quantum key alone, no
// password, and the build's helpers named by path so its compiled-in prefix is never run.
func TestRecoverySSHDConfig(t *testing.T) {
	t.Parallel()
	c := secondMap(recoveryTask(t, "its config, whole (no Include, so nothing of nova-sshd's or the distro's is read)")["ansible.builtin.copy"])
	assert.Equal(t, "{{ recovery_conf }}", c["dest"])
	assert.Equal(t, "{{ recovery_sshd }} -t -f %s", c["validate"])
	conf := asText(c["content"])
	assert.NotContains(t, conf, "Include")
	assert.NotContains(t, conf, "Port ")
	for _, want := range []string{
		"ListenAddress {{ recovery_addr4 }}:{{ recovery_port }}\n",
		"ListenAddress [{{ recovery_addr6 }}]:{{ recovery_port }}\n",
		"HostKey {{ recovery_hostkey }}\n",
		"SshdSessionPath {{ recovery_prefix }}/libexec/sshd-session\n",
		"SshdAuthPath {{ recovery_prefix }}/libexec/sshd-auth\n",
		"PubkeyAcceptedAlgorithms {{ nova_sshd_pubkey_add | join(',') }}\n",
		"AuthenticationMethods publickey\n",
		"PasswordAuthentication no\n",
		"KbdInteractiveAuthentication no\n",
		"PermitRootLogin prohibit-password\n",
		"AllowUsers root\n",
		"AuthorizedKeysFile {{ recovery_keys }}\n",
		"UsePAM yes\n", // root's password field is '!' on most machines: without PAM sshd refuses a locked account
	} {
		assert.Contains(t, conf, want)
	}
	vars := recoveryPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "/etc/ssh/recovery_authorized_keys", vars["recovery_keys"])
	assert.Equal(t, "/etc/ssh/recovery_sshd_config", vars["recovery_conf"])
	assert.True(t, strings.HasPrefix(asText(vars["recovery_hostkey"]), "/etc/ssh/recovery/"))
	that := listText(anyList(secondMap(recoveryTask(t, "root only, by the post-quantum key in its own file, no password, tailnet only, nothing of /opt/nova")["ansible.builtin.assert"])["that"]))
	for _, want := range []string{"'passwordauthentication no'", "'kbdinteractiveauthentication no'", "'allowusers root'", "('authorizedkeysfile ' ~ recovery_keys)", "select('search', '/opt/nova')", "^listenaddress (100\\\\.[0-9.]+|\\\\[fd7a:115c:a1e0:"} {
		assert.Contains(t, that, want)
	}
}

// The port is the recovery's own, and the keys post-quantum only, checked before anything changes.
func TestRecoverySSHDPortAndKeys(t *testing.T) {
	t.Parallel()
	d := opensshDefaults(t)
	assert.Equal(t, 2022, d["nova_recovery_port"])
	assert.NotEqual(t, d["nova_openssh_probe_port"], d["nova_recovery_port"], "openssh.yml's probe, and Forgejo's port on the git hosts")
	assert.NotEqual(t, d["nova_openssh_second_port"], d["nova_recovery_port"])
	assert.Empty(t, d["nova_recovery_authorized_keys"], "the key lines come from -e @file, never this repository")
	that := listText(anyList(secondMap(recoveryTask(t, "the recovery keys, the port and the prefix are ones this play may use")["ansible.builtin.assert"])["that"]))
	assert.Contains(t, that, "nova_recovery_authorized_keys | length > 0")
	assert.Contains(t, that, "reject('in', nova_sshd_pubkey_add)")
	assert.Contains(t, that, "(recovery_port | int) not in [22, nova_openssh_probe_port | int, nova_openssh_second_port | int, ansible_port | default(22) | int]")
	assert.Equal(t, "{{ nova_recovery_ports[inventory_hostname] | default(nova_recovery_port) }}", recoveryPlay(t)["vars"].(map[string]any)["recovery_port"])
	assert.Empty(t, d["nova_recovery_ports"])
}

// WSL is left unless asked for (-e nova_recovery_wsl=true), as openssh.yml leaves it. The distros of one Windows share
// one port space (captain's sshd on 22, its guest's on 2022), so a WSL machine names its own port in
// nova_recovery_ports, never a guest's; and its tailnet addresses are Windows' tailscaled's, read from the interfaces
// when tailscale ip answers nothing inside the distro (mirrored networking), as openssh.yml reads them.
func TestRecoverySSHDOnWSLByOptIn(t *testing.T) {
	t.Parallel()
	left := asText(secondMap(recoveryTask(t, "why this machine is left")["ansible.builtin.set_fact"])["recovery_left"])
	assert.Contains(t, left, "('WSL: run with -e nova_recovery_wsl=true' if recovery_wsl | bool and not (nova_recovery_wsl | default(false) | bool) else")
	assert.Contains(t, asText(recoveryPlay(t)["vars"].(map[string]any)["recovery_wsl"]), "'microsoft' in (ansible_facts['kernel']")
	that := listText(anyList(secondMap(recoveryTask(t, "the recovery keys, the port and the prefix are ones this play may use")["ansible.builtin.assert"])["that"]))
	assert.Contains(t, that, "not (recovery_wsl | bool) or inventory_hostname in nova_recovery_ports")
	assert.Contains(t, that, "(recovery_port | int) not in (nova_wsl_guests | default([]) | map(attribute='port') | map('int') | list)")
	state := asText(recoveryTask(t, "the tailnet addresses, the port, and whether the build is unpacked")["ansible.builtin.shell"])
	_, byName, _ := opensshOrder(t)
	theirs := asText(byName["the tailnet address and the distro units' state, as they are"]["ansible.builtin.shell"])
	fallback4 := "[ -n \"$a\" ] || a=$(ip -4 -o addr show 2>/dev/null | awk '{ sub(/\\/.*/, \"\", $4); print $4 }' \\\n  | grep -E '^100\\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\\.' | head -1)\n"
	assert.Contains(t, theirs, fallback4, "openssh.yml's own fallback")
	assert.Contains(t, state, fallback4)
	assert.Contains(t, state, "a=$(tailscale ip -6 2>/dev/null | head -1)\n[ -n \"$a\" ] || a=$(ip -6 -o addr show scope global")
	assert.Contains(t, state, "grep -E '^fd7a:115c:a1e0:' | head -1)\necho \"addr6=$a\"\n")
}

// Socket activation, never a standing daemon: nova-sshd's stop removes /run/sshd (its RuntimeDirectory), and a
// standing sshd then resets every login (amd-3, 2026-12-17). Each connection makes it first; the socket binds the
// tailnet addresses with FreeBind, and the kernel's own list of what is bound is held to them.
func TestRecoverySSHDSocketPerConnection(t *testing.T) {
	t.Parallel()
	sock := recoveryContent(t, "its socket, the tailnet addresses only")
	for _, want := range []string{"ListenStream={{ recovery_addr4 }}:{{ recovery_port }}\n", "ListenStream=[{{ recovery_addr6 }}]:{{ recovery_port }}\n", "FreeBind=yes\n", "Accept=yes\n", "WantedBy=sockets.target\n"} {
		assert.Contains(t, sock, want)
	}
	assert.NotContains(t, sock, "ListenStream={{ recovery_port }}", "never every address")
	unit := recoveryContent(t, "its per-connection unit")
	assert.Contains(t, unit, "ExecStartPre=/bin/mkdir -p -m 0755 /run/sshd\n")
	assert.Contains(t, unit, "ExecStart=-{{ recovery_sshd }} -i -f {{ recovery_conf }}\n")
	assert.Contains(t, unit, "StandardInput=socket\n")
	assert.NotContains(t, unit, "RuntimeDirectory", "it would remove /run/sshd under nova-sshd")
	vars := recoveryPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "nova-recovery-sshd.socket", vars["recovery_socket_name"])
	assert.Equal(t, "/etc/systemd/system/nova-recovery-sshd@.service", vars["recovery_instance"])
	start := secondMap(recoveryTask(t, "it listens, enabled at boot")["ansible.builtin.systemd"])
	assert.Equal(t, "{{ recovery_socket_name }}", start["name"])
	assert.Equal(t, true, start["enabled"])
	bound := recoveryTask(t, "the port is bound on the tailnet addresses and nowhere else")
	assert.Contains(t, listText(anyList(secondMap(bound["ansible.builtin.assert"])["that"])), "recovery_bound | reject('in', recovery_tailnet)")
}

// Proven from the control node on new connections: the host key made here, root by the recovery key alone in a
// throwaway agent with the session the recovery build's sshd-session, a password offer refused with publickey alone
// offered back; and nova-sshd's files, sshd_config and root's own keys the same after as before.
func TestRecoverySSHDProofs(t *testing.T) {
	t.Parallel()
	proof := recoveryTask(t, "root logs in with the recovery key alone, and the session is the recovery build's")
	assert.Equal(t, "localhost", proof["delegate_to"])
	assert.Contains(t, asText(proof["failed_when"]), "'RECOVERY-LOGIN root session=' ~ recovery_prefix ~ '/libexec/sshd-session'")
	script := asText(recoveryPlay(t)["vars"].(map[string]any)["recovery_proof_script"])
	for _, want := range []string{"unset SSH_AUTH_SOCK SSH_AGENT_PID", "-o IdentitiesOnly=yes", "-o StrictHostKeyChecking=yes", "-l root"} {
		assert.Contains(t, script, want)
	}
	nopass := recoveryTask(t, "a password or keyboard-interactive offer is refused, publickey the only method offered back")
	argv := listText(anyList(secondMap(nopass["ansible.builtin.command"])["argv"]))
	assert.Contains(t, argv, "PubkeyAuthentication=no")
	assert.Contains(t, argv, "PreferredAuthentications=password,keyboard-interactive")
	assert.Contains(t, asText(nopass["failed_when"]), "'Permission denied (publickey).' not in recovery_nopass.stderr")
	untouched := asText(recoveryPlay(t)["vars"].(map[string]any)["recovery_untouched"])
	for _, want := range []string{"/etc/ssh/nova-sshd.conf", "/etc/systemd/system/nova-sshd.service", "/etc/ssh/sshd_config", "/root/.ssh/authorized_keys", "MainPID nova-sshd.service"} {
		assert.Contains(t, untouched, want)
	}
	eq := secondMap(recoveryTask(t, "nova-sshd, its files and root's own keys exactly as they were")["ansible.builtin.assert"])
	assert.Equal(t, "recovery_after.stdout == recovery_before.stdout", eq["that"])
}

// The health play says, as HEALTH FAIL, a nova-sshd whose binary is gone (the running daemon outlives it, every new
// login fails: space, 2026-12-15) and a recovery sshd that is not ready; the summary and the dash take both as fixed
// reasons.
func TestHealthSaysNovaSSHDBinaryMissingAndRecoveryNotReady(t *testing.T) {
	t.Parallel()
	m := fileText(t, "roles/health/tasks/main.yml")
	assert.Contains(t, m, `b=$(systemctl show -P ExecStart nova-sshd.service 2>/dev/null | sed -n 's/.*path=\([^ ;]*\).*/\1/p' | head -n 1)`)
	assert.Contains(t, m, `[ -n "$b" ] && [ -x "$b" ] || echo "nova-sshd's binary is missing"`)
	assert.Contains(t, m, `systemctl is-active -q nova-recovery-sshd.socket && [ -n "$r" ] && [ -x "$r" ]; } || echo "the recovery sshd is not ready"`)
	s := fileText(t, "roles/health/tasks/summary.yml")
	assert.Contains(t, s, `"nova-sshd's binary is missing", 'the recovery sshd is not ready']`)
}

// nova-disk-clean refuses /opt/nova, under it and above it, before anything else looks at a root.
func TestDiskCleanRefusesOptNova(t *testing.T) {
	t.Parallel()
	c := fileText(t, "roles/health/files/nova-disk-clean")
	assert.Contains(t, c, `case "$1/" in /opt/nova/*) return 0 ;; esac`)
	assert.Contains(t, c, `case /opt/nova/ in "$1"/*) [ "$1" != / ] && return 0 ;; esac`)
	for _, want := range []string{
		"  refused_opt_nova \"$d\" && continue\n  [ -d \"$d\" ] || continue",
		"  refused_opt_nova \"$c\" && continue",
		"  refused_opt_nova \"$r\" && continue",
		"    touches_opt_nova \"$cr\" && continue\n    [ -d \"$c\" ]",
		"refused_opt_nova \"$work_home\"; then work_home=; fi",
	} {
		assert.Contains(t, c, want)
	}
}
