//go:build functional

package main

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The reversed witness: the play's own find test, run on a tree with a planted group-writable file and a planted
// path owned by someone other than root, names exactly those paths; a clean tree (all root's when the test runs as
// root) names none.
func TestOpenSSHWritableTestNamesAPlantedPath(t *testing.T) {
	t.Parallel()
	vars := opensshPlay(t)["vars"].(map[string]any)
	var test []string
	for _, a := range anyList(vars["openssh_writable_test"]) {
		test = append(test, asText(a))
	}
	require.NotEmpty(t, test)
	if runtime.GOOS == "darwin" { // the play runs GNU find on Linux; BSD find spells the same test this way
		for i, a := range test {
			switch {
			case a == "/022":
				test[i] = "+022"
			case a == "root" && i > 0 && test[i-1] == "-group":
				test[i] = "wheel"
			}
		}
	}
	find := func(paths ...string) []string {
		out, err := exec.Command("/usr/bin/find", append(append(paths, test...), "-print")...).Output()
		require.NoError(t, err)
		return strings.Fields(string(out))
	}
	root := t.TempDir()
	tree := filepath.Join(root, "openssh")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sbin"), 0o755))
	sshd := filepath.Join(tree, "sbin", "sshd")
	require.NoError(t, os.WriteFile(sshd, []byte("x"), 0o755))
	require.NoError(t, os.Chmod(sshd, 0o755))
	planted := filepath.Join(tree, "sbin", "sshd-planted")
	require.NoError(t, os.WriteFile(planted, []byte("x"), 0o755))
	require.NoError(t, os.Chmod(planted, 0o775)) // group-writable, as the trees were
	require.NoError(t, os.Symlink("sshd", filepath.Join(tree, "sbin", "link")))

	if os.Getuid() == 0 {
		// as root: everything is root's but the planted mode and a planted owner
		owned := filepath.Join(tree, "sbin", "sshd-owned")
		require.NoError(t, os.WriteFile(owned, []byte("x"), 0o755))
		require.NoError(t, os.Chmod(owned, 0o755))
		require.NoError(t, os.Chown(owned, 65534, 0))
		assert.ElementsMatch(t, []string{planted, owned}, find(tree))
		require.NoError(t, os.Chmod(planted, 0o755))
		require.NoError(t, os.Chown(owned, 0, 0))
		assert.Empty(t, find(tree), "a tree all root's, no group or other write")
		return
	}
	// as any other user every path is planted: owned by a user other than root
	got := find(tree)
	assert.Contains(t, got, planted)
	assert.Contains(t, got, sshd)
	assert.Contains(t, got, filepath.Join(tree, "sbin", "link"))
	assert.Len(t, got, 5) // tree, sbin, sshd, planted, link: the directories too
}

// opensshTask is the play's task of that name, at the top level or inside its block.
func opensshTask(t *testing.T, name string) map[string]any {
	t.Helper()
	_, byName, _ := opensshOrder(t)
	task, ok := byName[name]
	require.True(t, ok, "no task named %q", name)
	return task
}

// The state read runs as root: /proc/<pid>/exe of root's sshd is unreadable to the login, and an empty exe once read
// as "another build" on every run, re-swapping sshd on every host each time. The witness: as a login that is not root,
// readlink of a root process's exe answers nothing (Linux; elsewhere there is no /proc and only the structure is
// checked).
func TestFunctionalOpenSSHStateReadIsRoots(t *testing.T) {
	t.Parallel()
	task := opensshTask(t, "the tailnet address and the distro units' state, as they are")
	assert.Equal(t, true, task["become"], "the state read must run as root")
	assert.Contains(t, asText(task["ansible.builtin.shell"]), `readlink "/proc/$p/exe"`)
	if runtime.GOOS != "linux" || os.Getuid() == 0 {
		return
	}
	out, _ := exec.Command("readlink", "/proc/1/exe").Output()
	assert.Empty(t, strings.TrimSpace(string(out)), "a login reads a root process's exe: the become above would not be needed")
}

// The state read's decisions, through ansible on localhost from the stdout each machine state gives: the pinned build
// running is left as declared; another build is an upgrade that reverts to the distro state the first switch recorded,
// never the live (disabled) one, and stops with no record or half of one; an active nova-sshd whose binary was not read
// stops the run rather than being taken for an upgrade.
func TestFunctionalOpenSSHStateReadDecides(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; openssh_play_test.go still runs")
	}
	read := opensshTask(t, "the state read")
	gates := []map[string]any{
		opensshTask(t, "the running nova-sshd's binary was read"),
		opensshTask(t, "an upgrade knows the distro units' state the first switch recorded"),
	}
	const pinned = "/opt/nova/openssh-10.6p2/sbin/sshd"
	for _, tc := range []struct {
		name, stdout string
		stop         bool
		want         string
	}{
		{"fresh", "addr=100.64.0.1\nsocket=enabled\nservice=disabled\nnova=inactive", false, "running=False upgrade=False socket=enabled service=disabled"},
		{"pinned build running", "addr=100.64.0.1\nsocket=disabled\nservice=disabled\nnova=active\nexe=" + pinned + "\nrecorded=enabled,disabled", false, "running=True upgrade=False"},
		{"upgrade", "addr=100.64.0.1\nsocket=disabled\nservice=disabled\nnova=active\nexe=/opt/nova/openssh-10.5p1/sbin/sshd\nrecorded=enabled,disabled", false, "running=False upgrade=True socket=enabled service=disabled old=openssh-10.5p1"},
		{"upgrade with no record", "addr=100.64.0.1\nsocket=disabled\nservice=disabled\nnova=active\nexe=/opt/nova/openssh-10.5p1/sbin/sshd", true, "does not record both"},
		{"upgrade with half a record", "addr=100.64.0.1\nsocket=disabled\nservice=disabled\nnova=active\nexe=/opt/nova/openssh-10.5p1/sbin/sshd\nrecorded=enabled,", true, "does not record both"},
		{"active, binary not read", "addr=100.64.0.1\nsocket=disabled\nservice=disabled\nnova=active", true, "its binary could not be read"},
	} {
		dir := t.TempDir()
		tasks := []map[string]any{{"name": "the machine's answer", "ansible.builtin.set_fact": map[string]any{"openssh_state_raw": map[string]any{"stdout": "{{ '" + tc.stdout + "' }}"}}}, read}
		tasks = append(tasks, gates...)
		tasks = append(tasks, map[string]any{"ansible.builtin.debug": map[string]any{"msg": "STATE running={{ openssh_running }} upgrade={{ openssh_upgrade }} socket={{ openssh_was_socket }} service={{ openssh_was_service }} old={{ openssh_old_build }}"}})
		play := []map[string]any{{"hosts": "localhost", "gather_facts": false, "vars": map[string]any{
			"openssh_sshd": pinned, "openssh_revert": "/usr/local/sbin/nova-sshd-revert", "inventory_hostname_short": "x"}, "tasks": tasks}}
		b, err := yaml.Marshal(play)
		require.NoError(t, err)
		pb := filepath.Join(dir, "state.yml")
		require.NoError(t, os.WriteFile(pb, b, 0o644))
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-c", "local", pb)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"))
		out, err := cmd.CombinedOutput()
		cancel()
		if tc.stop {
			require.Error(t, err, "%s: %s", tc.name, out)
			assert.Contains(t, string(out), "OPENSSH STOP", tc.name)
			assert.Contains(t, string(out), tc.want, tc.name)
			continue
		}
		require.NoError(t, err, "%s: %s", tc.name, out)
		assert.Contains(t, string(out), tc.want, tc.name)
	}
}

// The pre-flight loads the proof identity into a throwaway agent and prints only its type: a key of another type is
// named (and the play stops on it), and a value that is no key exits 98, before anything on the machine changes.
func TestFunctionalOpenSSHPreflightNamesTheIdentityType(t *testing.T) {
	t.Parallel()
	for _, bin := range []string{"ssh-keygen", "ssh-agent", "ssh-add"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed here")
		}
	}
	vars := opensshPlay(t)["vars"].(map[string]any)
	script := strings.ReplaceAll(asText(vars["openssh_pq_preflight_script"]), "{{ nova_openssh_proof_secret }}", "PROOF_ID")
	require.NotContains(t, script, "{{")
	dir := t.TempDir()
	key := filepath.Join(dir, "k")
	require.NoError(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).Run())
	priv, err := os.ReadFile(key)
	require.NoError(t, err)
	run := func(v string) (string, int) {
		cmd := exec.Command("/bin/sh", "-c", script, "openssh-pq-preflight")
		cmd.Env = append(os.Environ(), "PROOF_ID="+v)
		out, err := cmd.Output()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return strings.TrimSpace(string(out)), code
	}
	got, code := run(base64.StdEncoding.EncodeToString(priv))
	assert.Equal(t, 0, code)
	assert.Equal(t, "ssh-ed25519", got, "the type is printed, nothing of the key")
	assert.NotContains(t, anyList(opensshDefaults(t)["nova_sshd_pubkey_add"]), got, "a classical key does not pass the gate")
	_, code = run(base64.StdEncoding.EncodeToString([]byte("not a key")))
	assert.Equal(t, 98, code)
	gate := listText(opensshTask(t, "the proof identity is one the proofs can use")["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, gate, "(openssh_preflight.stdout | trim) in nova_sshd_pubkey_add")
}
