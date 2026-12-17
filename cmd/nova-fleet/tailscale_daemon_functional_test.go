//go:build functional

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The tailscale role drives a Mac running the open-source tailscaled (Homebrew's formula, as root) as it drives Linux:
// the CLI beside the daemon, sudo, Tailscale SSH served, and no app installed over it. The role's own set_fact is
// rendered through ansible-core's templar for each platform and daemon.
func TestTailscaleRoleDrivesTheOpenSourceDaemonOnAMac(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	file := "roles/tailscale/tasks/main.yml"
	facts := roleTask(t, file, "the daemon this play drives")["ansible.builtin.set_fact"]
	require.NotNil(t, facts)
	assert.Contains(t, asText(roleTask(t, file, "install (macOS")["when"]), "not ts_root_daemon", "the app is never installed over the open-source daemon")
	assert.Contains(t, asText(roleTask(t, file, "tailscale set (hostname, ssh)")["become"]), "ts_root_daemon")

	play := []map[string]any{{
		"hosts": "localhost", "connection": "local", "gather_facts": false,
		"tasks": []map[string]any{
			{"ansible.builtin.set_fact": facts},
			{"ansible.builtin.debug": map[string]any{"msg": "ROOT={{ ts_root_daemon }} BIN={{ ts_bin }}"}},
		},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "render.yml")
	require.NoError(t, os.WriteFile(path, b, 0o644))

	app := "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
	for _, tc := range []struct {
		name   string
		os     string
		daemon map[string]any
		want   string
	}{
		{"linux", "debian", map[string]any{"skipped": true}, "ROOT=True BIN=" + app},
		{"mac with the formula", "darwin", map[string]any{"stdout": "/opt/homebrew/opt/tailscale/bin/tailscaled\n"}, "ROOT=True BIN=/opt/homebrew/opt/tailscale/bin/tailscale"},
		{"mac with the app", "darwin", map[string]any{"stdout": ""}, "ROOT=False BIN=" + app},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev, err := json.Marshal(map[string]any{"ts_os": tc.os, "ts_daemon": tc.daemon, "nova_tailscale_bin": app})
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", string(ev), path)
			cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Contains(t, string(out), tc.want, string(out))
		})
	}
}

// On a fresh or non-runner WSL machine /etc/systemd/system/tailscaled.service.d does not exist yet (the tailscale apt
// package ships only /usr/lib/systemd/system/tailscaled.service), and turning nova_tailscale_wsl_windows false later
// makes both ts_wsl_win and ts_wsl_daemon_off false. Run install-debian.yml's own drop-in tasks through ansible-playbook
// against a fresh temp directory, then reverse to ts_wsl_win=false, ts_wsl_daemon_off=false.
func TestTailscaleWSLDaemonDropinLifecycle(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-playbook is not installed on this machine")
	}
	var tasks []map[string]any
	for _, task := range roleFileTasks(t, "roles/tailscale/tasks/install-debian.yml") {
		if !strings.Contains(yamlText(task), "nova_tailscale_wsl_daemon_dropin") {
			continue
		}
		delete(task, "become")
		if f, ok := task["ansible.builtin.file"].(map[string]any); ok {
			delete(f, "owner")
			delete(f, "group")
		}
		if c, ok := task["ansible.builtin.copy"].(map[string]any); ok {
			delete(c, "owner")
			delete(c, "group")
		}
		tasks = append(tasks, task)
	}
	require.NotEmpty(t, tasks)
	tasks = append(tasks, map[string]any{
		"ansible.builtin.debug": map[string]any{
			"msg": "DROPIN_CHANGED={{ ts_wsl_dropin is changed }} GONE_CHANGED={{ ts_wsl_dropin_gone is changed }}",
		},
	})

	dir := t.TempDir()
	dropin := filepath.Join(dir, "tailscaled.service.d", "90-nova-wsl-windows-node.conf")
	play := []map[string]any{{
		"hosts": "localhost", "connection": "local", "gather_facts": false,
		"tasks": tasks,
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	playPath := filepath.Join(dir, "dropin.yml")
	require.NoError(t, os.WriteFile(playPath, b, 0o644))

	run := func(wslWin, daemonOff bool) string {
		t.Helper()
		ev, err := json.Marshal(map[string]any{
			"nova_tailscale_wsl_daemon_dropin": dropin,
			"ts_wsl_win":                       wslWin,
			"ts_wsl_daemon_off":                daemonOff,
		})
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", string(ev), playPath)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}

	out := run(true, true)
	assert.Contains(t, out, "DROPIN_CHANGED=True GONE_CHANGED=False")
	body, err := os.ReadFile(dropin)
	require.NoError(t, err)
	assert.Contains(t, string(body), "ConditionVirtualization=!wsl")

	out = run(true, true)
	assert.Contains(t, out, "DROPIN_CHANGED=False GONE_CHANGED=False")

	out = run(false, false)
	assert.Contains(t, out, "DROPIN_CHANGED=False GONE_CHANGED=True")
	_, err = os.Stat(dropin)
	assert.ErrorIs(t, err, os.ErrNotExist, "turning nova_tailscale_wsl_windows false must remove the drop-in")
}
