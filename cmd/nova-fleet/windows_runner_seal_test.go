package main

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWindowsRunnerFoldersSealed: the ordinary Windows runners' base folder and each runner folder are closed to every
// local account but SYSTEM, Administrators and that runner's own service account (runner-windows.ps1 seal), sealed on
// the first run and proved on every later one (drift fails, nothing changed), a stray folder refused; the play seals
// before register (whose config.cmd starts a new runner's service) and proves again before ensure starts the rest, on
// both the WSL and the plain Windows path.
func TestWindowsRunnerFoldersSealed(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(tree, roleDir+"/files/runner-windows.ps1")
	require.NoError(t, err)
	ps := string(b)
	i := strings.Index(ps, "  'seal' {")
	require.Positive(t, i)
	act := ps[i : i+strings.Index(ps[i:], "\n  'ensure' {")]
	for _, want := range []string{
		"$marker = Join-Path $Dir '.nova-sealed'",
		"$acl.SetAccessRuleProtection($true, $false)",
		"'Modify', 'ContainerInherit,ObjectInherit', 'None', 'Allow'",
		"GITHUB_ActionsRunner_*",
		"$members.Count -eq 1 -and $members[0] -eq $sid",
		"RUNNER-DIR-STRAY",
		"RUNNER-DIR-DRIFT",
		"[NovaTree]::Open($Disk, $p, [string[]]($Sealers + $t.Allow), $true)",
		"if ($r.AccessControlType -ne 'Allow') { continue }",
		"($sid -ne 'S-1-5-20') -and ($Openers -contains $sid)",
	} {
		assert.Contains(t, act, want)
	}
	assert.Less(t, strings.Index(act, "Set-Acl -LiteralPath $t.Path"), strings.Index(act, "RUNNER-DIR-DRIFT"), "sealed first, then proved")

	tasks := roleTaskFile(t, "wsl-windows.yml")
	for path, ensure := range map[string]string{"": "", "; plain Windows host": " (plain Windows host)"} {
		before := taskIndex(tasks, "the ordinary runners' folders sealed (before register"+path)
		again := taskIndex(tasks, "the ordinary runners' folders sealed (before the services start"+path)
		require.Positive(t, before, path)
		require.Positive(t, again, path)
		assert.Less(t, taskIndex(tasks, "each wanted runner unpacked, with the .env lines the role owns"), before, "after the folders are made")
		assert.Less(t, before, taskIndex(tasks, "register, one target at a time (each target's own token)"), path)
		assert.Less(t, again, taskIndex(tasks, "each wanted runner's service starts at boot and is running"+ensure), path)
	}
	assert.Contains(t, asText(runnerTask(t, tasks, "the admin runners among them")["ansible.builtin.set_fact"].(map[string]any)["github_runner_win_plain_dirs"]), "rejectattr('account')", "admin runners have their own sealed root")
}
