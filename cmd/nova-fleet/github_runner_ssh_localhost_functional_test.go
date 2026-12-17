//go:build functional

package main

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Running ssh-localhost.yml through ansible-playbook upgrades an existing classical ed25519 nova-localhost key to
// OpenSSH 10.6's post-quantum mldsa44-ed25519, purges every old classical nova-localhost@ line from authorized_keys
// while preserving other keys, and changes nothing on a second run.
func TestFunctionalSSHLocalhostUpgradesEd25519ToMLDSA44(t *testing.T) {
	t.Parallel()
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("ssh is not installed")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	q, err := exec.Command(realSSH, "-Q", "key").Output()
	if err != nil || !strings.Contains(string(q), "ssh-mldsa44-ed25519\n") {
		t.Skip("this machine's OpenSSH does not know ssh-mldsa44-ed25519 (10.6 or later does)")
	}

	r := newPlayRun(t)
	me, err := user.Current()
	require.NoError(t, err)

	// Hermetic ssh wrapper: answers -Q from real OpenSSH, and simulates the final `ssh -o ConnectTimeout=10 localhost true`
	// proof by verifying the generated IdentityFile is ssh-mldsa44-ed25519 and is authorized for loopback in authorized_keys.
	sshShim := filepath.Join(r.bin, "ssh")
	require.NoError(t, os.WriteFile(sshShim, []byte("#!/bin/sh\n"+
		"if [ \"${1:-}\" = \"-Q\" ]; then exec '"+realSSH+"' \"$@\"; fi\n"+
		"grep -q '^from=\"127\\.0\\.0\\.1,::1\" ssh-mldsa44-ed25519 AAAA' \""+r.dir+"/.ssh/authorized_keys\" || { echo 'missing PQ loopback authorized_keys line' >&2; exit 255; }\n"+
		"head -c 20 \""+r.dir+"/.ssh/nova-localhost.pub\" | grep -q '^ssh-mldsa44-ed25519 ' || { echo 'loopback key is not ssh-mldsa44-ed25519' >&2; exit 255; }\n"+
		"exit 0\n"), 0o755))

	hostKey := filepath.Join(r.dir, "ssh_host_ed25519_key")
	require.NoError(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", hostKey).Run())

	// Seed an older classical ed25519 nova-localhost key pair and two classical nova-localhost@ lines in authorized_keys.
	loopKey := filepath.Join(r.dir, ".ssh", "nova-localhost")
	require.NoError(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "nova-localhost@localhost", "-f", loopKey).Run())
	oldPubBytes, err := os.ReadFile(loopKey + ".pub")
	require.NoError(t, err)
	oldPub := strings.TrimSpace(string(oldPubBytes))
	require.True(t, strings.HasPrefix(oldPub, "ssh-ed25519 "))

	akPath := filepath.Join(r.dir, ".ssh", "authorized_keys")
	seededAK := testControlKey + "\n" +
		`from="127.0.0.1,::1" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOldHostKey nova-localhost@old-name` + "\n" +
		`from="127.0.0.1,::1" ` + oldPub + "\n"
	require.NoError(t, os.WriteFile(akPath, []byte(seededAK), 0o600))

	tasks := []map[string]any{
		{"ansible.builtin.include_role": map[string]any{"name": "github-runner", "tasks_from": "ssh-localhost.yml"}},
	}
	vars := map[string]any{
		"github_runner_user":                   me.Username,
		"github_runner_home":                   r.dir,
		"github_runner_ssh_localhost_key":      loopKey,
		"github_runner_ssh_localhost_host_pub": hostKey + ".pub",
	}

	// Run 1: upgrades ed25519 key to mldsa44-ed25519 and purges both classical nova-localhost@ lines.
	out, err := r.play(t, vars, true, tasks)
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-LOCALHOST localhost "+me.Username+" ok")

	newPubBytes, err := os.ReadFile(loopKey + ".pub")
	require.NoError(t, err)
	newPub := strings.TrimSpace(string(newPubBytes))
	assert.True(t, strings.HasPrefix(newPub, "ssh-mldsa44-ed25519 AAAA"), newPub)

	gotAK := r.read(t, ".ssh/authorized_keys")
	assert.Contains(t, gotAK, testControlKey, "control node key preserved")
	assert.NotContains(t, gotAK, "nova-localhost@old-name", "stale nova-localhost@ line purged")
	assert.NotContains(t, gotAK, oldPub, "classical ed25519 nova-localhost key purged")
	assert.Equal(t, 1, strings.Count(gotAK, "nova-localhost@"), gotAK)
	assert.Contains(t, gotAK, `from="127.0.0.1,::1" `+strings.Join(strings.Fields(newPub)[:2], " ")+" nova-localhost@localhost")

	// Run 2: idempotent (changed=0, same post-quantum key retained).
	out2, err := r.play(t, vars, true, tasks)
	require.NoError(t, err, out2)
	assert.Regexp(t, `localhost +: ok=\d+ +changed=0 `, out2)
	againPub, err := os.ReadFile(loopKey + ".pub")
	require.NoError(t, err)
	assert.Equal(t, newPub, strings.TrimSpace(string(againPub)))

	// Run 3: a machine whose OpenSSH lacks ssh-mldsa44-ed25519 fails loudly before touching the existing key.
	require.NoError(t, os.WriteFile(sshShim, []byte("#!/bin/sh\nif [ \"${1:-}\" = \"-Q\" ]; then printf 'ssh-ed25519\n'; exit 0; fi\nexit 255\n"), 0o755))
	out3, err := r.play(t, vars, true, tasks)
	require.Error(t, err, out3)
	assert.Contains(t, out3, "SSH-LOCALHOST localhost: its OpenSSH on PATH does not know ssh-mldsa44-ed25519")
	keptPub, err := os.ReadFile(loopKey + ".pub")
	require.NoError(t, err)
	assert.Equal(t, newPub, strings.TrimSpace(string(keptPub)), "existing key untouched on preflight failure")
}
