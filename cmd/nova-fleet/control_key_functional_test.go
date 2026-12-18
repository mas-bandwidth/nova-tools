//go:build functional

package main

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// control_key_functional_test.go runs, through ansible-core on this machine with the local connection, the tasks that
// keep the control node the one way in once Tailscale SSH is off: the controlkey role (its key read before anything
// changes) and join's authorized keys for the login; tailscale_ssh_off_functional_test.go has the tailscale role's.
// Each writes only inside the test's own directory: every authorized_keys path is the test's.

const (
	testControlKey  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIcontrolKey control@node"
	testControlKey2 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIsecondKey second@node"
	testFirstKey    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIproviderKey provider@console"
	testStrayKey    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIbenchKey nova@bench-2"
)

// fakeSSHAdd lists the file $FAKE_AGENT names as ssh-add -L does, or says the agent has none (exit 1); every call is
// logged.
const fakeSSHAdd = `#!/bin/sh
echo "$*" >> "$FAKE_SSH_ADD_LOG"
if [ -s "$FAKE_AGENT" ]; then cat "$FAKE_AGENT"; exit 0; fi
echo "The agent has no identities."
exit 1
`

type playRun struct {
	dir, bin, agent, log string
	env                  []string // more of the play's environment (HOME for a test that must not read the real ~/.ssh)
}

func newPlayRun(t *testing.T) *playRun {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	r := &playRun{dir: t.TempDir()}
	r.bin, r.agent, r.log = filepath.Join(r.dir, "bin"), filepath.Join(r.dir, "agent"), filepath.Join(r.dir, "ssh-add.log")
	require.NoError(t, os.MkdirAll(r.bin, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(r.dir, ".ssh"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, "ssh-add"), []byte(fakeSSHAdd), 0o755))
	return r
}

// play writes tasks as a play on localhost and runs it with the extra -e JSON, returning its output.
func (r *playRun) play(t *testing.T, vars map[string]any, facts bool, tasks []map[string]any, extra ...string) (string, error) {
	t.Helper()
	roles, err := filepath.Abs("roles")
	require.NoError(t, err)
	b, err := yaml.Marshal([]map[string]any{{"hosts": "localhost", "connection": "local", "gather_facts": facts, "gather_subset": []string{"min"}, "vars": vars, "tasks": tasks}})
	require.NoError(t, err)
	path := filepath.Join(r.dir, "play.yml")
	require.NoError(t, os.WriteFile(path, b, 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", append([]string{"-i", "localhost,", path}, extra...)...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_ROLES_PATH="+roles, "TMPDIR="+r.dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(r.dir, "tmp"),
		"ANSIBLE_PYTHON_INTERPRETER=auto_silent", "ANSIBLE_ASYNC_DIR="+filepath.Join(r.dir, "async"), "PATH="+r.bin+":"+os.Getenv("PATH"), "FAKE_AGENT="+r.agent, "FAKE_SSH_ADD_LOG="+r.log)
	cmd.Env = append(cmd.Env, r.env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ownHome makes this test's user a login whose home is the run's directory, for home-file.sh (getent, on PATH), and
// puts the roles beside the play, where a play's {{ playbook_dir }}/roles/... finds them.
func (r *playRun) ownHome(t *testing.T) {
	t.Helper()
	me, err := user.Current()
	require.NoError(t, err)
	line := me.Username + ":x:" + me.Uid + ":" + me.Gid + "::" + r.dir + ":/bin/sh\n"
	getent := "#!/bin/sh\n[ \"$1\" = passwd ] || exit 2\nif [ $# -eq 1 ] || [ \"$2\" = " + me.Username + " ]; then printf '%s' '" + line + "'; exit 0; fi\nexit 2\n"
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, "getent"), []byte(getent), 0o755))
	roles, err := filepath.Abs("roles")
	require.NoError(t, err)
	if _, err := os.Lstat(filepath.Join(r.dir, "roles")); os.IsNotExist(err) {
		require.NoError(t, os.Symlink(roles, filepath.Join(r.dir, "roles")))
	}
}

func (r *playRun) read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, rel))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	return string(b)
}

// classicalTestKeys lets a test whose subject is not the key's type use the classical test keys above: the controlkey
// role takes only post-quantum types by default (nova_control_key_types).
var classicalTestKeys = []string{"-e", `{"nova_control_key_types": ["ssh-ed25519"]}`}

var controlKeyTasks = []map[string]any{
	{"ansible.builtin.include_role": map[string]any{"name": "controlkey"}},
	{"ansible.builtin.debug": map[string]any{"msg": "KEY={{ nova_control_key }}"}},
}

// The key is nova_control_ssh_pubkey when given (ssh-add is not asked), else the agent's key when it holds exactly one.
// An agent holding several is refused, never guessed from; with no key, or a value that is not one public key line,
// the run stops there, before the next task, with the remedy.
func TestFunctionalControlKeyIsTheGivenOrTheAgentsOnly(t *testing.T) {
	t.Parallel()
	r := newPlayRun(t)
	require.NoError(t, os.WriteFile(r.agent, []byte(testControlKey+"\n"), 0o600))
	out, err := r.play(t, nil, false, controlKeyTasks, classicalTestKeys...)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"msg": "KEY=`+testControlKey+`"`)

	require.NoError(t, os.WriteFile(r.agent, []byte(testControlKey+"\n"+testControlKey2+"\n"), 0o600))
	out, err = r.play(t, nil, false, controlKeyTasks, classicalTestKeys...)
	require.Error(t, err, out)
	assert.Contains(t, out, "CONTROLKEY STOP localhost: no one public key for the control node to log in with (ssh-add -L lists 2 keys (control@node, second@node) and nova_control_ssh_pubkey does not say which); nothing was changed.")
	assert.Contains(t, out, "run: ssh-add -L")
	assert.NotContains(t, out, "KEY=")

	require.NoError(t, os.Remove(r.log))
	out, err = r.play(t, nil, false, controlKeyTasks, append(classicalTestKeys, "-e", "nova_control_ssh_pubkey='"+testControlKey2+"'")...)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"msg": "KEY=`+testControlKey2+`"`)
	// a given key is never chosen from the agent (it holds two here); the agent is read once, by the guard, only to
	// prove the control node holds the key it authorizes
	assert.Equal(t, "-L\n", r.read(t, "ssh-add.log"), "a given key: the agent is asked only whether it holds it")

	require.NoError(t, os.Remove(r.agent))
	out, err = r.play(t, nil, false, controlKeyTasks, classicalTestKeys...)
	require.Error(t, err, out)
	assert.Contains(t, out, "CONTROLKEY STOP localhost: no one public key for the control node to log in with (ssh-add -L listed none: The agent has no identities.); nothing was changed.")
	assert.NotContains(t, out, "KEY=")

	out, err = r.play(t, nil, false, controlKeyTasks, append(classicalTestKeys, "-e", "nova_control_ssh_pubkey='SHA256:abcdef'")...)
	require.Error(t, err, out)
	assert.Contains(t, out, "CONTROLKEY STOP localhost: no one public key for the control node to log in with (nova_control_ssh_pubkey is not one public key line: SHA256:abcdef)")
}

// join's task, as join.yml has it: the login's authorized_keys become exactly the first login's keys (from the machine,
// or the control node's file nova_join_authorized_keys names) and the control node's key; a key planted there is gone;
// a second run changes nothing.
func TestFunctionalJoinAuthorizesExactlyTheFirstKeysAndTheControlNode(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("join.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	var task map[string]any
	for _, p := range plays {
		if asText(p["name"]) == "the login (Linux, as root, or as the first login through sudo)" {
			tasks := flattenTasks(t, toTasks(p["tasks"]))
			if i := taskIndex(tasks, "the authorized keys of {{ join_login }}"); i >= 0 {
				task = tasks[i]
			}
		}
	}
	require.NotNil(t, task, "join.yml's login play has no task giving the login its keys")
	me, err := user.Current()
	require.NoError(t, err)

	for _, from := range []string{"the machine", "a file on the control node"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			r := newPlayRun(t)
			r.ownHome(t)
			keys := filepath.Join(r.dir, ".ssh", "authorized_keys")
			require.NoError(t, os.WriteFile(keys, []byte(testStrayKey+"\n"), 0o600))
			first := "# the provider's key\n" + testFirstKey + "\n"
			vars := map[string]any{"join_login": me.Username, "join_user": map[string]any{"home": r.dir}, "join_ssh_dir": map[string]any{"changed": false}}
			var extra []string
			if from == "the machine" {
				vars["join_first_keys"] = map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(first))}
			} else {
				file := filepath.Join(r.dir, "provider_keys")
				require.NoError(t, os.WriteFile(file, []byte(first), 0o600))
				extra = []string{"-e", "nova_join_authorized_keys=" + file}
			}
			tasks := []map[string]any{{"ansible.builtin.set_fact": map[string]any{"nova_control_key": testControlKey}}, task}
			for run := 1; run <= 2; run++ {
				out, err := r.play(t, vars, false, tasks, extra...)
				require.NoError(t, err, out)
				got := r.read(t, ".ssh/authorized_keys")
				assert.Contains(t, got, testFirstKey, "run %d", run)
				assert.Contains(t, got, testControlKey, "run %d", run)
				assert.NotContains(t, got, testStrayKey, "run %d: a key the join did not give stays", run)
				assert.Equal(t, 2, strings.Count(got, "ssh-ed25519 "), "run %d:\n%s", run, got)
				if run == 2 {
					assert.Regexp(t, `localhost +: ok=\d+ +changed=0 `, out, "a second run changed something")
				}
			}
		})
	}
}

// OpenSSH 10.6's standard ssh-mldsa44-ed25519 key works as the control node's key (from ssh-add -L or
// nova_control_ssh_pubkey, and through join's authorized_key task), while 10.5's retired @openssh.com spelling stops.
func TestFunctionalControlKeyAcceptsPostQuantumMLDSA44(t *testing.T) {
	t.Parallel()
	const retiredPQ = "ssh-mldsa44-ed25519@openssh.com AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAZuBa8LezcHj0k1NNarJYNGQ5 control@node"
	r := newPlayRun(t)
	require.NoError(t, os.WriteFile(r.agent, []byte(testControlKeyMLDSA44+"\n"), 0o600))
	out, err := r.play(t, nil, false, controlKeyTasks)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"msg": "KEY=`+testControlKeyMLDSA44+`"`)

	out, err = r.play(t, nil, false, controlKeyTasks, "-e", "nova_control_ssh_pubkey='"+testControlKeyMLDSA44+"'")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"msg": "KEY=`+testControlKeyMLDSA44+`"`)

	out, err = r.play(t, nil, false, controlKeyTasks, "-e", "nova_control_ssh_pubkey='"+retiredPQ+"'")
	require.Error(t, err, out)
	assert.Contains(t, out, "CONTROLKEY STOP localhost: no one public key for the control node to log in with")
	assert.NotContains(t, out, "KEY=")
}

// The lock-out guard (drift 2026-12-17): the control node's key must be post-quantum and held by the control node
// (its agent, or an identity file ssh -G names whose public half it is) before a play that includes controlkey writes
// it anywhere. The 12-17 shape: the record named the classical key, still on the control node's disk, after the fleet
// had moved to rowan-pq. ssh and ssh-keygen are fakes here, so no real key file is ever read.
func TestFunctionalControlKeyIsPostQuantumAndHeld(t *testing.T) {
	t.Parallel()
	const otherPQ = "ssh-mldsa44-ed25519 AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAOtherKeyOtherKeyOther other@node"
	setup := func(t *testing.T, idLine string) *playRun {
		r := newPlayRun(t)
		r.env = []string{"HOME=" + r.dir} // the guard also reads ~/.ssh: the test's own, never the real one
		id := filepath.Join(r.dir, "id_control")
		if idLine != "" {
			require.NoError(t, os.WriteFile(id, []byte(idLine+"\n"), 0o600))
		}
		// ssh -G names one identity file; ssh-keygen -y prints the public line the fake key file holds
		require.NoError(t, os.WriteFile(filepath.Join(r.bin, "ssh"), []byte("#!/bin/sh\n[ \"$1\" = -G ] && echo \"identityfile "+id+"\"\nexit 0\n"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(r.bin, "ssh-keygen"), []byte("#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -f ] && { cat \"$2\"; exit 0; }; shift; done\nexit 1\n"), 0o755))
		return r
	}
	given := func(k string) []string { return []string{"-e", "nova_control_ssh_pubkey='" + k + "'"} }

	t.Run("held in an identity file", func(t *testing.T) {
		t.Parallel()
		r := setup(t, testControlKeyMLDSA44)
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKeyMLDSA44)...)
		require.NoError(t, err, out)
		assert.Contains(t, out, `"msg": "KEY=`+testControlKeyMLDSA44+`"`)
	})
	t.Run("held in the agent", func(t *testing.T) {
		t.Parallel()
		r := setup(t, otherPQ)
		require.NoError(t, os.WriteFile(r.agent, []byte(testControlKeyMLDSA44+"\n"), 0o600))
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKeyMLDSA44)...)
		require.NoError(t, err, out)
		assert.Contains(t, out, `"msg": "KEY=`+testControlKeyMLDSA44+`"`)
	})
	// join's own connection is localhost, whose block on the Studio names another key (nova-localhost), and a machine
	// may have no Host block at all: a key pair in ~/.ssh holding the key is held either way
	pair := func(t *testing.T, r *playRun, pub string, private bool) {
		require.NoError(t, os.WriteFile(filepath.Join(r.dir, ".ssh", "ctl.pub"), []byte(pub+"\n"), 0o644))
		if private {
			require.NoError(t, os.WriteFile(filepath.Join(r.dir, ".ssh", "ctl"), []byte(pub+"\n"), 0o600))
		}
	}
	t.Run("ssh -G names another key, the pair in ~/.ssh holds it (join's localhost)", func(t *testing.T) {
		t.Parallel()
		r := setup(t, otherPQ)
		pair(t, r, testControlKeyMLDSA44, true)
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKeyMLDSA44)...)
		require.NoError(t, err, out)
		assert.Contains(t, out, `"msg": "KEY=`+testControlKeyMLDSA44+`"`)
	})
	t.Run("no Host block, the pair in ~/.ssh holds it", func(t *testing.T) {
		t.Parallel()
		r := setup(t, "")
		pair(t, r, testControlKeyMLDSA44, true)
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKeyMLDSA44)...)
		require.NoError(t, err, out)
		assert.Contains(t, out, `"msg": "KEY=`+testControlKeyMLDSA44+`"`)
	})
	t.Run("a .pub alone is not held", func(t *testing.T) {
		t.Parallel()
		r := setup(t, "")
		pair(t, r, testControlKeyMLDSA44, false)
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKeyMLDSA44)...)
		require.Error(t, err, out)
		assert.Contains(t, out, "CONTROLKEY STOP localhost: the control node does not hold ssh-mldsa44-ed25519 control@node")
	})
	t.Run("not held", func(t *testing.T) {
		t.Parallel()
		r := setup(t, otherPQ)
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKeyMLDSA44)...)
		require.Error(t, err, out)
		assert.Contains(t, out, "CONTROLKEY STOP localhost: the control node does not hold ssh-mldsa44-ed25519 control@node")
		assert.Contains(t, out, "nothing was changed")
		assert.NotContains(t, out, "KEY=")
	})
	t.Run("classical, though held", func(t *testing.T) {
		t.Parallel()
		r := setup(t, testControlKey)
		require.NoError(t, os.WriteFile(r.agent, []byte(testControlKey+"\n"), 0o600))
		out, err := r.play(t, nil, false, controlKeyTasks, given(testControlKey)...)
		require.Error(t, err, out)
		assert.Contains(t, out, "CONTROLKEY STOP localhost: the control node's key is ssh-ed25519 control@node, not one of ssh-mldsa44-ed25519; nothing was changed.")
		assert.NotContains(t, out, "whether the control node holds", "the type is refused before anything else is read")
		assert.NotContains(t, out, "KEY=")
	})
	t.Run("under --check too", func(t *testing.T) {
		t.Parallel()
		r := setup(t, otherPQ)
		out, err := r.play(t, nil, false, controlKeyTasks, append(given(testControlKeyMLDSA44), "--check")...)
		require.Error(t, err, out)
		assert.Contains(t, out, "CONTROLKEY STOP localhost: the control node does not hold")
	})
}

// 0006: join writes a post-quantum control key (ssh-mldsa44-ed25519), which ansible.posix.authorized_key 2.2.2 refused
// as "invalid key specified"; exactly the first login's keys and it, as the login, and a second run changes nothing.
func TestFunctionalJoinAuthorizesAPostQuantumControlKey(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("join.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	var task map[string]any
	for _, p := range plays {
		if asText(p["name"]) == "the login (Linux, as root, or as the first login through sudo)" {
			tasks := flattenTasks(t, toTasks(p["tasks"]))
			if i := taskIndex(tasks, "the authorized keys of {{ join_login }}"); i >= 0 {
				task = tasks[i]
			}
		}
	}
	require.NotNil(t, task)
	me, err := user.Current()
	require.NoError(t, err)
	r := newPlayRun(t)
	r.ownHome(t)
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, ".ssh", "authorized_keys"), []byte(testStrayKey+"\n"), 0o600))
	first := "# the provider's key\n" + testFirstKey + "\n"
	vars := map[string]any{"join_login": me.Username, "join_user": map[string]any{"home": r.dir}, "join_ssh_dir": map[string]any{"changed": false},
		"join_first_keys": map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(first))}}
	tasks := []map[string]any{{"ansible.builtin.set_fact": map[string]any{"nova_control_key": testControlKeyMLDSA44}}, task}
	for run := 1; run <= 2; run++ {
		out, err := r.play(t, vars, false, tasks)
		require.NoError(t, err, out)
		assert.Equal(t, testFirstKey+"\n"+testControlKeyMLDSA44+"\n", r.read(t, ".ssh/authorized_keys"), "run %d", run)
		if run == 2 {
			assert.Regexp(t, `localhost +: ok=\d+ +changed=0 `, out, "a second run changed something")
		}
	}
}
