//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// ai_logins_authorized_keys_functional_test.go runs the ai-logins role's own key scanner and record check (the two tasks,
// taken from roles/ai-logins/tasks/main.yml as they are) through ansible-core on localhost, over homes in the test's
// directory that a fake getent lists: a key the record names, the control node's key in the fleet login, the runner's
// loopback key and a forced-command line are on record; a bench key in root and the fleet login, an unrestricted
// loopback key in the fleet login and a key in authorized_keys2 are not.

const (
	akControl = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIControlControlControlControlControlCo control@node"
	akAlice   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAliceAliceAliceAliceAliceAliceAliceAli alice"
	akBench   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBenchBenchBenchBenchBenchBenchBenchBen bench-1-load"
	akLoop    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILoopLoopLoopLoopLoopLoopLoopLoopLoopLo nova-localhost@bench-1"
	akGate    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGateGateGateGateGateGateGateGateGateGa gate"
	akOld     = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQOldOldOldOldOldOldOldOldOldOldOld old@laptop"
)

func TestFunctionalAILoginsKeysOffTheRecordAreNamed(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; ai_logins_play_test.go still runs")
	}
	dir := t.TempDir()
	homes := map[string]string{"root": filepath.Join(dir, "root"), "admin": filepath.Join(dir, "admin"), "runner": filepath.Join(dir, "runner"), "alice": filepath.Join(dir, "alice")}
	files := map[string]string{
		"root/.ssh/authorized_keys":   akAlice + "\n" + akBench + "\n",
		"admin/.ssh/authorized_keys":  "# a comment\n\n" + akControl + "\n" + akBench + "\n" + akLoop + "\n" + `command="/usr/bin/gate",restrict ` + akGate + "\n",
		"admin/.ssh/authorized_keys2": akOld + "\n",
		"runner/.ssh/authorized_keys": `from="127.0.0.1,::1" ` + akLoop + "\n",
		"alice/.ssh/authorized_keys":  akBench + "\n",
	}
	for p, c := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, p), []byte(c), 0o600))
	}
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	passwd := ""
	for _, u := range []string{"root", "admin", "runner", "alice"} {
		passwd += u + ":x:0:0::" + homes[u] + ":/bin/bash\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(bin, "getent"), []byte("#!/bin/sh\ncat <<'EOF'\n"+passwd+"EOF\n"), 0o755))

	tasks := roleFileTasks(t, aiLoginsRole+"/tasks/main.yml")
	scan := tasks[taskIndex(tasks, "every key of every other login")]
	audit := tasks[taskIndex(tasks, "the keys on record, and those that are not")]
	delete(scan, "become")
	play := []map[string]any{{
		"hosts": "localhost", "connection": "local", "gather_facts": false,
		"vars": map[string]any{
			"ansible_user": "admin", "github_runner_user": "runner", "nova_control_key": akControl,
			"ai_logins_here":       []any{map[string]any{"name": "alice"}},
			"nova_authorized_keys": map[string]any{"root": []any{akAlice}},
		},
		"tasks": []any{scan, audit,
			map[string]any{"ansible.builtin.debug": map[string]any{"msg": "AUDIT {{ {'unrecorded': ai_logins_unrecorded | map(attribute='login') | zip(ai_logins_unrecorded | map(attribute='comment')) | map('join', ':') | list, 'control': ai_logins_fleet_has_control} | to_json(sort_keys=True) }}"}}},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	pf := filepath.Join(dir, "play.yml")
	require.NoError(t, os.WriteFile(pf, b, 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", pf)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), `AUDIT {\"control\": true, \"unrecorded\": [\"root:bench-1-load\", \"admin:bench-1-load\", \"admin:nova-localhost@bench-1\", \"admin:old@laptop\"]}`, string(out))
}
