package main

import (
	"fmt"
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
			if a, ok := task[m].(map[string]any); ok && a["path"] != "/etc/sudoers.d/nexus-ai" {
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

// sshd forwards an agent only to the AIs (and rowan), never to the login; the drop-in is read first, checked by sshd
// before it is installed, and taken away again when sshd -T does not show exactly that
func TestAIUsersMacosAgentForwardingOnlyForTheAIs(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(aiUsersMacosRole + "/templates/sshd-agent-forwarding.conf.j2")
	require.NoError(t, err)
	var rules []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rules = append(rules, l)
		}
	}
	assert.Equal(t, []string{
		"AllowAgentForwarding no",
		"Match User {{ ai_users_macos_forward_users | join(',') }}",
		"AllowAgentForwarding yes",
	}, rules)
	d, err := os.ReadFile(aiUsersMacosRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "ai_users_macos_sshd_dropin: /etc/ssh/sshd_config.d/00-")
	assert.Contains(t, string(d), `ai_users_macos_forward_users: "{{ ['rowan'] + (ai_users_macos_users | map(attribute='name') | list) }}"`)
	tasks := aiUsersMacosTasks(t)
	var write, rescue map[string]any
	for _, task := range tasks {
		if task["name"] == "agent forwarding for the AIs only, a drop-in read before every other" {
			write = task
		}
		if task["name"] == "sshd reads it, and forwards an agent for the AIs and not for the login" {
			rescue = task
		}
	}
	require.NotNil(t, write)
	require.NotNil(t, rescue)
	assert.Equal(t, "/usr/sbin/sshd -t -f %s", write["ansible.builtin.template"].(map[string]any)["validate"])
	r := mapsOf(t, rescue["rescue"])
	require.NotEmpty(t, r)
	assert.Equal(t, "absent", r[0]["ansible.builtin.file"].(map[string]any)["state"], "a drop-in sshd -T rejects is taken away")
}

// an AI's ssh config: its own name and agent forwarding to fleet names only, nothing forwarded anywhere else, then
// ssh-names' own file for the addresses and host keys; its key comes from ai-logins' nova_ai_logins, never the env
func TestAIUsersMacosSSHConfig(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(aiUsersMacosRole + "/templates/ssh-config.j2")
	require.NoError(t, err)
	s := string(b)
	host := strings.Index(s, "\nHost {{")
	star := strings.Index(s, "\nHost *\n")
	inc := strings.Index(s, "\nInclude ~/.ssh/config.d/nova-fleet")
	require.True(t, host >= 0 && star > host && inc > star, "fleet names, then every other host, then ssh-names' file")
	assert.Contains(t, s[host:star], "User {{ item.name }}")
	assert.Contains(t, s[host:star], "ForwardAgent yes")
	assert.Contains(t, s[star:inc], "ForwardAgent no")
	assert.Contains(t, s, "\nMatch all\nInclude", "the Include is in no Host block")
	m, err := os.ReadFile(aiUsersMacosRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(m), "nova_ai_logins")
	assert.Contains(t, string(m), "([ai_users_macos_key] if ai_users_macos_key is string else ai_users_macos_key)", "one key line or a list")
	assert.Contains(t, string(m), "reject('match', ai_users_macos_pub_pattern)", "every line post-quantum")
	assert.NotContains(t, string(m), "lookup('env'")
}

// aiUsersMacosNexusSudoers is the fleet's copy of `nexus-server ai-user sudoers` byte for byte: nexus's own test holds
// its sudoersText to the same text, so the two cannot drift apart unseen.
const aiUsersMacosNexusSudoers = `# nexus: the nexus server, running as {{ nexus_person }}, starts each AI's harness as that AI's own Unix user
# (docs/ai-users.md). One command per user, with its whole argv fixed: no shell, no other program, no
# environment passed through (env_reset, no SETENV), descriptors 3 and 4 kept (closefrom_override, for
# ` + "`sudo -C 5`" + `), no pseudo-terminal. Install as /etc/sudoers.d/nexus-ai, owner root, mode 0440, after
# ` + "`visudo -cf`" + ` passes. The fleet's template of ` + "`nexus-server ai-user sudoers`" + ` (src/server/ai_user.cpp
# sudoersText, which tests/server/ai_user_test.cpp holds this file to). nexus_runtime_root:
# /Users/Shared/nexus-<person> on macOS, /var/lib/nexus-<person> on Linux.
Cmnd_Alias NEXUS_AI_LAUNCH = {% for u in nexus_ai_users %}{{ nexus_runtime_root }}/bin/nexus server ai-launch {{ u }}{% if not loop.last %}, \
    {% endif %}{% endfor %}

Defaults!NEXUS_AI_LAUNCH env_reset, closefrom_override, !use_pty, !log_output, !lecture
{% for u in nexus_ai_users %}
{{ nexus_person }} ALL = ({{ u }}) NOPASSWD: {{ nexus_runtime_root }}/bin/nexus server ai-launch {{ u }}
{% endfor %}
`

// No AI gets root: the one sudo rule the play writes lets the person run one fixed command as each AI (never as root,
// never ALL); the AIs are some of the play's own users and the person is none of them; the file is checked
// by visudo before it is installed, root:wheel 0440, and a rollback removes it; the runtime root is the person's, so
// an AI runs the binary and never writes it; nothing in the role puts anyone in admin or wheel.
func TestAIUsersMacosNexusSudoersGivesNoAIRoot(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(aiUsersMacosRole + "/templates/nexus-ai.sudoers.j2")
	require.NoError(t, err)
	assert.Equal(t, aiUsersMacosNexusSudoers, string(b), "byte for byte the template nexus tests hold")
	var grants []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "NOPASSWD") {
			grants = append(grants, l)
		}
	}
	assert.Equal(t, []string{"{{ nexus_person }} ALL = ({{ u }}) NOPASSWD: {{ nexus_runtime_root }}/bin/nexus server ai-launch {{ u }}"},
		grants, "one grant: the person runs one fixed command as each AI")
	assert.NotContains(t, string(b), "(root)")
	assert.NotContains(t, string(b), "(ALL)")

	d, err := os.ReadFile(aiUsersMacosRole + "/defaults/main.yml")
	require.NoError(t, err)
	for _, want := range []string{
		"nexus_ai_sudoers: true\n",
		"nexus_ai_sudoers_state: present\n",
		`nexus_person: "{{ ansible_user }}"`,
		`nexus_runtime_root: "/Users/Shared/nexus-{{ nexus_person }}"`,
		`nexus_ai_users: "{{ ai_users_macos_users | map(attribute='name') | list }}"`,
	} {
		assert.Contains(t, string(d), want)
	}

	m, err := os.ReadFile(aiUsersMacosRole + "/tasks/main.yml")
	require.NoError(t, err)
	for _, want := range []string{
		"nexus_person not in (ai_users_macos_users | map(attribute='name') | list)",
		"nexus_person is match('^[a-z_][a-z0-9_-]{0,31}$') and nexus_person != 'root'",
		"nexus_ai_users | difference(ai_users_macos_users | map(attribute='name') | list) | length == 0",
	} {
		assert.Contains(t, string(m), want, "refused in the shape check, before any write")
	}
	for _, never := range []string{"ansible.builtin.user", "ansible.builtin.group", "community.general.sudoers", "-a \"$m\" -t user admin"} {
		assert.NotContains(t, string(m), never)
	}

	tasks := aiUsersMacosTasks(t)
	byName := map[string]map[string]any{}
	for _, task := range tasks {
		byName[asText(task["name"])] = task
	}
	write := byName["the Nexus launch-as-user rule, read by visudo before it is installed"]
	require.NotNil(t, write)
	w := write["ansible.builtin.template"].(map[string]any)
	assert.Equal(t, "/etc/sudoers.d/nexus-ai", w["dest"])
	assert.Equal(t, "root", w["owner"])
	assert.Equal(t, "wheel", w["group"])
	assert.Equal(t, "0440", w["mode"])
	assert.Equal(t, "/usr/sbin/visudo -cf %s", w["validate"])
	assert.Equal(t, "nexus_ai_sudoers and nexus_ai_sudoers_state == 'present'", write["when"])
	remove := byName["the Nexus launch-as-user rule, removed (the rollback)"]
	require.NotNil(t, remove)
	assert.Equal(t, map[string]any{"path": "/etc/sudoers.d/nexus-ai", "state": "absent"}, remove["ansible.builtin.file"])
	assert.Equal(t, "nexus_ai_sudoers and nexus_ai_sudoers_state == 'absent'", remove["when"])
	root := byName["the Nexus runtime root and its bin, the person's, group nexus-ai, 0750"]
	require.NotNil(t, root)
	r := root["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "{{ nexus_person }}", r["owner"])
	assert.Equal(t, "{{ ai_users_macos_gid }}", r["group"])
	assert.Equal(t, "0750", r["mode"])
	assert.Equal(t, []any{"{{ nexus_runtime_root }}", "{{ nexus_runtime_root }}/bin"}, root["loop"])
	// /Users/Shared is everyone's to write: a link or an AI's directory planted at the root is never followed, and
	// refused before anything is written.
	assert.Equal(t, false, r["follow"], "the write follows no link")
	before := byName["the Nexus runtime root and its bin, as they are (never following a link)"]
	require.NotNil(t, before)
	assert.Equal(t, false, before["ansible.builtin.stat"].(map[string]any)["follow"])
	refuse := byName["the Nexus runtime root and its bin are absent, or real directories of the person's or root's"]
	require.NotNil(t, refuse)
	assert.Contains(t, fmt.Sprint(refuse["ansible.builtin.assert"].(map[string]any)["that"]),
		"not item.stat.exists or (item.stat.isdir and not item.stat.islnk and item.stat.pw_name in [nexus_person, 'root'])")
	held := byName["what a runtime root found there holds (never following a link)"]
	require.NotNil(t, held)
	assert.Equal(t, false, held["ansible.builtin.find"].(map[string]any)["follow"])
	foreign := byName["a runtime root found there holds nothing of anyone else's"]
	require.NotNil(t, foreign)
	after := byName["the Nexus runtime root and its bin, as written (never following a link)"]
	require.NotNil(t, after)
	assert.Equal(t, false, after["ansible.builtin.stat"].(map[string]any)["follow"])
	written := byName["the Nexus runtime root and its bin are real directories of the person's, 0750"]
	require.NotNil(t, written)
	assert.Contains(t, string(m), "\"'..' not in nexus_runtime_root.split('/')", "a root with '..' is refused in the shape check")
	at := map[string]int{}
	for i, task := range tasks {
		at[asText(task["name"])] = i
	}
	order := []string{asText(before["name"]), asText(refuse["name"]), asText(held["name"]), asText(foreign["name"]),
		asText(root["name"]), asText(after["name"]), asText(written["name"]), asText(write["name"])}
	for i := 1; i < len(order); i++ {
		assert.Less(t, at[order[i-1]], at[order[i]], "%s before %s", order[i-1], order[i])
	}

	apply := -1
	for i, task := range tasks {
		if task["name"] == "the users, their groups, their homes and the shared group" {
			apply = i
		}
		if task["name"] == write["name"] || task["name"] == root["name"] {
			assert.Greater(t, i, apply, "%s: after the AI users and nexus-ai exist", task["name"])
		}
	}
}
