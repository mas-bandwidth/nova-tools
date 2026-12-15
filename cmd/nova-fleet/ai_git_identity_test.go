package main

import (
	"os"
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
