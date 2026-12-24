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
// the pre-push hook runs the guard alone, no hook names a repository's own .git/hooks, and no hook whose presence
// changes git's behaviour may hold a gate. guard_functional_test.go runs the role through ansible-core and git.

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

func TestPushGuardHookRunsTheGuardAlone(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(pushGuardRole + "/templates/pre-push.j2")
	require.NoError(t, err)
	text := string(b)
	assert.Contains(t, text, "exec {{ (nova_bin_dir ~ '/nova-fleet') | quote }} commit-guard --rules {{ nova_push_guard_rules | quote }} --pre-push \"$@\"\n",
		"the hook runs the installed nova-fleet by path, and nothing after it")
	assert.True(t, strings.HasSuffix(text, "--pre-push \"$@\"\n"), "nothing runs after the guard")

	d, err := os.ReadFile(pushGuardRole + "/defaults/main.yml")
	require.NoError(t, err)
	var defaults struct {
		Names []string `yaml:"nova_push_guard_hook_names"`
		Gates []any    `yaml:"nova_push_guard_gates"`
		Chain []string `yaml:"nova_push_guard_chain"`
	}
	require.NoError(t, yaml.Unmarshal(d, &defaults))
	assert.Contains(t, defaults.Names, "pre-commit")
	for _, never := range []string{"pre-push", "push-to-checkout", "proc-receive"} {
		assert.NotContains(t, defaults.Names, never)
	}
	assert.Empty(t, defaults.Gates, "no gate by default")
	assert.Nil(t, defaults.Chain, "nova_push_guard_chain is gone")
}

// No file of the role runs a hook of the repository's own: nothing names .git/hooks or the git common dir's hooks, the
// chaining hook is gone, and the gate hook runs only a copy under gates/ after checking its sha256.
func TestPushGuardRunsNoRepositoryHook(t *testing.T) {
	t.Parallel()
	_, err := os.Stat(pushGuardRole + "/files/chain")
	assert.True(t, os.IsNotExist(err), "files/chain still ships")
	for _, f := range []string{"/files/gate", "/templates/pre-push.j2", "/tasks/main.yml"} {
		b, err := os.ReadFile(pushGuardRole + f)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "--git-common-dir", f)
		assert.NotContains(t, string(b), "--git-dir", f)
		assert.NotContains(t, string(b), "/hooks/", f)
	}
	b, err := os.ReadFile(pushGuardRole + "/files/gate")
	require.NoError(t, err)
	gate := string(b)
	check, run := strings.Index(gate, `if [ "$got" != "$sum" ]; then`), strings.Index(gate, `exec "$gate" "$@"`)
	require.GreaterOrEqual(t, check, 0, gate)
	assert.Greater(t, run, check, "the gate runs only after its sha256 is checked")
	assert.Contains(t, gate, `gate="$here/gates/$sum"`)

	tasks, err := os.ReadFile(pushGuardRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(tasks), "src: chain")
	assert.Contains(t, string(tasks), "checksum_algorithm: sha256")
	assert.Contains(t, string(tasks), "GATE-PIN")
}
