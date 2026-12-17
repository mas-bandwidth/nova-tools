//go:build functional && fleetplay

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Render the real service with synthetic metadata. Never become root, start a
// service, download a binary or use a registration in CI.
func TestFunctionalForgejoRunner(t *testing.T) {
	t.Parallel()
	const main = forgejoRole + "/tasks/main.yml"
	const install = forgejoRole + "/tasks/install.yml"
	dir := t.TempDir()
	src, err := filepath.Abs(forgejoRole + "/templates/runner.service.j2")
	require.NoError(t, err)
	dest := filepath.Join(dir, "unit")
	render := roleTask(t, install, "Install the isolated")
	delete(render, "become")
	args := render["ansible.builtin.template"].(map[string]any)
	args["src"], args["dest"] = src, dest
	delete(args, "owner")
	delete(args, "group")
	vars := roleTask(t, main, "Install and start")["vars"].(map[string]any)
	vars["forgejo_runner_version"] = "13.0.0"
	vars["forgejo_runner_sha256"] = strings.Repeat("a", 64)
	vars["fj_enrollment"] = map[string]any{"stat": map[string]any{
		"exists": true, "isreg": true, "uid": 0, "mode": "{{ test_mode }}", "size": 1,
	}}
	play := []map[string]any{{
		"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars,
		"tasks": []map[string]any{
			roleTask(t, main, "Select a single"), roleTask(t, install, "Require an administrator"), render,
		},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	file := filepath.Join(dir, "render.yml")
	require.NoError(t, os.WriteFile(file, b, 0o600))
	run := func(hosts, alias, mode string, ok bool) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", hosts, "-e", "forgejo_runner_instance="+alias, "-e", "test_mode="+mode, file)
		cmd.Env = append(os.Environ(), "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_NOCOLOR=1")
		out, err := cmd.CombinedOutput()
		if ok {
			require.NoError(t, err, string(out))
		} else {
			require.Error(t, err, string(out))
		}
		return string(out)
	}
	require.Contains(t, run("one,two,", "team", "0600", false), "Select one Linux runner")
	require.Contains(t, run("one,", "../other", "0600", false), "Select one Linux runner")
	require.Contains(t, run("one,", "team", "0644", false), "private root-owned file")
	_, err = os.Stat(dest)
	require.ErrorIs(t, err, os.ErrNotExist)
	run("one,", "team", "0600", true)
	unit, err := os.ReadFile(dest)
	require.NoError(t, err)
	for _, line := range []string{"DynamicUser=yes", "User=nova-forgejo-team", "StateDirectory=nova-forgejo-team",
		"LoadCredential=runner.yml:/etc/forgejo-runner/team.yml", "ExecStart=/usr/local/bin/nova-forgejo-team daemon -c %d/runner.yml"} {
		require.Contains(t, string(unit), line+"\n")
	}
	require.Contains(t, run("one,", "team", "0600", true), "changed=0")
}
