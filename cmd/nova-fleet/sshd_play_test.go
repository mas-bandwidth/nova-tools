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
	assert.Contains(t, asText(copyArgs["content"]), "KexAlgorithms {{ sshd_kex | join(',') }}")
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
	assert.Contains(t, that, "sshd_classic.rc != 0")
	assert.Contains(t, that, "'no matching key exchange method' in sshd_classic.stderr")
	for _, name := range []string{"the drop-in that was there before, back", "no drop-in, as before", "sshd reads the old config (Linux)", "rolled back"} {
		assert.NotNil(t, rescue[name], name)
	}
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
	assert.Equal(t, []any{"ssh-mldsa44-ed25519@openssh.com"}, d["nova_sshd_pubkey_add"])
	all := sshdAllTasks(t)
	facts := all["the key exchanges and ciphers wanted, and the post-quantum user key types this OpenSSH knows"]
	require.NotNil(t, facts)
	assert.Equal(t, "{{ nova_sshd_pubkey_add | select('in', sshd_q_key.stdout_lines) | list }}",
		facts["ansible.builtin.set_fact"].(map[string]any)["sshd_pubkey_add"])
	assert.Equal(t, "{{ '/usr/bin/ssh' if ansible_facts['system'] == 'Linux' else 'ssh' }} -Q key", all["the key types this OpenSSH knows"]["ansible.builtin.command"])
	content := asText(all["the drop-in (checked alone first)"]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, content, "'PubkeyAcceptedAlgorithms +' ~ (sshd_pubkey_add | join(','))")
	that := listText(all["sshd takes exactly the post-quantum list"]["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, that, "sshd_pubkey_add | difference(sshd_t.stdout_lines | select('match', '(?i)^pubkeyacceptedalgorithms ')")
}

// Identities: root takes the named keys on Linux, the login on a Mac (root does not log in there); each user identity
// gets a login with its own group only, a locked password, a 0700 home and ~/.ssh and its own key alone, none on WSL
// (interop is root); the run stops if any is in a privileged group or sudo lets it run anything. Everything is checked
// before anything is written.
func TestSSHDIdentitiesAreNeverPrivileged(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	for _, g := range []string{"sudo", "wheel", "adm", "docker", "root"} {
		assert.Contains(t, anyList(d["nova_ssh_privileged_groups"]), g)
	}
	assert.Equal(t, "", d["nova_ssh_identity_dir"], "nothing placed unless named")
	all := sshdAllTasks(t)
	ids := all["identities"]
	require.NotNil(t, ids)
	assert.Equal(t, "nova_ssh_identity_dir | length > 0", ids["when"])
	order := []string{}
	for _, raw := range anyList(ids["block"]) {
		order = append(order, asText(raw.(map[string]any)["name"]))
	}
	require.GreaterOrEqual(t, len(order), 3)
	assert.Equal(t, "every identity is one public key line, and every login a name of its own", order[1], "checked before any write")
	refused := asText(all[order[1]]["vars"].(map[string]any)["ssh_ids_refused"])
	assert.Contains(t, refused, "no enabled friend row")
	assert.Contains(t, refused, "['root', sshd_login, github_runner_user]")

	root := all["root's keys (Linux)"]
	assert.Equal(t, "ansible_facts['system'] == 'Linux'", root["when"])
	assert.Equal(t, "/root/.ssh/authorized_keys", root["ansible.builtin.lineinfile"].(map[string]any)["path"])
	assert.Equal(t, "0600", root["ansible.builtin.lineinfile"].(map[string]any)["mode"])
	mac := all["the login's keys (macOS, where root does not log in)"]
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", mac["when"])
	assert.Nil(t, mac["become"], "the login's own file, written as the login")

	users := all["one login per identity (Linux, not WSL)"]
	assert.Contains(t, asText(users["when"]), "'microsoft' not in (ansible_facts['kernel'] | lower)")
	user := all["the login (own group only, password locked)"]["ansible.builtin.user"].(map[string]any)
	assert.Equal(t, "", user["groups"])
	assert.Equal(t, false, user["append"])
	assert.Equal(t, true, user["password_lock"])
	assert.Equal(t, "0700", all["its home (0700) and ~/.ssh (0700)"]["ansible.builtin.file"].(map[string]any)["mode"])
	key := all["its own key, and no other"]["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ ssh_ids[item] }}\n", key["content"], "the whole file: its own key alone")
	assert.Equal(t, "0600", key["mode"])
	priv := asText(all["its groups and what sudo lets it do"]["ansible.builtin.shell"])
	assert.Contains(t, priv, "sudo -n -l -U \"$u\" 2>&1 | grep -q 'is not allowed to run sudo' && echo none || echo ALLOWED")
	that := listText(all["no identity's login is privileged"]["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, that, "sudo=ALLOWED")
	assert.Contains(t, that, "ssh_ids_bad_groups | length == 0")
}

func listText(v any) string {
	var s []string
	for _, x := range anyList(v) {
		s = append(s, asText(x))
	}
	return strings.Join(s, "\n")
}
