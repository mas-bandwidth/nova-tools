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
	defaults, err := os.ReadFile(forgejoRole + "/defaults/main.yml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(defaults, &vars))
	vars["forgejo_runner_version"] = "13.0.0"
	vars["test_uid"] = "1001"
	vars["fj_account"] = map[string]any{"ansible_facts": map[string]any{
		"getent_passwd": map[string]any{"nova-forgejo-team": []string{"x", "{{ test_uid }}", "1001"}},
	}}
	vars["fj_local"] = map[string]any{"stat": map[string]any{
		"exists": true, "isreg": true, "uid": 0, "mode": "0755", "checksum": strings.Repeat("a", 64),
	}}
	vars["forgejo_runner_sha256"] = strings.Repeat("a", 64)
	vars["fj_enrollment"] = map[string]any{"stat": map[string]any{
		"exists": true, "isreg": true, "uid": 0, "mode": "{{ test_mode }}", "size": 1,
	}}
	play := []map[string]any{{
		"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars,
		"tasks": []map[string]any{
			roleTask(t, main, "Select a single"), roleTask(t, main, "Accept only"),
			roleTask(t, install, "Require an administrator"), roleTask(t, install, "Require an existing"),
			roleTask(t, install, "Verify the local"), render,
		},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	file := filepath.Join(dir, "render.yml")
	require.NoError(t, os.WriteFile(file, b, 0o600))
	run := func(hosts, alias, mode string, ok bool, extra ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		args := []string{"-i", hosts, "-e", "forgejo_runner_instance=" + alias, "-e", "test_mode=" + mode}
		for _, v := range extra {
			args = append(args, "-e", v)
		}
		cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, file)...)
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
	require.NotContains(t, string(unit), "PER_COMMIT_LIMIT")
	require.NotContains(t, string(unit), "ExecStartPre=")
	const custom = `{"forgejo_runner_static_user":true,"forgejo_runner_preinstalled":true,"forgejo_runner_version":"13.0.0+nova.7","forgejo_runner_per_commit_seconds":120,"forgejo_runner_sdk_links":["tool-1","dl/tool.tgz"]}`
	for _, bad := range []string{`{"forgejo_runner_sdk_links":["dl/../x"]}`, `{"forgejo_runner_sdk_links":["bad;name"]}`} {
		require.Contains(t, run("one,", "team", "0600", false, bad), "Invalid SDK link")
	}
	require.Contains(t, run("one,", "team", "0600", false, `{"forgejo_runner_per_commit_seconds":120}`), "Select one Linux runner")
	require.Contains(t, run("one,", "team", "0600", false, custom, "forgejo_runner_sha256="+strings.Repeat("b", 64)), "pinned root-owned executable")
	require.Contains(t, run("one,", "team", "0600", false, custom, "test_uid=0"), "dedicated non-root account")
	run("one,", "team", "0600", true, custom)
	unit, err = os.ReadFile(dest)
	require.NoError(t, err)
	require.Contains(t, string(unit), "DynamicUser=no\n")
	require.Contains(t, string(unit), "Environment=FORGEJO_RUNNER_PER_COMMIT_LIMIT=120s\n")
	checkRunnerLinks(t, dir, string(unit))
}

// Exercise just the unprivileged setup commands against a disposable SDK.
func checkRunnerLinks(t *testing.T, dir, unit string) {
	t.Helper()
	shared := filepath.Join(dir, "shared")
	require.NoError(t, os.MkdirAll(filepath.Join(shared, "tool-1"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(shared, "dl"), 0o700))
	archive := filepath.Join(shared, "dl", "tool.tgz")
	start := func() error {
		t.Helper()
		for _, line := range strings.Split(unit, "\n") {
			if cmd, ok := strings.CutPrefix(line, "ExecStartPre="); ok {
				cmd = strings.ReplaceAll(cmd, "/opt/nova/sdk/", `"$PWD/shared/"`)
				c := exec.Command("/bin/sh", "-ec", cmd)
				c.Dir = dir
				if err := c.Run(); err != nil {
					return err
				}
			}
		}
		return nil
	}
	require.Error(t, start(), "a missing source archive must fail")
	require.NoError(t, os.WriteFile(archive, []byte("fixture"), 0o600))
	require.NoError(t, start())
	for _, name := range []string{"tool-1", "dl/tool.tgz"} {
		target, err := os.Readlink(filepath.Join(dir, "sdk", name))
		require.NoError(t, err)
		require.Equal(t, filepath.Join(shared, name), target)
	}
	link := filepath.Join(dir, "sdk", "tool-1")
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Mkdir(link, 0o700))
	require.NoError(t, start())
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.True(t, info.IsDir(), "preserve a locally warmed SDK")
}
