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

// ai_git_identity_test.go: each AI login's own git identity (README "ai-logins", "Git identity"). Both login plays
// check every identity before their first write and then write it; the script sets user.name and user.email alone,
// says what it would change in check mode, and a second run changes nothing.

func TestAIGitIdentityCheckedBeforeTheFirstWrite(t *testing.T) {
	t.Parallel()
	all, order := aiLoginsTasks(t)
	check := indexOf(t, order, "each login's git identity, checked before the first write")
	assert.Less(t, check, indexOf(t, order, "the AIs' group (sshd lets its members forward an agent, and gives it nothing else)"))
	assert.Equal(t, "git-identity-check.yml", asText(all[order[check]]["ansible.builtin.include_tasks"]))
	assert.Equal(t, "git-identity.yml", asText(all["its own git identity"]["ansible.builtin.include_tasks"]))

	var mac []string
	for _, task := range aiUsersMacosTasks(t) {
		mac = append(mac, asText(task["name"]))
	}
	assert.Less(t, indexOf(t, mac, "each AI's git identity, checked before the first write"),
		indexOf(t, mac, "the users, their groups, their homes and the shared group"))
	assert.Greater(t, indexOf(t, mac, "each AI's own git identity"), indexOf(t, mac, "the users, their groups, their homes and the shared group"))

	b, err := os.ReadFile(aiLoginsRole + "/tasks/git-identity-check.yml")
	require.NoError(t, err)
	for _, want := range []string{"n | capitalize", "n ~ '@' ~ nova_ai_git_domain", "nova_push_guard_people", "two AIs share one git_email", "AI-GIT-IDENTITY REFUSED"} {
		assert.Contains(t, string(b), want)
	}
	g, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	assert.Contains(t, string(g), "nova_ai_git_domain: robotgamedevelopers.ai")
}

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
