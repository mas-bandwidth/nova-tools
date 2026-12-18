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

// ai_logins_never_functional_test.go runs the ai-logins role's own tasks for a machine of nova_ai_logins_never (what
// this machine gets, the read of what is there and its check, taken from roles/ai-logins/tasks/main.yml as they are)
// through ansible-core on localhost, over a fake getent and drop-ins in the test's directory: a machine with nothing
// of an AI's passes and makes no login; one with an AI's login, a login of the play's comment and a drop-in fails,
// naming each, and nothing is removed; a login its owner kept there by hand (nova_ai_logins_never_kept) and its own
// drop-in fail nothing, while any other is still named.

func TestFunctionalAILoginsNeverNamesWhatIsThere(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; ai_logins_play_test.go still runs")
	}
	tasks := roleFileTasks(t, aiLoginsRole+"/tasks/main.yml")
	gets := tasks[taskIndex(tasks, "what this machine gets")]
	read := tasks[taskIndex(tasks, "a machine where no AI login may exist, what is there")]
	kept := tasks[taskIndex(tasks, "the logins kept there by hand, as the read names them")]
	check := tasks[taskIndex(tasks, "no AI login on a machine where none may exist")]
	delete(read, "become")

	run := func(t *testing.T, passwd string, dropins []string, keep map[string]any) (string, string, error) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		require.NoError(t, os.Mkdir(bin, 0o755))
		// getent passwd lists every login; getent passwd <name> answers that login's line, or exits 2
		getent := "#!/bin/sh\ncat > \"$0.db\" <<'EOF'\n" + passwd + "EOF\n" +
			"[ $# -eq 1 ] && { cat \"$0.db\"; exit 0; }\ngrep \"^$2:\" \"$0.db\" || exit 2\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "getent"), []byte(getent), 0o755))
		sudoers := filepath.Join(dir, "sudoers.d")
		require.NoError(t, os.Mkdir(sudoers, 0o750))
		for _, d := range dropins {
			require.NoError(t, os.WriteFile(filepath.Join(sudoers, d), []byte("x\n"), 0o440))
		}
		play := []map[string]any{{
			"hosts": "virtualgo", "connection": "local", "gather_facts": false,
			"vars": map[string]any{
				"ansible_facts":             map[string]any{"kernel": "6.8.0-generic"},
				"nova_ai_logins":            []any{map[string]any{"name": "alice", "key": akAlice, "sudo": true}, map[string]any{"name": "bob", "key": akBench}},
				"nova_ai_logins_never":      []any{"virtualgo"},
				"nova_ai_logins_comment":    "nova-fleet ai-logins",
				"nova_ai_logins_sudoers":    filepath.Join(sudoers, "90-nova-ai-"),
				"nova_ai_logins_never_kept": keep,
			},
			"tasks": []any{gets, read, kept, check,
				map[string]any{"ansible.builtin.debug": map[string]any{"msg": "HERE {{ ai_logins_here | map(attribute='name') | join(',') or '-' }} NEVER {{ ai_logins_never }}"}}},
		}}
		b, err := yaml.Marshal(play)
		require.NoError(t, err)
		pf := filepath.Join(dir, "play.yml")
		require.NoError(t, os.WriteFile(pf, b, 0o644))
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "virtualgo,", pf)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
		out, err := cmd.CombinedOutput()
		return string(out), sudoers, err
	}

	t.Run("none present", func(t *testing.T) {
		t.Parallel()
		out, _, err := run(t, "root:x:0:0::/root:/bin/bash\nnova:x:1000:1000:Nova:/home/nova:/bin/bash\n", nil, map[string]any{})
		require.NoError(t, err, out)
		assert.Contains(t, out, "HERE - NEVER True", "no login is made there")
	})
	t.Run("present", func(t *testing.T) {
		t.Parallel()
		passwd := "root:x:0:0::/root:/bin/bash\nalice:x:1001:1001:nova-fleet ai-logins:/home/alice:/bin/bash\n" +
			"old-ai:x:1002:1002:nova-fleet ai-logins:/home/old-ai:/bin/bash\n"
		out, sudoers, err := run(t, passwd, []string{"90-nova-ai-alice", "10-other"}, map[string]any{})
		require.Error(t, err, out)
		assert.Contains(t, out, "AI-LOGINS NEVER virtualgo: present "+filepath.Join(sudoers, "90-nova-ai-alice")+", login alice, login old-ai;", out)
		assert.NotContains(t, out, "10-other")
		assert.NotContains(t, out, "login bob")
		assert.FileExists(t, filepath.Join(sudoers, "90-nova-ai-alice"), "nothing is removed")
	})
	t.Run("kept by hand", func(t *testing.T) {
		t.Parallel()
		passwd := "root:x:0:0::/root:/bin/bash\nalice:x:1001:1001:nova-fleet ai-logins:/home/alice:/bin/bash\n"
		out, sudoers, err := run(t, passwd, []string{"90-nova-ai-alice"}, map[string]any{"virtualgo": []any{"alice"}})
		require.NoError(t, err, out)
		assert.Contains(t, out, "HERE - NEVER True", "a kept login is never made")
		assert.FileExists(t, filepath.Join(sudoers, "90-nova-ai-alice"), "nothing is removed")
	})
	t.Run("kept elsewhere only", func(t *testing.T) {
		t.Parallel()
		passwd := "root:x:0:0::/root:/bin/bash\nalice:x:1001:1001:nova-fleet ai-logins:/home/alice:/bin/bash\nbob:x:1002:1002:nova-fleet ai-logins:/home/bob:/bin/bash\n"
		out, _, err := run(t, passwd, nil, map[string]any{"virtualgo": []any{"alice"}, "uptime": []any{"bob"}})
		require.Error(t, err, out)
		assert.Contains(t, out, "AI-LOGINS NEVER virtualgo: present login bob;", "a login kept on another machine is still named here")
	})
}
