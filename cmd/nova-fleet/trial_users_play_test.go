package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// trial_users_play_test.go is the structural half of the trial-users play: the sudoers text grants the login one
// root-owned program as the trial users and nothing else, every refusal comes before the first write, the accounts are
// locked system users in their own group only, and removal is behind its flag. trial_users_functional_test.go renders
// the sudoers text through ansible-core and visudo.

const trialUsersRole = "roles/trial-users"

func trialUsersTasks(t *testing.T, file string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(trialUsersRole + "/tasks/" + file)
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	return flattenTasks(t, mapsOf(t, raw))
}

func trialUsersTask(t *testing.T, tasks []map[string]any, name string) map[string]any {
	t.Helper()
	for _, task := range tasks {
		if task["name"] == name {
			return task
		}
	}
	t.Fatalf("no task %q", name)
	return nil
}

func TestTrialUsersSudoersGrantsOnlyTheSandbox(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(trialUsersRole + "/templates/sudoers.j2")
	require.NoError(t, err)
	text := string(b)
	var rules []string
	for _, l := range strings.Split(text, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "{%") {
			rules = append(rules, l)
		}
	}
	assert.Equal(t, []string{
		"Runas_Alias NOVA_TRIAL_USERS = {{ trial_users_names | join(', ') }}",
		"Cmnd_Alias NOVA_TRIAL_SANDBOX = {{ trial_users_sandbox }}",
		"Defaults>NOVA_TRIAL_USERS env_reset, !setenv",
		`Defaults>NOVA_TRIAL_USERS env_keep = "{{ trial_users_env_keep | join(' ') }}"`,
		"Defaults>NOVA_TRIAL_USERS !env_keep",
		"{{ trial_users_login }} ALL = (NOVA_TRIAL_USERS) NOPASSWD: NOVA_TRIAL_SANDBOX",
	}, rules)
	for _, never := range []string{"SETENV", "(ALL", ":ALL", "*", "NOPASSWD: ALL"} {
		assert.NotContains(t, text, never)
	}
	for _, r := range rules {
		assert.False(t, strings.HasPrefix(r, "%"), "no group is granted anything: %s", r)
	}
}

// sudo skips a file of /etc/sudoers.d whose name holds a dot or ends in ~, and the rule must name one fixed program.
func TestTrialUsersDefaults(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(trialUsersRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	sudoers := asText(d["trial_users_sudoers"])
	assert.Regexp(t, regexp.MustCompile(`^/etc/sudoers\.d/[A-Za-z0-9_-]+$`), sudoers)
	assert.Equal(t, "{{ nova_shared_dir }}/bin/nova-sandbox", d["trial_users_sandbox"], "root's copy, not the login's")
	assert.Equal(t, false, d["trial_users_remove"])
	assert.Equal(t, "/usr/sbin/nologin", d["trial_users_shell"])
	assert.Equal(t, []any{}, d["trial_users_env_keep"])
	assert.Contains(t, d["trial_users_private"], "{{ nova_home }}")
}

func TestTrialUsersRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	firstWrite := -1
	for i, task := range tasks {
		for _, m := range []string{"ansible.builtin.group", "ansible.builtin.user", "ansible.builtin.file", "ansible.builtin.template", "ansible.builtin.copy", "ansible.builtin.include_tasks"} {
			if task[m] != nil && !strings.Contains(asText(task[m]), "remove.yml") && firstWrite < 0 {
				firstWrite = i
			}
		}
	}
	require.GreaterOrEqual(t, firstWrite, 0)
	for _, name := range []string{"the names the run writes are plain names", "the slots are a number from 1 to 1024",
		"an account that holds a name is a trial user already", "the shell is there", "no private path is open to other logins"} {
		for i, task := range tasks {
			if task["name"] == name {
				assert.Less(t, i, firstWrite, "%q comes after a write", name)
			}
		}
	}
	// the one refusal after a write: the pinned binary, checked once shared.yml has made it, before any account
	shared, pinned, group := -1, -1, -1
	for i, task := range tasks {
		switch task["name"] {
		case "root's copy of the tools, nova-sandbox among them (shared.yml)":
			shared = i
		case "the pinned nova-sandbox is root's and only root's to write":
			pinned = i
		case "each trial user's group":
			group = i
		}
	}
	assert.True(t, shared == firstWrite && shared < pinned && pinned < group, "shared %d, pinned %d, group %d", shared, pinned, group)
}

func TestTrialUsersAccountsAreLockedAndAlone(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	user := trialUsersTask(t, tasks, "each trial user (a system user, password locked, no shell, its own group only)")["ansible.builtin.user"].(map[string]any)
	assert.Equal(t, true, user["system"])
	assert.Equal(t, true, user["password_lock"])
	assert.Equal(t, false, user["create_home"], "no skeleton copied in")
	assert.Equal(t, "", user["groups"])
	assert.Equal(t, false, user["append"])
	assert.Equal(t, "{{ item }}", user["group"])
	assert.Equal(t, "{{ trial_users_shell }}", user["shell"])
	assert.NotContains(t, user, "password")

	own := trialUsersTask(t, tasks, "each home and scratch directory, the user's own (0700)")["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "0700", own["mode"])
	assert.Equal(t, "{{ item.1 }}", own["owner"])
	handoff := trialUsersTask(t, tasks, "each handoff directory, the login's with group trialK (2770)")["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "02770", handoff["mode"])
	assert.Equal(t, "{{ trial_users_login }}", handoff["owner"])
	assert.Equal(t, "{{ item.1 }}", handoff["group"])

	sudoers := trialUsersTask(t, tasks, "the sudoers drop-in")["ansible.builtin.template"].(map[string]any)
	assert.Equal(t, "0440", sudoers["mode"])
	assert.Equal(t, "root", sudoers["owner"])
	assert.Equal(t, "/usr/sbin/visudo -c -f %s", sudoers["validate"])
	check := trialUsersTask(t, tasks, "the sudoers drop-in passes visudo (a read, under --check too)")
	assert.Equal(t, false, check["check_mode"], "visudo reads the text under --check as well")

	reach := asText(trialUsersTask(t, tasks, "what each trial user can reach, as it (a read)")["ansible.builtin.shell"])
	for _, want := range []string{`runuser -u "$u" -- test -r "$p"`, `sudo -n -l -U "$u"`, `id -nG "$u"`} {
		assert.Contains(t, reach, want)
	}
	receipt := trialUsersTask(t, tasks, "the receipt")["ansible.builtin.debug"].(map[string]any)
	assert.Contains(t, receipt["msg"], "TRIAL-USERS host={{ inventory_hostname }} slots={{ trial_users_n }}")
}

// Removal runs only under trial_users_remove, refuses while a trial user runs anything, and takes the rule away before
// the accounts.
func TestTrialUsersRemovalIsBehindItsFlag(t *testing.T) {
	t.Parallel()
	main := trialUsersTasks(t, "main.yml")
	removal := trialUsersTask(t, main, "removal (trial_users_remove)")
	assert.Equal(t, "trial_users_remove | bool", removal["when"])

	tasks := trialUsersTasks(t, "remove.yml")
	order := map[string]int{}
	for i, task := range tasks {
		order[asText(task["name"])] = i
	}
	assert.Less(t, order["no trial user runs anything"], order["the sudoers drop-in is gone"])
	assert.Less(t, order["the sudoers drop-in is gone"], order["each trial user is gone"])
	assert.Less(t, order["each trial user is gone"], order["their homes, scratch and handoff directories are gone"])
	found := asText(trialUsersTask(t, tasks, "the trial users on the machine, and their processes (a read)")["ansible.builtin.shell"])
	assert.Contains(t, found, "$3 < 1000 && index($6, r) == 1", "only system accounts whose home is the play's")
}

func TestTrialUsersPlayIsLinuxBenchesOnly(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("trial-users.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	require.Len(t, plays, 1)
	assert.Equal(t, "bench", plays[0]["hosts"])
	first := tasksOf(t, plays[0])[0]
	assert.Equal(t, "end_host", first["ansible.builtin.meta"])
	assert.Equal(t, "(nova_os | default('linux')) != 'linux'", first["when"])
	m, err := os.ReadFile(trialUsersRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(m), "'microsoft' in (ansible_facts['kernel'] | lower)", "WSL is skipped: its interop gives any login root")
}
