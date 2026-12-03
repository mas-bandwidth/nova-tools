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
