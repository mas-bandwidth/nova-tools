package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openssh_second_listener_test.go: the second-listener mode runs the pinned build as a standing second sshd beside a
// running one. The failure these pin is a run that writes anything the running sshd reads (its config, unit, host key,
// revert, port 22), or that builds, starts or connects in check mode.

// opensshSecondBlock is the mode's block of tasks, in order.
func opensshSecondBlock(t *testing.T) []map[string]any {
	t.Helper()
	for _, raw := range opensshPlay(t)["tasks"].([]any) {
		task := raw.(map[string]any)
		if asText(task["name"]) == "second listener" {
			assert.Equal(t, "openssh_second | bool", task["when"])
			var out []map[string]any
			for _, b := range anyList(task["block"]) {
				out = append(out, b.(map[string]any))
			}
			return out
		}
	}
	t.Fatal("no second listener block")
	return nil
}

// The mode's own paths, distinct from every path nova-sshd reads; the defaults name a port other than 22 and the probe's.
func TestOpenSSHSecondListenerOwnPaths(t *testing.T) {
	t.Parallel()
	d := opensshDefaults(t)
	assert.Equal(t, 2206, d["nova_openssh_second_port"])
	assert.Equal(t, []any{"git"}, d["nova_openssh_second_users"])
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "{{ nova_openssh_second_listener | default(false) | bool }}", vars["openssh_second"], "off unless asked")
	own := []string{"openssh_second_conf", "openssh_second_unit", "openssh_second_hostkey"}
	for _, k := range own {
		v := asText(vars[k])
		assert.Contains(t, v, "{{ nova_openssh_second_port }}", k)
		for _, theirs := range []string{"openssh_conf", "openssh_unit", "openssh_hostkey", "openssh_revert"} {
			assert.NotEqual(t, asText(vars[theirs]), v, "%s is %s", k, theirs)
		}
	}
	untouched := asText(vars["openssh_second_untouched"])
	for _, want := range []string{"{{ openssh_conf }}", "{{ openssh_unit }}", "{{ openssh_hostkey }}", "{{ openssh_revert }}", "/etc/ssh/sshd_config", "authorized_keys", "MainPID nova-sshd.service", `readlink "/proc/$p/exe"`} {
		assert.Contains(t, untouched, want)
	}
}

// No task of the mode writes, moves or restarts what the running sshd reads: every dest, path, creates and unit
// name is the mode's own, and no shell or command names nova-sshd.service, the revert, or a move.
func TestOpenSSHSecondListenerTouchesOnlyItsOwn(t *testing.T) {
	t.Parallel()
	allowedDest := map[string]bool{
		"{{ openssh_second_conf }}":            true,
		"{{ openssh_second_unit }}":            true,
		"/var/tmp/{{ openssh_artifact_name }}": true,
		"/":                                    true, // the unarchive, with creates: the new build's sshd
		"{{ openssh_prefix }}":                 true,
		"{{ openssh_second_hostkey }}":         true,
		"{{ openssh_second_hostkey }}.pub":     true,
		"{{ openssh_sshd }}":                   true, // the unarchive's creates
		"{{ openssh_second_unit_name }}":       true,
	}
	for _, task := range opensshSecondBlock(t) {
		name := asText(task["name"])
		for mod, raw := range task {
			args, ok := raw.(map[string]any)
			if !ok || !strings.HasPrefix(mod, "ansible.builtin.") {
				continue
			}
			for _, k := range []string{"dest", "path", "src", "creates", "name"} {
				v, set := args[k]
				if !set || mod == "ansible.builtin.copy" && k == "src" || mod == "ansible.builtin.unarchive" && k == "src" || mod == "ansible.builtin.apt" {
					continue
				}
				assert.True(t, allowedDest[asText(v)], "%s: %s %s=%v", name, mod, k, v)
			}
			if mod == "ansible.builtin.systemd" {
				assert.Equal(t, "{{ openssh_second_unit_name }}", args["name"], name)
			}
		}
		text := asText(task["ansible.builtin.shell"]) + listText(anyList(secondMap(task["ansible.builtin.command"])["argv"]))
		for _, never := range []string{"nova-sshd.service", "openssh_revert", "mv ", "rm ", "systemctl stop", "systemctl restart", "ufw"} {
			assert.NotContains(t, text, never, name)
		}
	}
	unit := asText(secondMap(secondTask(t, "second listener, its unit")["ansible.builtin.copy"])["content"])
	assert.NotContains(t, unit, "RuntimeDirectory=", "a runtime directory is removed when its unit stops, under the running sshd")
	assert.Contains(t, unit, "ExecStartPre=/bin/mkdir -p -m 0755 /run/sshd")
	assert.Contains(t, unit, "ExecStart={{ openssh_sshd }} -D -f {{ openssh_second_conf }}")
	assert.Contains(t, unit, "KillMode=process")
}

// The config is whole (nothing of the running sshd's is read), on the tailnet addresses and the mode's port, for its
// logins, by the post-quantum user key type alone; sshd checks it before it is written and its answer is held to it.
func TestOpenSSHSecondListenerConfig(t *testing.T) {
	t.Parallel()
	c := secondMap(secondTask(t, "second listener, its config, whole (no Include, so nothing of the running sshd's is read)")["ansible.builtin.copy"])
	assert.Equal(t, "{{ openssh_second_conf }}", c["dest"])
	assert.Equal(t, "{{ openssh_sshd }} -t -f %s", c["validate"])
	conf := asText(c["content"])
	assert.NotContains(t, conf, "Include")
	assert.NotContains(t, conf, "Port ")
	for _, want := range []string{
		"ListenAddress {{ openssh_second_addr4 }}:{{ nova_openssh_second_port }}",
		"ListenAddress [{{ openssh_second_addr6 }}]:{{ nova_openssh_second_port }}",
		"HostKey {{ openssh_second_hostkey }}\n",
		"PubkeyAcceptedAlgorithms {{ nova_sshd_pubkey_add | join(',') }}\n", // exactly that list, no '+'
		"KexAlgorithms {{ nova_sshd_kex | join(',') }}\n",
		"AllowUsers {{ nova_openssh_second_users | join(' ') }}\n",
		"AuthenticationMethods publickey\n",
		"PasswordAuthentication no\n",
		"KbdInteractiveAuthentication no\n",
		"PermitRootLogin no\n",
		"AuthorizedKeysFile .ssh/authorized_keys .ssh/authorized_keys2\n",
		"AllowTcpForwarding no\n",
		"PermitTTY no\n",
	} {
		assert.Contains(t, conf, want)
	}
	that := listText(anyList(secondMap(secondTask(t, "second listener, only the post-quantum user key type and kex, only its logins, no password")["ansible.builtin.assert"])["that"]))
	for _, want := range []string{"pubkeyacceptedalgorithms ", "kexalgorithms ", "allowusers ", "openssh_second_listen | reject('match', '^listenaddress \\\\S+:' ~ nova_openssh_second_port ~ '$')", "passwordauthentication no"} {
		assert.Contains(t, that, want)
	}
	// sshd -T prints the default "port 22" even when every ListenAddress names its own port (git-robot, first run):
	// the check is on the addresses, never on a port line
	assert.NotContains(t, that, "'port ")
}

// Check mode is a preview: the build block, the unpack, the start and the scan from the control node do not run in it,
// and the preview of the build's packages runs only in it.
func TestOpenSSHSecondListenerCheckModeIsAPreview(t *testing.T) {
	t.Parallel()
	_, byName, _ := opensshOrder(t)
	assert.Contains(t, asText(byName["build from the verified release"]["when"]), "not (openssh_second | bool and ansible_check_mode)")
	assert.Contains(t, asText(byName["the control node holds a build"]["when"]), "not (openssh_second | bool and ansible_check_mode)")
	for _, n := range []string{
		"second listener, unpacked under {{ openssh_prefix }}",
		"second listener, it runs, enabled at boot",
		"second listener, it answers the control node with its post-quantum host key",
		"second listener, its public host key",
	} {
		assert.Contains(t, asText(secondTask(t, n)["when"]), "not ansible_check_mode", n)
	}
	pre := secondTask(t, "second listener, the packages the build would install (check mode)")
	assert.Equal(t, true, pre["check_mode"])
	assert.Contains(t, asText(pre["when"]), "ansible_check_mode and")
	// the proof identity is not needed by the mode, and the mode never reaches the switch
	assert.Equal(t, "not openssh_second | bool", byName["the proof identity loads on the control node as the post-quantum type"]["when"])
	assert.Equal(t, "not openssh_second | bool", byName["the proof identity is one the proofs can use"]["when"])
}

// The mode is opt-in per run and per machine (-l), ends before step 2, and compares what the running sshd reads
// before and after: first and last on the machine, with an assert that they are equal.
func TestOpenSSHSecondListenerOrderAndEnd(t *testing.T) {
	t.Parallel()
	names, byName, _ := opensshOrder(t)
	gate := byName["the second-listener mode runs only on machines named with -l, never with the witness"]
	require.NotNil(t, gate)
	assert.Contains(t, listText(anyList(secondMap(gate["ansible.builtin.assert"])["that"])), "ansible_limit")
	assert.Less(t, indexOf(t, names, "the second-listener mode runs only"), indexOf(t, names, "the build the control node holds"))
	assert.Less(t, indexOf(t, names, "the control node holds a build"), indexOf(t, names, "second listener"))
	end := indexOf(t, names, "the second-listener mode ends here")
	assert.Less(t, end, indexOf(t, names, "the tailnet address and the distro units' state, as they are"))
	assert.Less(t, end, indexOf(t, names, "the dead-man's switch ("))
	assert.Equal(t, "openssh_second | bool", byName["the second-listener mode ends here"]["when"])

	block := opensshSecondBlock(t)
	assert.Equal(t, "second listener, what the running sshd reads, before", asText(block[0]["name"]))
	var after, eq, start int
	for i, task := range block {
		switch asText(task["name"]) {
		case "second listener, what the running sshd reads, after":
			after = i
		case "second listener, the running sshd, its files and the logins' keys exactly as they were":
			eq = i
			assert.Equal(t, "openssh_second_after.stdout == openssh_second_before.stdout", secondMap(task["ansible.builtin.assert"])["that"])
		case "second listener, it runs, enabled at boot":
			start = i
		}
	}
	assert.True(t, start > 0 && start < after && after < eq, "before, start, after, equal")
	for _, n := range []string{"second listener, what the running sshd reads, before", "second listener, what the running sshd reads, after"} {
		assert.Equal(t, "{{ openssh_second_untouched }}", secondTask(t, n)["ansible.builtin.shell"])
		assert.Equal(t, false, secondTask(t, n)["check_mode"], "read in check mode too")
	}
}

func secondTask(t *testing.T, name string) map[string]any {
	t.Helper()
	_, byName, _ := opensshOrder(t)
	task, ok := byName[name]
	require.True(t, ok, "no task named %q", name)
	return task
}

func secondMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

// ssh-keyscan 10.6 (the control node's) prints the banner line on stdout, older ones on stderr: the banner check reads
// both (git-robot's first run stopped on a listener that answered right).
func TestOpenSSHSecondListenerBannerFromEitherStream(t *testing.T) {
	t.Parallel()
	that := listText(anyList(secondMap(secondTask(t, "second listener, the banner and host key it answered with")["ansible.builtin.assert"])["that"]))
	assert.Contains(t, that, "in (openssh_second_scan.stdout ~ '\\n' ~ openssh_second_scan.stderr)")
	assert.NotContains(t, that, "in openssh_second_scan.stderr")
}
