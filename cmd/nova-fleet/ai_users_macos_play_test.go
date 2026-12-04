package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// ai_users_macos_play_test.go is the structural half of the ai-users-macos play: Macs only, decided from the row
// before anything connects; every refusal comes before the first write; the AIs are five fixed names and ids below
// 500 that never include rowan; their accounts carry no password and no AuthenticationAuthority; the seat keys are
// copied (never moved) on the control node only, and never shown. ai-users.sh itself runs dscl, so it is exercised
// by the play on the Macs (a second run reports changes=0), never by a unit test.

const aiUsersMacosRole = "roles/ai-users-macos"

func aiUsersMacosTasks(t *testing.T) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(aiUsersMacosRole + "/tasks/main.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	return flattenTasks(t, mapsOf(t, raw))
}

func TestAIUsersMacosEndsOnEveryRowButDarwin(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("ai-users-macos.yml")
	require.NoError(t, err)
	var docs []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &docs))
	require.Len(t, docs, 1)
	assert.Equal(t, false, docs[0]["gather_facts"], "nothing connects before the row's os is read")
	tasks := mapsOf(t, docs[0]["tasks"])
	require.NotEmpty(t, tasks)
	assert.Equal(t, "end_host", tasks[0]["ansible.builtin.meta"])
	assert.Equal(t, "(nova_os | default('linux')) != 'darwin'", tasks[0]["when"])
}

func TestAIUsersMacosDefaults(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(aiUsersMacosRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d struct {
		Users []struct {
			Name string `yaml:"name"`
			UID  int    `yaml:"uid"`
		} `yaml:"ai_users_macos_users"`
		Group    string `yaml:"ai_users_macos_group"`
		GID      int    `yaml:"ai_users_macos_gid"`
		Shell    string `yaml:"ai_users_macos_shell"`
		KeysHost string `yaml:"ai_users_macos_keys_host"`
	}
	require.NoError(t, yaml.Unmarshal(b, &d))
	want := map[string]int{"stella": 451, "johnny": 452, "emma": 453, "alex": 454, "aurora": 455}
	got := map[string]int{}
	for _, u := range d.Users {
		got[u.Name] = u.UID
	}
	assert.Equal(t, want, got, "agreed with the Nexus session: the same ids on every Mac")
	assert.NotContains(t, got, "rowan", "Rowan stays in the login's own account")
	assert.Equal(t, "nexus-ai", d.Group)
	assert.Equal(t, 450, d.GID)
	assert.Equal(t, "/bin/zsh", d.Shell)
	assert.Equal(t, "studio", d.KeysHost, "the control node holds the seat keys")
}

func TestAIUsersMacosRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	tasks := aiUsersMacosTasks(t)
	index := func(name string) int {
		for i, task := range tasks {
			if task["name"] == name {
				return i
			}
		}
		t.Fatalf("no task %q", name)
		return -1
	}
	write := index("the users, their groups, their homes and the shared group")
	for _, refusal := range []string{
		"the names and ids are the play's own shape",
		"who holds each name and id, and the login's home (a read)",
		"no name or id is held by anything else, no AI is an admin, and the login is an account",
	} {
		assert.Less(t, index(refusal), write, refusal)
	}
	read := tasks[index("who holds each name and id, and the login's home (a read)")]
	assert.Nil(t, read["become"], "the read runs as the login")
	assert.Contains(t, asText(read["ansible.builtin.script"].(map[string]any)["cmd"]), "ai-users.sh read ")
	w := tasks[write]
	assert.Equal(t, true, w["become"])
	assert.Contains(t, asText(w["ansible.builtin.script"].(map[string]any)["cmd"]), "'plan' if ansible_check_mode else 'apply'",
		"under --check the script only plans")
}

// a key is copied, never moved, on the control node only, and neither the result nor --diff shows its text
func TestAIUsersMacosKeysAreCopiedAndNeverShown(t *testing.T) {
	t.Parallel()
	tasks := aiUsersMacosTasks(t)
	var block, cp map[string]any
	for _, task := range tasks {
		if task["name"] == "each AI's seat keys, on the control node only" {
			block = task
		}
		if task["name"] == "each AI's keys, copied into its own nova-secrets, 0600" {
			cp = task
		}
	}
	require.NotNil(t, block)
	require.NotNil(t, cp)
	assert.Equal(t, "inventory_hostname == ai_users_macos_keys_host", block["when"])
	assert.Equal(t, true, cp["no_log"])
	assert.Equal(t, false, cp["diff"])
	args := cp["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, true, args["remote_src"])
	assert.Equal(t, "0600", args["mode"])
	for _, task := range tasks {
		for _, m := range []string{"ansible.builtin.command", "ansible.builtin.shell", "ansible.builtin.file"} {
			if a, ok := task[m].(map[string]any); ok {
				assert.NotEqual(t, "absent", a["state"], "%s: the login's keys stay; Nexus removes them", task["name"])
			}
		}
	}
}

// no password, no AuthenticationAuthority (so no login, no secure token, no keychain), hidden, and the shared
// group's members are exactly the AIs and the login
func TestAIUsersMacosScriptShape(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(aiUsersMacosRole + "/files/ai-users.sh")
	require.NoError(t, err)
	s := string(b)
	for _, want := range []string{
		`set_attr "/Users/$n" Password '*'`,
		`set_attr "/Users/$n" IsHidden 1`,
		`dscl . -delete "/Users/$n" AuthenticationAuthority`,
		`set_attr "/Users/$n" PrimaryGroupID "$id"`,
		`"$id:$id 700"`,
		`dseditgroup -o edit -d "$m" -t user "$group"`,
		"dsAttrTypeNative:",
		`$((0$lm & 027))`,
		`chmod g-w,o-rwx "$lh"`,
	} {
		assert.Contains(t, s, want)
	}
	for _, never := range []string{"sysadminctl", "-addUser", "passwd", "admin\" ", "staff", "chmod -N", "chmod -a", "createhomedir", "-secureToken"} {
		assert.NotContains(t, s, never)
	}
	assert.True(t, strings.HasPrefix(s, "#!/bin/sh\n"))
}
