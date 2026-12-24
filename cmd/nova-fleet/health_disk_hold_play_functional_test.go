//go:build functional && fleetplay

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
)

// health_disk_hold_play_functional_test.go runs roles/health/tasks/disk_hold.yml with the real ansible-playbook on
// localhost (connection local, no become), the records in the test's temp dir and a stand-in gh on PATH that logs each
// call: GitHub runner id 7 carries nexus-pr (not nexus-pr-large). No network. Tag fleetplay: CI runs it in its fleet job.

const holdGh = `#!/bin/sh
echo "gh $*" >> "$HOLD_CALLS"
case "$*" in
  *"?name="*) echo 7 ;;
  "api repos/o/r/actions/runners/7 -q"*) echo "nexus-pr fleet" ;;
esac
`

func runHoldPlay(t *testing.T, dir string, state string, scopes []map[string]any, args ...string) (string, string) {
	t.Helper()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the health play's tests")
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(holdGh), 0o755))
	play := filepath.Join(dir, "hold.yml")
	require.NoError(t, os.WriteFile(play, []byte(`- hosts: localhost
  gather_facts: false
  tasks:
    - ansible.builtin.include_role: { name: health, tasks_from: disk_hold }
`), 0o644))
	inv := filepath.Join(dir, "inventory.yml")
	require.NoError(t, os.WriteFile(inv, []byte("all:\n  hosts:\n    localhost:\n      ansible_connection: local\n      ansible_python_interpreter: \"{{ ansible_playbook_python }}\"\n"), 0o644))
	vars, err := json.Marshal(map[string]any{
		"nova_runner_scopes":              scopes,
		"health_guard_state":              guardState(state),
		"nova_health_disk_hold_become":    false,
		"nova_health_disk_hold_state_dir": filepath.Join(dir, "disk-off"),
	})
	require.NoError(t, err)
	calls := filepath.Join(dir, "calls")
	_ = os.Remove(calls) // ignored: absent on the first run
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", append([]string{"-i", inv, play, "-e", string(vars)}, args...)...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_ROLES_PATH="+filepath.Join(fleet, "roles"),
		"ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_REMOTE_TEMP="+filepath.Join(dir, "rtmp"), "TMPDIR="+dir,
		"GH_TOKEN=stand-in", "HOLD_CALLS="+calls, "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	c, _ := os.ReadFile(calls) // ignored: no call leaves no file
	return string(out), string(c)
}

// Over the hold line the labels the record gives are kept first, then taken off where GitHub has them, and the record
// cut to those; a failed state read releases nothing; under --check
// nothing is asked of GitHub unless nova_health_disk_hold_in_check; under the warn line what the record still gives goes
// back and the records go, and a runner the record no longer has gets nothing back.
func TestFunctionalHealthDiskHoldTakesOffKeepsAndPutsBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	scopes := []map[string]any{{"url": "https://github.com/o/r", "count": 2, "labels": []string{"nexus-pr", "nexus-pr-large", "tlc"}}}
	recs := filepath.Join(dir, "disk-off")

	out, calls := runHoldPlay(t, dir, "HOLD", scopes, "--check")
	assert.Contains(t, out, "WOULD-HOLD-LABELS localhost: take nexus-pr,nexus-pr-large off localhost-1,localhost-2")
	assert.Empty(t, calls, "--check asked GitHub")
	assert.NoDirExists(t, recs)

	out, calls = runHoldPlay(t, dir, "HOLD", scopes, "--check", "-e", "nova_health_disk_hold_in_check=true")
	for _, n := range []string{"localhost-1", "localhost-2"} {
		b, err := os.ReadFile(filepath.Join(recs, n))
		require.NoError(t, err, out)
		assert.Equal(t, "repos/o/r/actions/runners nexus-pr\n", string(b), "the record names what GitHub had, not what the record gives")
		assert.Contains(t, out, "OFF "+n+" nexus-pr")
	}
	assert.Equal(t, 2, strings.Count(calls, "gh api -X DELETE repos/o/r/actions/runners/7/labels/nexus-pr\n"), calls)
	assert.NotContains(t, calls, "labels/nexus-pr-large", "a label GitHub does not show was deleted")
	assert.NotContains(t, calls, "labels/tlc", "a label not in the hold list was deleted")

	// a state read that failed on a held machine is no release
	_, calls = runHoldPlay(t, dir, "UNREAD", scopes)
	assert.NotContains(t, calls, "-X POST", "a failed read released the hold")
	assert.FileExists(t, filepath.Join(recs, "localhost-1"))

	// released, with the record now giving one runner only
	out, calls = runHoldPlay(t, dir, "FREE", []map[string]any{{"url": "https://github.com/o/r", "count": 1, "labels": []string{"nexus-pr"}}})
	assert.Contains(t, calls, "gh api -X POST repos/o/r/actions/runners/7/labels -f labels[]=nexus-pr\n", out)
	assert.Equal(t, 1, strings.Count(calls, "-X POST"), "a runner the record no longer has got labels back: %s", calls)
	assert.Contains(t, out, "BACK localhost-2 (its record gives none of them now)")
	for _, n := range []string{"localhost-1", "localhost-2"} {
		assert.NoFileExists(t, filepath.Join(recs, n), out)
	}
}

// guardState is what main.yml's state read registers: HOLD or FREE (rc 0), or UNREAD (the read failed: rc 1, no lines).
func guardState(state string) map[string]any {
	if state == "UNREAD" {
		return map[string]any{"rc": 1, "stdout_lines": []string{}}
	}
	return map[string]any{"rc": 0, "stdout_lines": []string{state}}
}
