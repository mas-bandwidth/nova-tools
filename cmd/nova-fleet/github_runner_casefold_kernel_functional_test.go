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

// github_runner_casefold_kernel_functional_test.go runs main.yml's decision through ansible-core on localhost, with the
// kernel's answer given: a kernel without ext4 casefold empties github_runner_casefold_dir unless the scratch is
// required, and the role's default makes it required exactly when a runner of the host carries the casefold label
// (TestRunnerCasefoldKernelDefault is the structural half). Tag fleetplay: it needs ansible-playbook, on Linux (the decision reads the gathered system).

func renderCasefoldDir(t *testing.T, scopes []map[string]any, labels []string, kernel bool) (string, bool) {
	t.Helper()
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	off := runnerTask(t, roleTaskFile(t, "main.yml"), "a kernel without ext4 casefold gives the host no case-folding scratch (Linux)")
	dir := t.TempDir()
	play := []map[string]any{{
		"hosts": "all", "connection": "local", "gather_facts": true, "gather_subset": []string{"min"},
		"vars_files": []string{fleet + "/roles/github-runner/defaults/main.yml"},
		"tasks": []map[string]any{
			{"ansible.builtin.set_fact": map[string]any{"github_runner_casefold_kernel": map[string]any{"stat": map[string]any{"exists": kernel}}}},
			{"ansible.builtin.set_fact": off["ansible.builtin.set_fact"], "when": off["when"]},
			{"ansible.builtin.copy": map[string]any{
				"content": "{{ {'dir': github_runner_casefold_dir, 'required': github_runner_casefold_required | bool} | to_json }}",
				"dest":    dir + "/out.json"}},
		},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "render.yml"), b, 0o644))
	inv := "[runner]\nspace ansible_host=localhost\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hosts.ini"), []byte(inv), 0o644))
	home := filepath.Join(dir, "home")
	require.NoError(t, os.MkdirAll(home, 0o755))
	// the record's scopes as the inventory gives them; a one-url run's labels as nova-fleet gives them, with -e
	hv := map[string]any{"nova_runner_scopes": scopes}
	hb, err := yaml.Marshal(hv)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "host_vars"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "host_vars", "space.yml"), hb, 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := []string{"-i", filepath.Join(dir, "hosts.ini")}
	if labels != nil {
		ev, err := json.Marshal(map[string]any{"github_runner_labels": labels})
		require.NoError(t, err)
		args = append(args, "-e", string(ev))
	}
	cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, filepath.Join(dir, "render.yml"))...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+home, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	raw, err := os.ReadFile(filepath.Join(dir, "out.json"))
	require.NoError(t, err)
	var got struct {
		Dir      string `json:"dir"`
		Required bool   `json:"required"`
	}
	require.NoError(t, json.Unmarshal(raw, &got), string(raw))
	return got.Dir, got.Required
}

func TestFunctionalRunnerCasefoldKernelDefault(t *testing.T) {
	t.Parallel()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed to run the role's decision")
	plain := []map[string]any{{"url": "https://github.com/o", "count": 1, "labels": []string{"long"}}, {"url": "https://github.com/o/r", "count": 1}}
	labelled := []map[string]any{{"url": "https://github.com/o", "count": 1, "labels": []string{}}, {"url": "https://github.com/o/s", "count": 2, "labels": []string{"casefold", "schema"}}}

	d, req := renderCasefoldDir(t, plain, nil, false)
	assert.Equal(t, "", d, "no casefold kernel, not required: no scratch, no -e needed")
	assert.False(t, req)
	d, _ = renderCasefoldDir(t, plain, nil, true)
	assert.Equal(t, "/srv/casefold", d, "a casefold kernel keeps the default")
	d, req = renderCasefoldDir(t, labelled, nil, false)
	assert.Equal(t, "/srv/casefold", d, "a casefold-labelled host keeps it, so casefold.yml fails by name")
	assert.True(t, req)
	d, req = renderCasefoldDir(t, nil, []string{"casefold"}, false)
	assert.Equal(t, "/srv/casefold", d, "a one-url run with the casefold label is required too")
	assert.True(t, req)
}
