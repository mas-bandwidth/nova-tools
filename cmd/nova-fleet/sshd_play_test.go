package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// sshd_play_test.go is the structural half of the sshd play: a drop-in read before any other that names only
// post-quantum key exchange, written one machine at a time, kept only when a fresh connection from the control node
// gets in post-quantum and a classical-only one is refused, and put back as it was otherwise. A run that could lock the
// fleet out is the failure these pin.

func sshdPlay(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	require.Len(t, plays, 1)
	return plays[0]
}

// sshdTasks is the play's tasks with each block's tasks and rescue listed after it, by name.
func sshdTasks(t *testing.T) (main, block, rescue map[string]map[string]any) {
	t.Helper()
	main, block, rescue = map[string]map[string]any{}, map[string]map[string]any{}, map[string]map[string]any{}
	for _, raw := range sshdPlay(t)["tasks"].([]any) {
		task := raw.(map[string]any)
		main[asText(task["name"])] = task
		for _, b := range anyList(task["block"]) {
			block[asText(b.(map[string]any)["name"])] = b.(map[string]any)
		}
		for _, r := range anyList(task["rescue"]) {
			rescue[asText(r.(map[string]any)["name"])] = r.(map[string]any)
		}
	}
	return main, block, rescue
}

func anyList(v any) []any {
	l, _ := v.([]any)
	return l
}

// The default lists are post-quantum hybrids and 256-bit ciphers only: nothing classical, nothing 128-bit.
func TestSSHDDefaultsArePostQuantumOnly(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	kex := anyList(d["nova_sshd_kex"])
	require.NotEmpty(t, kex)
	assert.Equal(t, "mlkem768x25519-sha256", kex[0], "ML-KEM first")
	for _, k := range kex {
		s := k.(string)
		assert.True(t, strings.HasPrefix(s, "mlkem") || strings.HasPrefix(s, "sntrup"), "%s is not a post-quantum hybrid", s)
	}
	for _, c := range anyList(d["nova_sshd_ciphers"]) {
		assert.NotContains(t, c.(string), "128", "a 128-bit cipher")
	}
}

// One machine at a time, never root over the whole play, the drop-in first in sshd_config.d and checked by sshd itself.
func TestSSHDPlayWritesOneMachineAtATime(t *testing.T) {
	t.Parallel()
	p := sshdPlay(t)
	assert.Equal(t, 1, p["serial"], "a broken drop-in stops at the first machine")
	assert.Equal(t, false, p["become"])
	vars := p["vars"].(map[string]any)
	assert.Equal(t, "/etc/ssh/sshd_config.d/00-nova-crypto.conf", vars["sshd_dropin"])
	_, block, _ := sshdTasks(t)
	file := block["the drop-in (checked alone first)"]
	require.NotNil(t, file)
	copyArgs := file["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ sshd_bin }} -t -f %s", copyArgs["validate"])
	assert.Equal(t, "{{ sshd_crypto_content }}", copyArgs["content"])
	assert.Contains(t, asText(vars["sshd_crypto_content"]), "KexAlgorithms {{ sshd_kex | join(',') }}")
}

// Kept only when a NEW connection (ControlPath=none) gets in post-quantum and a classical-only one is refused; the
// checks run from the control node, and the rescue puts the old file back (or none) and reloads.
func TestSSHDPlayChecksAFreshConnectionAndRollsBack(t *testing.T) {
	t.Parallel()
	p := sshdPlay(t)
	check := strings.Join(func() []string {
		var s []string
		for _, a := range anyList(p["vars"].(map[string]any)["sshd_check"]) {
			s = append(s, a.(string))
		}
		return s
	}(), " ")
	assert.Contains(t, check, "ControlPath=none")
	assert.Contains(t, check, "BatchMode=yes")
	_, block, rescue := sshdTasks(t)
	for _, name := range []string{"a new connection from the control node logs in by key, post-quantum", "a new connection offering only classical key exchange"} {
		task := block[name]
		require.NotNil(t, task, name)
		assert.Equal(t, "localhost", task["delegate_to"], name)
	}
	classic := block["a new connection offering only classical key exchange"]["ansible.builtin.command"].(map[string]any)
	assert.Contains(t, asText(classic["argv"]), "KexAlgorithms=curve25519-sha256,ecdh-sha2-nistp256")
	verdict := block["the post-quantum login worked and the classical one was refused"]
	require.NotNil(t, verdict)
	that := anyList(verdict["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, that, "sshd_pq.rc == 0")
	assert.Contains(t, that, "(sshd_classic.rc == 0) if sshd_pubkey_only | bool else (sshd_classic.rc != 0)",
		"refused, or under nova_sshd_pubkey_only still let in")
	assert.Contains(t, that, "sshd_pubkey_only | bool or 'no matching key exchange method' in sshd_classic.stderr")
	for _, name := range []string{"the files that were there before, back (the switch disarmed first)", "rolled back"} {
		assert.NotNil(t, rescue[name], name)
	}
	back := asText(rescue["the files that were there before, back (the switch disarmed first)"]["ansible.builtin.shell"])
	assert.Contains(t, back, "(set -C; : > {{ sshd_keep | quote }})", "the switch is disarmed before the play puts the files back")
	assert.Contains(t, back, "sh {{ sshd_revert | quote }}")
}

// The control node is left unless named: a person's own devices reach it, and their ssh client may lack PQ kex.
func TestSSHDPlayLeavesTheControlNodeUnlessNamed(t *testing.T) {
	t.Parallel()
	main, _, _ := sshdTasks(t)
	end := main["the control node ends here"]
	require.NotNil(t, end)
	assert.Equal(t, "end_host", end["ansible.builtin.meta"])
	assert.Contains(t, asText(end["when"]), "nova_sshd_control")
	assert.Contains(t, asText(end["when"]), "sshd_is_control")
}

// sshdAllTasks is every task of the play by name, blocks and rescues flattened at any depth.
func sshdAllTasks(t *testing.T) map[string]map[string]any {
	t.Helper()
	all := map[string]map[string]any{}
	var walk func([]any)
	walk = func(l []any) {
		for _, raw := range l {
			task := raw.(map[string]any)
			all[asText(task["name"])] = task
			walk(anyList(task["block"]))
			walk(anyList(task["rescue"]))
		}
	}
	walk(anyList(sshdPlay(t)["tasks"]))
	return all
}

// A post-quantum user key type is accepted only where this OpenSSH knows it (an unknown type in sshd_config stops sshd
// from starting), it is in the drop-in sshd -t and the fresh connection check guard, and sshd -T must list it.
func TestSSHDAcceptsPostQuantumUserKeysWhereKnown(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, []any{"ssh-mldsa44-ed25519"}, d["nova_sshd_pubkey_add"], "the standard name OpenSSH 10.6 released, not 10.5's experimental @openssh.com")
	all := sshdAllTasks(t)
	facts := all["the key exchanges and ciphers wanted, and the post-quantum user key types this OpenSSH knows"]
	require.NotNil(t, facts)
	assert.Equal(t, "{{ nova_sshd_pubkey_spellings | select('in', sshd_q_key.stdout_lines) | list }}",
		facts["ansible.builtin.set_fact"].(map[string]any)["sshd_pubkey_add"])
	assert.Equal(t, "{{ '/usr/bin/ssh' if ansible_facts['system'] == 'Linux' else 'ssh' }} -Q key", all["the key types this OpenSSH knows"]["ansible.builtin.command"])
	vars := sshdPlay(t)["vars"].(map[string]any)
	assert.Contains(t, asText(vars["sshd_crypto_content"]), "'PubkeyAcceptedAlgorithms +' ~ (sshd_pubkey_add | join(','))")
	wrong := asText(vars["sshd_wrong"])
	assert.Contains(t, wrong, "sshd_pubkey_add | difference((r.pubkeyacceptedalgorithms | default('')).split(','))")
	assert.Equal(t, "sshd_wrong | length == 0", all["sshd takes exactly the post-quantum list"]["ansible.builtin.assert"].(map[string]any)["that"])
}

// Identities: root takes the named keys on Linux, the login on a Mac (root does not log in there); every key is checked
// before anything is written; an AI's own login is ai-logins.yml's (ai_logins_play_test.go). accepts= is read from the
// sshd that is running (nova-sshd where openssh.yml switched the machine), never from the distro's binary alone.
func TestSSHDIdentitiesAreRootKeysOnly(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, "", d["nova_ssh_identity_dir"], "nothing placed unless named")
	assert.Nil(t, d["nova_ssh_user_identities"], "logins are ai-logins.yml's")
	all := sshdAllTasks(t)
	ids := all["identities"]
	require.NotNil(t, ids)
	assert.Equal(t, "nova_ssh_identity_dir | length > 0", ids["when"])
	order := []string{}
	for _, raw := range anyList(ids["block"]) {
		order = append(order, asText(raw.(map[string]any)["name"]))
	}
	require.GreaterOrEqual(t, len(order), 3)
	assert.Equal(t, "every identity is one public key line", order[1], "checked before any write")

	root := all["root's keys (Linux)"]
	assert.Equal(t, "ansible_facts['system'] == 'Linux'", root["when"])
	assert.Equal(t, "/root/.ssh/authorized_keys", root["ansible.builtin.lineinfile"].(map[string]any)["path"])
	assert.Equal(t, "0600", root["ansible.builtin.lineinfile"].(map[string]any)["mode"])
	mac := all["the login's keys (macOS, where root does not log in)"]
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", mac["when"])
	assert.Nil(t, mac["become"], "the login's own file, written as the login")
	for _, n := range order {
		assert.NotContains(t, n, "one login per identity")
	}

	running := asText(all["the user key types the running sshd takes (Linux)"]["ansible.builtin.shell"])
	assert.Contains(t, running, "systemctl show -P MainPID nova-sshd.service")
	assert.Contains(t, running, `-T -f /etc/ssh/nova-sshd.conf`)
	vars := all["the identities' receipt"]["vars"].(map[string]any)
	assert.Contains(t, asText(vars["ssh_ids_accepts"]), "ssh_ids_running.stdout")
}

func listText(v any) string {
	var s []string
	for _, x := range anyList(v) {
		s = append(s, asText(x))
	}
	return strings.Join(s, "\n")
}

// sshdOrder is the play's top-level task names in order.
func sshdOrder(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, raw := range anyList(sshdPlay(t)["tasks"]) {
		names = append(names, asText(raw.(map[string]any)["name"]))
	}
	return names
}

func sshdIndex(t *testing.T, names []string, name string) int {
	t.Helper()
	for i, n := range names {
		if n == name {
			return i
		}
	}
	t.Fatalf("no task %q", name)
	return -1
}

// The post-quantum types are looked for in both spellings OpenSSH has used (10.5's ...@openssh.com, 10.6's bare
// name) and written in the one the machine's own ssh -Q lists, never a name it does not know: an sshd reading an
// unknown name refuses every connection (the MacBook, 2026-12-04). openssh.yml's pinned 10.5 build keeps the old list.
func TestSSHDNamesOnlyTypesTheMachineKnowsInEitherSpelling(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	for _, v := range []string{"pubkey", "hostkey"} {
		assert.Equal(t, "{{ nova_sshd_"+v+"_add | map('replace', '@openssh.com', '') | product(['@openssh.com', '']) | map('join') | list }}",
			d["nova_sshd_"+v+"_spellings"], v)
	}
	s, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	n, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	for f, text := range map[string]string{"sshd.yml": string(s), "ssh-names.yml": string(n)} {
		assert.NotContains(t, text, "nova_sshd_pubkey_add | select(", f)
		assert.NotContains(t, text, "nova_sshd_hostkey_add | select(", f)
	}
	assert.Contains(t, string(n), `ssh_names_pubkey_add: "{{ nova_sshd_pubkey_spellings | select('in', ssh_names_q.key) | list }}"`)
	assert.Contains(t, string(n), `ssh_names_hostkey_add: "{{ nova_sshd_hostkey_spellings | select('in', ssh_names_q.hostkey) | list }}"`)
}

// Nothing is installed before the whole candidate config is read by the machine's own sshd (sshd -t -f and -T -f
// over a copy with the drop-ins in place), and that check runs under --check too; a candidate it refuses or reads
// otherwise stops the machine outside the block, so no rescue runs and the live config is untouched.
func TestSSHDCandidateIsCheckedWholeBeforeAnythingIsInstalled(t *testing.T) {
	t.Parallel()
	names := sshdOrder(t)
	all := sshdAllTasks(t)
	cand := all["the candidate config, checked whole by sshd before anything is installed"]
	require.NotNil(t, cand)
	script := cand["ansible.builtin.script"].(map[string]any)
	assert.Contains(t, asText(script["cmd"]), "nova-sshd-candidate {{ sshd_bin }} {{ sshd_config }} {{ sshd_dropin_dir }}")
	assert.Equal(t, false, cand["check_mode"], "read under --check too")
	env := cand["environment"].(map[string]any)
	assert.Equal(t, "{{ sshd_crypto_content }}", env["NOVA_SSHD_1"])
	assert.Equal(t, "{{ sshd_keys_content }}", env["NOVA_SSHD_2"])
	verdict := all["the candidate is valid and sshd would read exactly its lists (nothing is installed otherwise)"]
	require.NotNil(t, verdict)
	assert.Equal(t, []any{"sshd_candidate.rc == 0", "sshd_wrong | length == 0"}, verdict["ansible.builtin.assert"].(map[string]any)["that"])
	block := sshdIndex(t, names, "set, checked, and kept only if a fresh connection gets in post-quantum by key")
	assert.Less(t, sshdIndex(t, names, "the candidate config, checked whole by sshd before anything is installed"), block)
	assert.Less(t, sshdIndex(t, names, "the candidate is valid and sshd would read exactly its lists (nothing is installed otherwise)"), block)
	assert.Less(t, sshdIndex(t, names, "the live config, as this machine's sshd reads it now"), block)
	c, err := os.ReadFile("files/nova-sshd-candidate")
	require.NoError(t, err)
	assert.Contains(t, string(c), `"$sshd" -t -f "$t/sshd_config"`)
	assert.Contains(t, string(c), `"$sshd" -T -f "$t/sshd_config"`)
}

// Keys only is a managed drop-in written beside the crypto one, in the same candidate and the same revert, read
// back by sshd -T, and proven by a fresh connection that may not use a key being told publickey is all that is left.
func TestSSHDKeepsKeysOnly(t *testing.T) {
	t.Parallel()
	vars := sshdPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "/etc/ssh/sshd_config.d/00-nova-keys-only.conf", vars["sshd_keys_dropin"])
	keys := asText(vars["sshd_keys_content"])
	for _, want := range []string{"PasswordAuthentication no\n", "KbdInteractiveAuthentication no\n", "PermitRootLogin prohibit-password\n"} {
		assert.Contains(t, keys, want)
	}
	wrong := asText(vars["sshd_wrong"])
	assert.Contains(t, wrong, "r.passwordauthentication | default('') != 'no'")
	assert.Contains(t, wrong, "r.kbdinteractiveauthentication | default('') != 'no'")
	all := sshdAllTasks(t)
	file := all["the keys-only drop-in (checked alone first)"]["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ sshd_keys_content }}", file["content"])
	assert.Equal(t, "{{ sshd_bin }} -t -f %s", file["validate"])
	nokey := all["a new connection that may not use a key"]
	assert.Equal(t, "localhost", nokey["delegate_to"])
	assert.Contains(t, asText(nokey["ansible.builtin.command"].(map[string]any)["argv"]), "'PubkeyAuthentication=no'")
	that := anyList(all["the post-quantum login worked and the classical one was refused"]["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, that, "'Permission denied (publickey)' in sshd_nokey.stderr")
	backup := asText(all["the files as they are, kept for the revert, and the revert itself"]["ansible.builtin.shell"])
	assert.Contains(t, backup, "for f in {{ sshd_dropin | quote }} {{ sshd_keys_dropin | quote }}; do")
}

// The fleet's hardening baseline lives in the keys-only drop-in, so a machine the play reaches gets it whatever the
// machine's other drop-ins say, and sshd -T must read every line of it back (a later file cannot win: sshd takes the
// first value it reads, and 00- sorts first).
func TestSSHDHardeningBaselineIsWrittenAndReadBack(t *testing.T) {
	t.Parallel()
	vars := sshdPlay(t)["vars"].(map[string]any)
	keys := asText(vars["sshd_keys_content"])
	wrong := asText(vars["sshd_wrong"])
	for line, check := range map[string]string{
		"MaxAuthTries {{ sshd_max_auth_tries }}\n": "r.maxauthtries | default('') != sshd_max_auth_tries | string",
		"X11Forwarding no\n":                       "r.x11forwarding | default('') != 'no'",
		"PermitEmptyPasswords no\n":                "r.permitemptypasswords | default('') != 'no'",
	} {
		assert.Contains(t, keys, line)
		assert.Contains(t, wrong, check)
	}
	linuxOnly := strings.Index(keys, "{% if ansible_facts['system'] == 'Linux' %}")
	require.Positive(t, linuxOnly)
	assert.Less(t, strings.Index(keys, "MaxAuthTries"), linuxOnly, "on every machine, not Linux only")
	assert.Equal(t, "{{ 6 if ansible_facts['system'] == 'Darwin' else 3 }}", vars["sshd_max_auth_tries"], "a Mac's person logs in through an agent with several keys")
}

// The install runs under a dead-man's switch on the machine: armed (detached, outliving the connection) before the
// first file is written, it puts the files back at the deadline unless the play's exclusive decision file comes
// first, which the play creates only after every check passed (the tailscale role's switch, tla/SSHOff.tla).
func TestSSHDInstallRunsUnderADeadMansSwitch(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, 180, d["nova_sshd_deadman"])
	_, block, _ := sshdTasks(t)
	var order []string
	for _, raw := range anyList(sshdAllTasks(t)["set, checked, and kept only if a fresh connection gets in post-quantum by key"]["block"]) {
		order = append(order, asText(raw.(map[string]any)["name"]))
	}
	at := func(n string) int { return sshdIndex(t, order, n) }
	sw := block["the dead-man's switch (the files put back in nova_sshd_deadman s unless the play decides first)"]
	require.NotNil(t, sw)
	assert.Equal(t, 0, sw["poll"], "detached")
	argv := listText(sw["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, argv, `sleep "$1"; if (set -C; : > "$2") 2>/dev/null; then sh "$3"; fi`)
	assert.Less(t, at("the files as they are, kept for the revert, and the revert itself"), at("the dead-man's switch (the files put back in nova_sshd_deadman s unless the play decides first)"))
	assert.Less(t, at("the dead-man's switch (the files put back in nova_sshd_deadman s unless the play decides first)"), at("the drop-in (checked alone first)"))
	kept := block["kept (the decision file, created only if the switch has not created it first)"]
	assert.Contains(t, listText(kept["ansible.builtin.command"].(map[string]any)["argv"]), `set -C; : > "$1"`)
	for _, check := range []string{"the post-quantum login worked and the classical one was refused", "sshd takes exactly the post-quantum list", "the whole config is valid"} {
		assert.Less(t, at(check), at("kept (the decision file, created only if the switch has not created it first)"), check)
	}
	assert.Equal(t, "sshd_kept.rc == 0", block["the play decided before the switch"]["ansible.builtin.assert"].(map[string]any)["that"])
}

// Once a config is proven, the copies of the crypto drop-in set aside (by hand after the lockout, or by the guard) are
// removed; on a Mac the guard runs sshd -t at boot and every minute and moves only the crypto drop-in aside.
func TestSSHDGuardAndSetAsideCopies(t *testing.T) {
	t.Parallel()
	vars := sshdPlay(t)["vars"].(map[string]any)
	assert.Equal(t, []any{"/etc/ssh/00-nova-crypto.conf.disabled", "/etc/ssh/00-nova-crypto.conf.invalid"}, vars["sshd_aside"])
	names := sshdOrder(t)
	assert.Less(t, sshdIndex(t, names, "set, checked, and kept only if a fresh connection gets in post-quantum by key"),
		sshdIndex(t, names, "the copies of the crypto drop-in set aside (by hand, or by the guard), gone now a config is proven"))
	all := sshdAllTasks(t)
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", all["the guard (macOS)"]["when"])
	plist := asText(all["the guard's LaunchDaemon (at boot and every nova_sshd_guard_interval s)"]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, plist, "<key>RunAtLoad</key><true/>")
	assert.Contains(t, plist, "<key>StartInterval</key><integer>{{ nova_sshd_guard_interval }}</integer>")
	g, err := os.ReadFile("files/nova-sshd-guard")
	require.NoError(t, err)
	assert.Contains(t, string(g), "dropin=${NOVA_SSHD_DROPIN:-/etc/ssh/sshd_config.d/00-nova-crypto.conf}")
	assert.Contains(t, string(g), "aside=${NOVA_SSHD_ASIDE:-/etc/ssh/00-nova-crypto.conf.invalid}")
	assert.NotContains(t, string(g), "keys-only.conf\"", "the keys-only drop-in is never moved")
}

// A live config the machine's sshd refuses is read first and fails a --check run; health fails on it too (Linux and
// macOS), and on a crypto drop-in set aside.
func TestSSHDLiveConfigIsCheckedByHealthAndCheck(t *testing.T) {
	t.Parallel()
	all := sshdAllTasks(t)
	live := all["the live config, as this machine's sshd reads it now"]
	assert.Equal(t, false, live["check_mode"])
	fail := all["a live config sshd refused, under --check"]
	assert.Equal(t, "ansible_check_mode and sshd_live.rc != 0", fail["when"])
	h, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	m := string(h)
	assert.Contains(t, m, `out=$(/usr/sbin/sshd -t 2>&1) || echo "sshd -t refuses the live config`)
	assert.Contains(t, m, "for f in /etc/ssh/00-nova-crypto.conf.disabled /etc/ssh/00-nova-crypto.conf.invalid; do")
	assert.Contains(t, m, "+ (health_sshd.stdout_lines | default([])) }}", "Linux: in the receipt's list")
	assert.Less(t, strings.Index(m, "register: health_sshd"), strings.Index(m, "include_tasks: darwin.yml"), "read before the Mac's tasks")
	assert.Less(t, strings.Index(m, "- name: sshd takes its live config (a Mac"), strings.Index(m, "- name: Linux only from here"))
}

// ssh-names reads the login's HostKeyAlias blocks with ssh -G -F over a copy without its own Include line: a fleet
// file the machine's ssh refuses (OpenSSH 10.6 and the old post-quantum type name) never blocks its own rewrite.
func TestSSHNamesReadsAliasesWithoutItsOwnFile(t *testing.T) {
	t.Parallel()
	n, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	s := string(n)
	assert.Contains(t, s, `g=$(ssh -G -F "$c" "$h") || exit 1`)
	assert.Contains(t, s, `if (l != i) print`)
	assert.Contains(t, s, `argv: "{{ ['sh', '-c', ssh_names_alias_script, 'ssh-names-alias', nova_home ~ '/.ssh/config', ssh_names_include] + ssh_names_hosts }}"`)
	assert.NotContains(t, s, `g=$(ssh -G "$h")`)
}

// A revoked key leaves only the named machine's authorized_keys, and only after the control node proves a fresh login
// without it; the check mode removes nothing.
func TestSSHNamesRevokesKeysOnlyAfterTheControlNodeProvesItsWayIn(t *testing.T) {
	t.Parallel()
	n, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	s := string(n)
	proof := strings.Index(s, "- name: the control node still logs in without the revoked keys")
	keep := strings.Index(s, "- name: the control node keeps its way in")
	revoke := strings.Index(s, "- name: the revoked keys leave the login's authorized_keys (nova_ssh_revoked_keys)")
	require.True(t, proof > 0 && keep > proof && revoke > keep, "proof, then its assert, then the removal")
	assert.Contains(t, s, "-o IdentitiesOnly=yes -o IdentityAgent=none $ids")
	assert.Contains(t, s, `REVOKED: "{{ nova_ssh_revoked_keys[inventory_hostname] | default([]) | join(' ') }}"`)
	assert.Contains(t, s, `if [ -z "$out" ] || [ -n "$CHECK" ]; then rm -f "$t"`)
	assert.Contains(t, s, "SSH-NAMES REVOKE REFUSED")
}

// nova_sshd_pubkey_only (for the control node, whose person's devices may lack post-quantum kex) adds the
// post-quantum user key types and nothing else: no key exchange, cipher or host key line, no host key made, and the
// kex and cipher lists are not required of sshd's answer.
func TestSSHDPubkeyOnlyAddsOnlyTheUserKeyTypes(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, false, d["nova_sshd_pubkey_only"], "off unless asked for")
	vars := sshdPlay(t)["vars"].(map[string]any)
	content := asText(vars["sshd_crypto_content"])
	only, rest, found := strings.Cut(content, "{% else %}")
	require.True(t, found)
	assert.Contains(t, only, "{% if sshd_pubkey_only | bool %}")
	assert.NotContains(t, only, "KexAlgorithms")
	assert.NotContains(t, only, "Ciphers")
	assert.Contains(t, rest, "KexAlgorithms {{ sshd_kex | join(',') }}")
	wrong := asText(vars["sshd_wrong"])
	assert.Contains(t, wrong, "not sshd_pubkey_only | bool and r.kexalgorithms")
	assert.Contains(t, wrong, "not sshd_pubkey_only | bool and r.ciphers")
	s, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	assert.Contains(t, string(s), `sshd_hostkey_add: "{{ [] if sshd_pubkey_only | bool else`, "no host key type offered or made")
}

// Under a umask of 077 ssh-keygen writes the post-quantum host key's public half 0600 root: it is made 0644, as root,
// before the login reads it (the Studio, 2026-12-11: Permission denied on the slurp).
func TestSSHDPublicHostKeyIsReadableBeforeItIsRead(t *testing.T) {
	t.Parallel()
	all := sshdAllTasks(t)
	mode := all["its public half readable, as sshd's own are (0644)"]
	require.NotNil(t, mode)
	assert.Equal(t, "0644", mode["ansible.builtin.file"].(map[string]any)["mode"])
	assert.Equal(t, true, mode["become"])
	b, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	assert.Less(t, strings.Index(string(b), "- name: its public half readable"), strings.Index(string(b), "- name: its public half\n"))
}

// Macs keep Apple's own sshd: openssh.yml leaves Darwin untouched, and sshd.yml checks before touching any config that
// /System/Library/LaunchDaemons/ssh.plist runs Apple's /usr/sbin/sshd through /usr/libexec/sshd-keygen-wrapper,
// /usr/sbin/sshd is a regular executable file (never a symlink), and no custom sshd LaunchDaemon or /opt/nova/openssh*
// install exists on macOS.
func TestSSHDMacKeepsApplesOwnSSHD(t *testing.T) {
	t.Parallel()
	ob, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	var oPlays []map[string]any
	require.NoError(t, yaml.Unmarshal(ob, &oPlays))
	require.Len(t, oPlays, 1)
	var leftFact, leftEnd map[string]any
	for _, raw := range anyList(oPlays[0]["tasks"]) {
		task := raw.(map[string]any)
		switch asText(task["name"]) {
		case "why this machine is left":
			leftFact = task
		case "left machines end here":
			leftEnd = task
		}
	}
	require.NotNil(t, leftFact)
	require.NotNil(t, leftEnd)
	assert.Contains(t, asText(leftFact["ansible.builtin.set_fact"].(map[string]any)["openssh_left"]), "ansible_facts['system'] == 'Darwin'")
	assert.Equal(t, "end_host", leftEnd["ansible.builtin.meta"])

	vars := sshdPlay(t)["vars"].(map[string]any)
	script := asText(vars["sshd_macos_apple_script"])
	require.NotEmpty(t, script, "sshd.yml lacks sshd_macos_apple_script")
	for _, want := range []string{
		"/System/Library/LaunchDaemons/ssh.plist",
		"/usr/libexec/sshd-keygen-wrapper",
		"/usr/sbin/sshd",
		"/Library/LaunchDaemons",
		"com.nova.sshd-guard.plist",
		"/opt/nova",
	} {
		assert.Contains(t, script, want)
	}

	names := sshdOrder(t)
	all := sshdAllTasks(t)
	check := all["a Mac runs Apple's own sshd, never a custom build"]
	require.NotNil(t, check)
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", check["when"])
	assert.Equal(t, false, check["check_mode"], "checked under --check too")
	cmd := check["ansible.builtin.command"].(map[string]any)
	assert.Equal(t, false, cmd["expand_argument_vars"])

	must := all["this Mac keeps Apple's sshd (no custom sshd on macOS)"]
	require.NotNil(t, must)
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", must["when"])
	assert.Equal(t, "sshd_macos_apple.rc == 0", must["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, asText(must["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "SSHD CUSTOM-MACOS")

	candIdx := sshdIndex(t, names, "the candidate config, checked whole by sshd before anything is installed")
	installIdx := sshdIndex(t, names, "set, checked, and kept only if a fresh connection gets in post-quantum by key")
	assert.Less(t, sshdIndex(t, names, "a Mac runs Apple's own sshd, never a custom build"), candIdx)
	assert.Less(t, sshdIndex(t, names, "this Mac keeps Apple's sshd (no custom sshd on macOS)"), candIdx)
	assert.Less(t, sshdIndex(t, names, "this Mac keeps Apple's sshd (no custom sshd on macOS)"), installIdx)
}
