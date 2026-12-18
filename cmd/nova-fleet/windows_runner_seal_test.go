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
		"$first = -not [NovaTree]::Trusted($Disk.Read($marker), $Sealers)",
		"$acl.SetAccessRuleProtection($true, $false)",
		"'Modify', 'ContainerInherit,ObjectInherit', 'None', 'Allow'",
		"GITHUB_ActionsRunner_*",
		"$members.Count -eq 1 -and $members[0] -eq $sid",
		"members unreadable",
		"RUNNER-DIR-STRAY",
		"PLANTED",
		"RUNNER-DIR-DRIFT",
		"$c.Name -like 'retired-*'",
		"[NovaTree]::Walk($Disk, $t.Path, $t.Allow, $skip, $true)",
		"[NovaTree]::Walk($Disk, $t.Path, $t.Allow, $skip, $false)",
		"$skip = [string[]]@('_work')",
		"($sid -ne 'S-1-5-20') -and ($Openers -contains $sid)",
		// each runner's account lists the base, this folder only (2026-12-18: a first seal took
		// Authenticated Users' entry and the runners' jobs failed reading C:\actions-runner)
		"'ReadAndExecute', 'None', 'None', 'Allow'",
		"$listers = [string[]]@($runners | ForEach-Object { $_.Sid } | Sort-Object -Unique)",
		"if (Set-Listers $Dir $listers) { $did = 'set' }",
		"$false, $listers)",
	} {
		assert.Contains(t, act, want)
	}
	assert.NotContains(t, act, "'S-1-5-11', 'ReadAndExecute'", "no list entry for Authenticated Users")
	assert.Equal(t, 1, strings.Count(act, "'ReadAndExecute'"), "the one list-only grant, to the runners' accounts")
	assert.NotContains(t, act, "[NovaTree]::Open(", "bin and externals inherit: walked as children of the sealed runner folder")
	planted := strings.Index(act, "PLANTED")
	runnersFirst := strings.Index(act, "foreach ($t in $runners) { Seal-Folder $t.Path $t.Grant; $sealed++ }")
	base := strings.Index(act, "Seal-Folder $Dir @()")
	require.Positive(t, runnersFirst)
	assert.Less(t, planted, runnersFirst, "nothing planted, then sealed")
	assert.Less(t, runnersFirst, base, "the runner folders before the base")
	assert.Less(t, base, strings.Index(act, "RUNNER-DIR-DRIFT"), "sealed, then proved")
	listed := strings.Index(act, "if (Set-Listers $Dir $listers)")
	assert.Less(t, base, listed, "the base sealed, then its listers set (Seal-Folder takes every other allow entry)")
	assert.Less(t, listed, strings.Index(act, "RUNNER-DIR-DRIFT"), "listers set on every run, then proved")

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
