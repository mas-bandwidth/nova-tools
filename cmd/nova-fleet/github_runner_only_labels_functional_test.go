//go:build functional && fleetplay

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// github_runner_only_labels_functional_test.go renders scope.yml's label list through ansible-core's templar on
// localhost, in a host of the bench and runner groups: a record scope with only (`:=<label>`) has its labels alone, any
// other has fleet, the roles, os and arch beside them (TestRunnerScopeOnlyLabels is the structural half). Tag fleetplay:
// it needs ansible-playbook, which only CI's fleet job has; a missing tool fails it.

func renderRunnerLabels(t *testing.T, only bool) []string {
	t.Helper()
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	var task map[string]any
	for _, tk := range roleTaskFile(t, "scope.yml") {
		if tk["name"] == "the labels" {
			task = tk
		}
	}
	require.NotNil(t, task)
	expr := task["ansible.builtin.set_fact"].(map[string]any)["github_runner_label_list"].(string)
	dir := t.TempDir()
	play := []map[string]any{{
		"hosts": "all", "connection": "local", "gather_facts": false,
		"vars_files": []string{fleet + "/roles/github-runner/defaults/main.yml"},
		"tasks": []map[string]any{
			{"ansible.builtin.set_fact": map[string]any{"github_runner_label_list": expr}},
			{"ansible.builtin.copy": map[string]any{"content": "{{ github_runner_label_list | to_json }}", "dest": dir + "/labels.json"}},
		},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "render.yml"), b, 0o644))
	inv := "[bench]\nspace ansible_host=localhost\n[runner]\nspace\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hosts.ini"), []byte(inv), 0o644))
	home := filepath.Join(dir, "home")
	require.NoError(t, os.MkdirAll(home, 0o755))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// as record.yml's include vars: above the role's defaults
	vars, err := json.Marshal(map[string]any{
		"github_runner_os": "linux", "github_runner_arch": "x64", "github_runner_only": only,
		"github_runner_labels": []string{"rocketnet-quiet", "rocketnet-frame-budget"},
	})
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", filepath.Join(dir, "hosts.ini"), "-e", string(vars), filepath.Join(dir, "render.yml"))
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+home, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	raw, err := os.ReadFile(filepath.Join(dir, "labels.json"))
	require.NoError(t, err)
	var labels []string
	require.NoError(t, json.Unmarshal(raw, &labels), string(raw))
	return labels
}

func TestFunctionalRunnerOnlyLabelsRender(t *testing.T) {
	t.Parallel()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed to render the role's labels")
	assert.ElementsMatch(t, []string{"rocketnet-frame-budget", "rocketnet-quiet"}, renderRunnerLabels(t, true), "only: the scope's labels alone")
	assert.ElementsMatch(t, []string{"amd64", "bench", "fleet", "linux", "rocketnet-frame-budget", "rocketnet-quiet", "runner"},
		renderRunnerLabels(t, false), "every other scope: fleet, the roles, os and arch beside them")
}
