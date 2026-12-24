//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// ai_home_links_functional_test.go runs ai-logins' own tasks for an AI's home (the link read, its assert, and its own
// keys) through ansible-core on localhost, as the AI's home is planted with a link: ~/.ssh to /root/.ssh, to
// /usr/local/bin, and to a directory of the test's own standing in for them. Each must stop the play before a write,
// with nothing written where the link points, and a home with no link must still get its keys, written as the login.
// The login is this test's own user (fake getent), so the play's become is dropped and its writes are the login's.
// Cold review of the 2026-12-17 drift series, finding 1.
func TestFunctionalAILoginsRefuseALinkedHomeAndWriteNothingThrough(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; ai_logins_play_test.go still runs")
	}
	me, err := user.Current()
	require.NoError(t, err)
	role, err := filepath.Abs(aiLoginsRole)
	require.NoError(t, err)
	tasks := roleFileTasks(t, aiLoginsRole+"/tasks/main.yml")
	var use []any
	for _, n := range []string{"no link in the paths the plays write in an AI's home (lstat, as root)", "an AI's home holds no link the plays would write through", "its own keys, and no other"} {
		task := tasks[taskIndex(tasks, n)]
		delete(task, "become")
		use = append(use, task)
	}
	use = append(use, map[string]any{"ansible.builtin.debug": map[string]any{"msg": "KEYS-WRITTEN"}})

	run := func(t *testing.T, plant func(home string)) (string, string, error) {
		dir := t.TempDir()
		dir, err := filepath.EvalSymlinks(dir)
		require.NoError(t, err)
		home := filepath.Join(dir, "home", me.Username)
		require.NoError(t, os.MkdirAll(home, 0o700))
		plant(home)
		bin := filepath.Join(dir, "bin")
		require.NoError(t, os.Mkdir(bin, 0o755))
		line := me.Username + ":x:" + me.Uid + ":" + me.Gid + "::" + home + ":/bin/sh\n"
		getent := "#!/bin/sh\n[ \"$1\" = passwd ] || exit 2\nif [ $# -eq 1 ] || [ \"$2\" = " + me.Username + " ]; then printf '%s' '" + line + "'; exit 0; fi\nexit 2\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "getent"), []byte(getent), 0o755))
		play := []map[string]any{{
			"hosts": "localhost", "connection": "local", "gather_facts": false,
			"vars":  map[string]any{"role_path": role, "ai_logins_here": []any{map[string]any{"name": me.Username, "key": []any{testControlKeyMLDSA44, testFirstKey}}}},
			"tasks": use,
		}}
		b, err := yaml.Marshal(play)
		require.NoError(t, err)
		pf := filepath.Join(dir, "play.yml")
		require.NoError(t, os.WriteFile(pf, b, 0o644))
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", pf)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir, "ANSIBLE_PYTHON_INTERPRETER=auto_silent")
		out, err := cmd.CombinedOutput()
		return string(out), home, err
	}

	for name, target := range map[string]string{"to /root/.ssh": "/root/.ssh", "to /usr/local/bin": "/usr/local/bin"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before, statErr := os.Lstat(filepath.Join(target, "authorized_keys"))
			out, home, err := run(t, func(home string) { require.NoError(t, os.Symlink(target, filepath.Join(home, ".ssh"))) })
			require.Error(t, err, out)
			assert.Contains(t, out, "AI-LOGINS REFUSED localhost: LINKED "+me.Username+" "+filepath.Join(home, ".ssh"))
			assert.Contains(t, out, "nothing was written in any AI's home")
			assert.NotContains(t, out, "KEYS-WRITTEN")
			after, afterErr := os.Lstat(filepath.Join(target, "authorized_keys"))
			assert.Equal(t, os.IsNotExist(statErr), os.IsNotExist(afterErr), "nothing made at %s", target)
			if statErr == nil && afterErr == nil {
				assert.Equal(t, before.ModTime(), after.ModTime(), "nothing changed at %s", target)
			}
		})
	}
	t.Run("to a directory of the test's own, and a linked file", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		out, _, err := run(t, func(home string) {
			require.NoError(t, os.Mkdir(filepath.Join(home, ".ssh"), 0o700))
			require.NoError(t, os.Symlink(filepath.Join(outside, "victim"), filepath.Join(home, ".ssh", "authorized_keys")))
		})
		require.Error(t, err, out)
		assert.Contains(t, out, "AI-LOGINS REFUSED localhost: LINKED")
		entries, err := os.ReadDir(outside)
		require.NoError(t, err)
		assert.Empty(t, entries, "nothing written through the link")
	})
	t.Run("no link: its keys, written as the login", func(t *testing.T) {
		t.Parallel()
		out, home, err := run(t, func(string) {})
		require.NoError(t, err, out)
		assert.Contains(t, out, "KEYS-WRITTEN")
		b, err := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys"))
		require.NoError(t, err)
		assert.Equal(t, testControlKeyMLDSA44+"\n"+testFirstKey+"\n", string(b), "two keys, two lines")
		fi, err := os.Stat(filepath.Join(home, ".ssh"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	})
}
