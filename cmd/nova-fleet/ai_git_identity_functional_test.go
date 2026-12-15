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

// The git-identity.sh script, run for real (README "ai-logins", "Git identity"): it sets user.name and user.email
// alone, says what it would change in check mode, changes nothing on a second run and refuses a linked file.

func TestAIGitIdentityScript(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	me, err := user.Current()
	require.NoError(t, err)
	home := t.TempDir()
	script, err := filepath.Abs(aiLoginsRole + "/files/git-identity.sh")
	require.NoError(t, err)
	run := func(mode string) string {
		out, err := exec.Command("/bin/sh", script, home, me.Username, "Stella", "stella@robotgamedevelopers.ai", mode).CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Someone\n\temail = someone@example.invalid\n[core]\n\teditor = vi\n"), 0o600))

	assert.Equal(t, "GIT-IDENTITY "+me.Username+"=stella@robotgamedevelopers.ai would-change (was someone@example.invalid)", run("check"))
	b, err := os.ReadFile(filepath.Join(home, ".gitconfig"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "someone@example.invalid", "check mode writes nothing")

	assert.Equal(t, "GIT-IDENTITY "+me.Username+"=stella@robotgamedevelopers.ai changed (was someone@example.invalid)", run("write"))
	assert.Equal(t, "GIT-IDENTITY "+me.Username+"=stella@robotgamedevelopers.ai unchanged", run("write"))

	ident, err := exec.Command("git", "config", "--file", filepath.Join(home, ".gitconfig"), "--get", "core.editor").Output()
	require.NoError(t, err)
	assert.Equal(t, "vi", strings.TrimSpace(string(ident)), "every other line is left")
	cmd := exec.Command("git", "var", "GIT_AUTHOR_IDENT")
	cmd.Dir = home
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "EMAIL=") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(out), "Stella <stella@robotgamedevelopers.ai> "), string(out))

	link := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(home, ".gitconfig"), filepath.Join(link, ".gitconfig")))
	out, err = exec.Command("/bin/sh", script, link, me.Username, "Stella", "stella@robotgamedevelopers.ai", "write").CombinedOutput()
	assert.Error(t, err)
	assert.Contains(t, string(out), "GIT-IDENTITY-LINK")
}
