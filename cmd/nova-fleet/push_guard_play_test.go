package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// push_guard_play_test.go is the structural half of the push-guard play: every refusal comes before the first write,
// the pre-push hook runs the guard before the repository's own hook and stops on its refusal, and no hook whose
// presence changes git's behaviour is chained. guard_functional_test.go runs the role through ansible-core and git.

const pushGuardRole = "roles/push-guard"

func TestPushGuardRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(pushGuardRole + "/tasks/main.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	lastCheck, firstWrite := -1, -1
	for i, task := range flattenTasks(t, mapsOf(t, raw)) {
		if task["ansible.builtin.fail"] != nil || task["ansible.builtin.assert"] != nil || task["ansible.builtin.meta"] != nil {
			lastCheck = i
		}
		write := task["ansible.builtin.file"] != nil || task["ansible.builtin.template"] != nil || task["ansible.builtin.copy"] != nil
		if c, ok := task["ansible.builtin.command"].(map[string]any); ok && !slices.Contains(asList(c["argv"]), "--get") && !slices.Contains(asList(c["argv"]), "help") {
			write = true
		}
		if write && firstWrite < 0 {
			firstWrite = i
		}
	}
	require.GreaterOrEqual(t, firstWrite, 0)
	assert.Less(t, lastCheck, firstWrite, "a refusal comes after a write")
}

func asList(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			out = append(out, asText(x))
		}
	}
	return out
}

func TestPushGuardHookRunsTheGuardFirst(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(pushGuardRole + "/templates/pre-push.j2")
	require.NoError(t, err)
	text := string(b)
	guard := strings.Index(text, "commit-guard --rules {{ nova_push_guard_rules | quote }} --pre-push \"$@\" < \"$updates\" || exit\n")
	own := strings.Index(text, `own="$(git rev-parse --git-common-dir)/hooks/pre-push"`)
	require.GreaterOrEqual(t, guard, 0, text)
	assert.Greater(t, own, guard, "the repository's own pre-push runs after the guard")
	assert.Contains(t, text, "{{ (nova_bin_dir ~ '/nova-fleet') | quote }}", "the hook runs the installed nova-fleet by path")
	assert.Equal(t, 2, strings.Count(text, `< "$updates"`), "both hooks read git's lines")
	assert.Contains(t, text, "trap 'rm -f \"$updates\"' EXIT")

	d, err := os.ReadFile(pushGuardRole + "/defaults/main.yml")
	require.NoError(t, err)
	var defaults struct {
		Chain []string `yaml:"nova_push_guard_chain"`
	}
	require.NoError(t, yaml.Unmarshal(d, &defaults))
	assert.Contains(t, defaults.Chain, "pre-commit")
	for _, never := range []string{"pre-push", "push-to-checkout", "proc-receive"} {
		assert.NotContains(t, defaults.Chain, never)
	}
}

// Under nova_push_guard_root every file, directory and the system configuration the role writes is written with
// become and is root's; only the login's own global core.hooksPath and the removal of a login-owned install are not.
func TestPushGuardRootOwnsWhatItWrites(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(pushGuardRole + "/tasks/main.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	written := 0
	for _, task := range flattenTasks(t, mapsOf(t, raw)) {
		for _, mod := range []string{"ansible.builtin.file", "ansible.builtin.template", "ansible.builtin.copy"} {
			args, ok := task[mod].(map[string]any)
			if !ok || args["state"] == "absent" {
				continue
			}
			written++
			assert.Equal(t, "{{ nova_push_guard_root | bool }}", task["become"], asText(task["name"]))
			assert.Equal(t, "{{ 'root' if nova_push_guard_root | bool else omit }}", args["owner"], asText(task["name"]))
			assert.Equal(t, "{{ '0' if nova_push_guard_root | bool else omit }}", args["group"], asText(task["name"]))
		}
		if c, ok := task["ansible.builtin.command"].(map[string]any); ok && slices.Contains(asList(c["argv"]), "--system") && !slices.Contains(asList(c["argv"]), "--get") {
			written++
			assert.Equal(t, true, task["become"], "the system configuration is root's to write")
		}
	}
	assert.Equal(t, 6, written, "the directories, rules, pre-push, chain, dispatcher and system configuration")
	d, err := os.ReadFile(pushGuardRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\nnova_push_guard_root: true\n", "root is the default")
}
