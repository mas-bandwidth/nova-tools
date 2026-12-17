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

// The cache server's address: the play's cache tasks against a synthetic enrolled configuration. A file with no cache
// section gets one appended and keeps every other byte; a second run changes nothing; a cache section on another
// address is set to loopback, its other keys kept; false turns the cache off. The token is never printed.
func TestFunctionalForgejoRunnerCache(t *testing.T) {
	t.Parallel()
	const install = forgejoRole + "/tasks/install.yml"
	const token = "f00dfeed0123456789abcdef0123456789abcdef"
	dir := t.TempDir()
	conf := filepath.Join(dir, "team.yml")
	enrolled := "log:\n  level: info\nrunner:\n  capacity: 1\n  labels:\n    - self-hosted:host\nserver:\n  connections:\n" +
		"    team:\n      url: https://forge.example/\n      uuid: 61383136-3764-6434-3232-373839313336\n      token: " + token + "\n"
	var tasks []map[string]any
	for _, name := range []string{"Read the enrolled", "The enrolled configuration was", "The cache settings", "Require a configuration",
		"The cache section wanted", "Set the cache server", "The cache setting was", "Report the cache"} {
		task := roleTask(t, install, name)
		delete(task, "become")
		if c, ok := task["ansible.builtin.copy"].(map[string]any); ok {
			delete(c, "owner")
			delete(c, "group")
		}
		tasks = append(tasks, task)
	}
	defaults, err := os.ReadFile(forgejoRole + "/defaults/main.yml")
	require.NoError(t, err)
	vars := map[string]any{}
	require.NoError(t, yaml.Unmarshal(defaults, &vars))
	vars["fj_unit"] = "nova-forgejo-team"
	vars["fj_config"] = conf
	vars["fj_enrollment"] = map[string]any{"stat": map[string]any{"mode": "0600"}}
	play := []map[string]any{{"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars, "tasks": tasks}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	file := filepath.Join(dir, "cache.yml")
	require.NoError(t, os.WriteFile(file, b, 0o600))
	runPlay := func(ok bool, extra ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		args := []string{"-i", "one,", "--diff"}
		for _, v := range extra {
			if v == "--check" {
				args = append(args, v)
				continue
			}
			args = append(args, "-e", v)
		}
		cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, file)...)
		cmd.Env = append(os.Environ(), "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_NOCOLOR=1")
		out, err := cmd.CombinedOutput()
		require.NotContains(t, string(out), token, "the registration's token must never be printed")
		if ok {
			require.NoError(t, err, string(out))
		} else {
			require.Error(t, err, string(out))
		}
		return string(out)
	}
	run := func(extra ...string) string { return runPlay(true, extra...) }
	read := func() (string, map[string]any) {
		t.Helper()
		b, err := os.ReadFile(conf)
		require.NoError(t, err)
		info, err := os.Stat(conf)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		doc := map[string]any{}
		require.NoError(t, yaml.Unmarshal(b, &doc), string(b))
		return string(b), doc
	}
	require.NoError(t, os.WriteFile(conf, []byte(enrolled), 0o600))
	out := run("--check")
	require.Contains(t, out, "was enabled=default host=any now enabled=True host=127.0.0.1 (check: would set)")
	text, _ := read()
	require.Equal(t, enrolled, text, "check mode writes nothing")
	out = run()
	require.Contains(t, out, "host=127.0.0.1 set")
	text, doc := read()
	require.True(t, strings.HasPrefix(text, enrolled), "the enrolled bytes are kept as they were:\n%s", text)
	require.Equal(t, map[string]any{"enabled": true, "host": "127.0.0.1"}, doc["cache"])
	require.Contains(t, run(), "changed=0")

	require.NoError(t, os.WriteFile(conf, []byte(enrolled+"cache:\n  enabled: true\n  host: 0.0.0.0\n  dir: /var/cache/act\n"), 0o600))
	require.Contains(t, run(), "was enabled=True host=0.0.0.0 now enabled=True host=127.0.0.1 set")
	_, doc = read()
	require.Equal(t, map[string]any{"enabled": true, "host": "127.0.0.1", "dir": "/var/cache/act"}, doc["cache"])
	require.Equal(t, token, doc["server"].(map[string]any)["connections"].(map[string]any)["team"].(map[string]any)["token"])
	require.Contains(t, run(), "changed=0")

	require.Contains(t, run(`{"forgejo_runner_cache_enabled":false}`), "now enabled=False host=127.0.0.1 set")
	_, doc = read()
	require.Equal(t, false, doc["cache"].(map[string]any)["enabled"])

	require.NoError(t, os.WriteFile(conf, []byte(enrolled+"cache:\n  # host: \"\"\n"), 0o600))
	require.Contains(t, run(), "was enabled=default host=any now enabled=True host=127.0.0.1 set")
	_, doc = read()
	require.Equal(t, map[string]any{"enabled": true, "host": "127.0.0.1"}, doc["cache"])
	require.Contains(t, run(), "changed=0")

	for _, suffix := range []string{"cache: false\n", "cache: []\n", "cache: \"\"\n", "cache: 0\n"} {
		bad := enrolled + suffix
		require.NoError(t, os.WriteFile(conf, []byte(bad), 0o600))
		require.Contains(t, runPlay(false), "not a runner configuration this play can read (a mapping, cache a mapping); nothing was changed", suffix)
		text, _ = read()
		require.Equal(t, bad, text, "refused non-mapping cache section must not be overwritten: %s", suffix)
	}
}
