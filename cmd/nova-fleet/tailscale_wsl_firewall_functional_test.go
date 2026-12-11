//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The WSL firewall's reading of PowerShell's answer and its plan, run by ansible-core as the role has them (the two
// tasks taken from roles/tailscale/tasks/firewall-wsl.yml), on Windows's answer as it was on a WSL machine left open
// (Allow, no tailnet rule, the sshd rule open to Any, CRLF line ends) and on one already closed.
func TestFunctionalWSLFirewallPlansFromWindowsAnswer(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; tailscale_wsl_firewall_play_test.go still runs")
	}
	tasks := roleFileTasks(t, wslFirewallFile)
	read := tasks[taskIndex(tasks, "what Windows has, and what it would take")]
	plan := tasks[taskIndex(tasks, "the plan")]
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"open":   {[]string{"CREATOR={40E0AC32-46A5-438A-A0B2-2B479E8F2E90}\r", "DEFAULT_IN=Allow\r", "HVRULE=none\r", "SSHRULE=Any\r"}, `["hyperv-default-block", "hyperv-tailnet-rule", "sshd-rule-tailnet"]`},
		"closed": {[]string{"CREATOR={40E0AC32-46A5-438A-A0B2-2B479E8F2E90}", "DEFAULT_IN=Block", "HVRULE=100.64.0.0/10,fd7a:115c:a1e0::/48;Allow;True", "SSHRULE=100.64.0.0/10,fd7a:115c:a1e0::/48"}, `[]`},
	} {
		dir := t.TempDir()
		lines := []any{}
		for _, l := range c.lines {
			lines = append(lines, l)
		}
		play := []map[string]any{{
			"hosts": "localhost", "connection": "local", "gather_facts": false,
			"vars":  map[string]any{"wfw_read": map[string]any{"stdout_lines": lines}, "nova_firewall_tailnet_cidrs": []any{"100.64.0.0/10", "fd7a:115c:a1e0::/48"}},
			"tasks": []any{read, plan, map[string]any{"ansible.builtin.debug": map[string]any{"msg": "PLAN {{ wfw_want | to_json }} HAVE {{ wfw_have.DEFAULT_IN }}"}}},
		}}
		b, err := yaml.Marshal(play)
		require.NoError(t, err)
		pf := filepath.Join(dir, "play.yml")
		require.NoError(t, os.WriteFile(pf, b, 0o644))
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", pf)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
		out, err := cmd.CombinedOutput()
		cancel()
		require.NoError(t, err, string(out))
		assert.Contains(t, string(out), "PLAN "+escapeJSONInDebug(c.want), "%s: %s", name, out)
	}
}

// escapeJSONInDebug is a JSON list as ansible's debug prints it inside its own JSON (quotes escaped).
func escapeJSONInDebug(s string) string {
	out := ""
	for _, r := range s {
		if r == '"' {
			out += `\"`
		} else {
			out += string(r)
		}
	}
	return out
}
