//go:build functional

package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// On a Mac the formula's CLI is new as soon as brew upgrade ends, while tailscaled runs the old binary until it
// restarts. The installed release the play compares is then the daemon's, so a restart left owed is made (macbook,
// 2026-12-03: CLI 1.106.3, daemon 1.104.6, read as current). Run on fakes for tailscale and brew in a temp dir.
func TestTailscaleUpgradeReadsAMacsDaemonVersion(t *testing.T) {
	t.Parallel()
	task := roleTask(t, "roles/tailscale/tasks/upgrade.yml", "the release installed, and the newest the source has")
	argv, ok := task["ansible.builtin.command"].(map[string]any)["argv"].([]any)
	require.True(t, ok)
	script := argv[2].(string)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := dir + "/" + name
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755))
		return p
	}
	brew := write("brew", `[ "$1" = info ] && echo '{"formulae":[{"versions":{"stable":"1.106.3"}}]}'; exit 0`+"\n")
	for daemon, want := range map[string]string{"1.104.6-tc54807352": "1.104.6 1.106.3", "1.106.3-t7e9999a53": "1.106.3 1.106.3", "": "1.106.3 1.106.3"} {
		ts := write("tailscale", `case "$1" in version) echo 1.106.3; echo tabc;; status) [ -n "`+daemon+`" ] && echo '{"Version":"`+daemon+`"}' || exit 1;; esac`+"\n")
		out, err := exec.Command("sh", "-c", script, "sh", ts, "brew", brew).Output()
		require.NoError(t, err)
		assert.Equal(t, want, strings.TrimSpace(string(out)), "daemon %q", daemon)
	}
}
