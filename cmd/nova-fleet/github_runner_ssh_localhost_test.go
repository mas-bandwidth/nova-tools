package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// github_runner_ssh_localhost_test.go is the structural test of `ssh localhost` as a Mac's runner login
// (roles/github-runner/tasks/ssh-localhost.yml; cmd/nova-fleet/README.md, "ssh localhost"). The play's own last task
// is the proof on the machine: a real `ssh localhost true` as the login.

// The include runs on a Mac only, for the fleet login's own runners or a runner login of its own, on by default, and
// --tags ssh-localhost runs it alone.
func TestSSHLocalhostIncludeIsMacOnlyAndTagged(t *testing.T) {
	t.Parallel()
	assert.Equal(t, true, runnerDefaults(t)["github_runner_ssh_localhost"], "every Mac by default")
	assert.Equal(t, "{{ github_runner_home }}/.ssh/nova-localhost", runnerDefaults(t)["github_runner_ssh_localhost_key"])
	assert.Equal(t, "/etc/ssh/ssh_host_ed25519_key.pub", runnerDefaults(t)["github_runner_ssh_localhost_host_pub"])
	inc := runnerTask(t, roleTaskFile(t, "main.yml"), "ssh localhost as the runner login (macOS)")
	file := inc["ansible.builtin.include_tasks"].(map[string]any)
	assert.Equal(t, "ssh-localhost.yml", asText(file["file"]))
	assert.Equal(t, []any{"ssh-localhost"}, file["apply"].(map[string]any)["tags"])
	assert.Equal(t, []any{"ssh-localhost"}, inc["tags"])
	when := asText(inc["when"])
	assert.Contains(t, when, "ansible_facts['system'] == 'Darwin'", "never a Linux runner login: there a machine's sshd refuses it")
	assert.Contains(t, when, "github_runner_ssh_localhost | bool")
	assert.NotContains(t, when, "github_runner_other", "a Mac's runner login of its own gets it too")

	// On a Linux bench, the fleet login (never the runner login, which sshd refuses): its own home and name.
	lin := runnerTask(t, roleTaskFile(t, "main.yml"), "ssh localhost as the fleet login (Linux bench)")
	lfile := lin["ansible.builtin.include_tasks"].(map[string]any)
	assert.Equal(t, "ssh-localhost.yml", asText(lfile["file"]))
	assert.Equal(t, []any{"ssh-localhost"}, lin["tags"])
	vars := lin["vars"].(map[string]any)
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}", asText(vars["github_runner_home"]), "the fleet login's home, not the runner login's")
	assert.Equal(t, "{{ ansible_facts['user_id'] }}", asText(vars["github_runner_user"]))
	lwhen := asText(lin["when"])
	assert.Contains(t, lwhen, "ansible_facts['system'] == 'Linux'")
	assert.Contains(t, lwhen, "'bench' in group_names", "benches only")
}

// The loopback key is OpenSSH 10.6's post-quantum mldsa44-ed25519, upgrading any older classical nova-localhost key
// and purging older nova-localhost@ lines from authorized_keys; authorized from loopback alone, checked against the
// machine's own host key, and proved by a real login, never under --check.
func TestSSHLocalhostIsLoopbackOnlyAndProved(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "ssh-localhost.yml")

	q := runnerTask(t, tasks, "this machine's OpenSSH knows ssh-mldsa44-ed25519 (ssh localhost)")
	assert.Contains(t, asText(q["ansible.builtin.assert"].(map[string]any)["that"]), "'ssh-mldsa44-ed25519'")

	clearKey := runnerTask(t, tasks, "an older non-post-quantum loopback key, removed before mldsa44-ed25519 is made (ssh localhost)")
	assert.Equal(t, "not (github_runner_ssh_localhost_is_pq | bool)", asText(clearKey["when"]))
	assert.Equal(t, "{{ github_runner_ssh_localhost_other }}", asText(clearKey["become"]))
	assert.Equal(t, "{{ github_runner_user }}", asText(clearKey["become_user"]))

	gen := runnerTask(t, tasks, "the loopback key (ssh localhost)")["ansible.builtin.command"].(map[string]any)
	assert.Equal(t, "{{ github_runner_ssh_localhost_key }}", asText(gen["creates"]), "made once; a second run keeps the key")
	assert.Contains(t, gen["argv"], "mldsa44-ed25519")
	assert.NotContains(t, gen["argv"], "ed25519")

	purgeAuth := runnerTask(t, tasks, "any older loopback key lines, removed from authorized_keys (ssh localhost)")
	assert.Equal(t, "absent", asText(purgeAuth["ansible.builtin.lineinfile"].(map[string]any)["state"]))
	assert.Contains(t, asText(purgeAuth["when"]), "^ssh-mldsa44-ed25519 AAAA[A-Za-z0-9+/=]+$")

	auth := runnerTask(t, tasks, "the loopback key, authorized from loopback only (ssh localhost)")
	authArgs := auth["ansible.builtin.lineinfile"].(map[string]any)
	assert.Contains(t, asText(authArgs["line"]), `from="127.0.0.1,::1" `, "loopback only")
	assert.Equal(t, "0600", asText(authArgs["mode"]))
	assert.Contains(t, asText(auth["when"]), "^ssh-mldsa44-ed25519 AAAA[A-Za-z0-9+/=]+$")

	rootAuth := runnerTask(t, tasks, "the loopback key, authorized from loopback only in root's file (ssh localhost, a runner login of its own)")
	assert.Contains(t, asText(rootAuth["when"]), "^ssh-mldsa44-ed25519 AAAA[A-Za-z0-9+/=]+$")

	known := runnerTask(t, tasks, "the machine's own host key, for localhost (ssh localhost)")["ansible.builtin.copy"].(map[string]any)
	assert.Contains(t, asText(known["content"]), "localhost,127.0.0.1,::1 {{ github_runner_ssh_localhost_hostkey }}")

	cfg := asText(runnerTask(t, tasks, "localhost offers the loopback key (ssh localhost)")["ansible.builtin.blockinfile"].(map[string]any)["block"])
	for _, want := range []string{"Host localhost 127.0.0.1 ::1", "IdentityFile {{ github_runner_ssh_localhost_key }}",
		"IdentitiesOnly yes", "PubkeyAcceptedAlgorithms +ssh-mldsa44-ed25519", "StrictHostKeyChecking yes",
		"UserKnownHostsFile {{ github_runner_ssh_localhost_key }}.known_hosts", "Match all"} {
		assert.Contains(t, cfg, want)
	}

	proof := runnerTask(t, tasks, "ssh localhost as the runner login")
	assert.Contains(t, proof["ansible.builtin.command"].(map[string]any)["argv"], "localhost")
	assert.Equal(t, "not ansible_check_mode", asText(proof["when"]))
	must := runnerTask(t, tasks, "ssh localhost works as the runner login")
	assert.Equal(t, "github_runner_ssh_localhost_proof.rc == 0", asText(must["ansible.builtin.assert"].(map[string]any)["that"]))
}
