package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// github_runner_macos_become_test.go: on a Mac, a become task starts in / (mini-m5, 2026-12-12). The ssh login's cwd
// is the fleet login's home (0750), which the runner login cannot read, and pipelined Python takes the cwd as
// sys.path[0]. Never sudo -i: it runs the runner login's login shell, which sources dot files its jobs may write, and
// re-escapes the command, so a newline in an environment value is lost.

func TestMacBecomeStartsInRoot(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	assert.Equal(t, "{{ 'cd / && sudo' if (ansible_facts['system'] | default('')) == 'Darwin' else 'sudo' }}", asText(d["ansible_become_exe"]))
	_, flags := d["ansible_become_flags"]
	assert.False(t, flags, "Ansible's own sudo flags: no -i")
	pgb, err := os.ReadFile("roles/postgres/defaults/main.yml")
	require.NoError(t, err)
	var pg map[string]any
	require.NoError(t, yaml.Unmarshal(pgb, &pg))
	assert.Equal(t, d["ansible_become_exe"], pg["ansible_become_exe"], "the postgres role's Darwin become (pgd_owner) starts in / too")
}

func TestRunnerRoleNeverBecomesWithALoginShell(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("roles/github-runner/*/*.yml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "become_flags") || strings.Contains(line, "become_method") {
				assert.NotRegexp(t, `(^|[\s'"])-(i|-login)\b`, line, "%s: %s", f, line)
			}
		}
	}
	// a task that becomes the runner login carries no newline-joined environment value (a login shell would join it)
	for _, f := range []string{"macos-login.yml", "unix-login.yml", "unix-runner.yml", "unix.yml", "record.yml"} {
		for _, task := range roleTaskFile(t, f) {
			if asText(task["become_user"]) != "{{ github_runner_user }}" {
				continue
			}
			env, _ := task["environment"].(map[string]any)
			for k, v := range env {
				assert.NotContains(t, asText(v), "join('\n')", "%s %q: %s", f, asText(task["name"]), k)
			}
		}
	}
}
