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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The role's sweep of a tmpfs /tmp and the report after it, run by the real ansible-playbook with a stand-in for
// nova-disk-clean: with /tmp in nova_health_disk_clean_dirs the stand-in runs and is reported; with the list empty it
// does not run, the report says so, and the play goes on (a skipped sweep's results have no stdout).
func TestFunctionalHealthTmpSweepObeysTheCleanDirs(t *testing.T) {
	t.Parallel()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the health play's tests")
	const sweep, report = "each login's leftovers in a tmpfs /tmp, swept now", "what the sweep and the swap did"
	for dirs, want := range map[string]string{"[/tmp]": "CLEAN-DONE stand-in", "[]": "/tmp not swept"} {
		dir := t.TempDir()
		ran := filepath.Join(dir, "ran")
		stub := filepath.Join(dir, "clean")
		require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\n: > '"+ran+"'\necho 'CLEAN-DONE stand-in 0KiB'\n"), 0o755))
		tasks := "    - name: " + sweep + "\n" + indent(healthTask(t, sweep)) + "\n    - name: " + report + "\n" + indent(healthTask(t, report))
		tasks = strings.ReplaceAll(tasks, "/usr/local/sbin/nova-disk-clean", stub)
		tasks = strings.ReplaceAll(tasks, "become: true", "become: false")
		require.Contains(t, tasks, stub)
		play := "- hosts: localhost\n  connection: local\n  gather_facts: false\n  vars:\n" +
			"    nova_health_disk_clean: true\n    nova_health_disk_warn_pct: 85\n    nova_health_disk_clean_test_age_min: 20\n" +
			"    nova_health_disk_clean_dirs: " + dirs + "\n    health_tmp_fstype: {stdout: tmpfs}\n" +
			"    health_swap: {stdout: SWAP none}\n    health_cleans: [{user: a}, {user: b}]\n  tasks:\n" + tasks +
			"\n    - name: the play went on\n      ansible.builtin.debug: { msg: WENT-ON }\n"
		file := filepath.Join(dir, "play.yml")
		require.NoError(t, os.WriteFile(file, []byte(play), 0o644))
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", file).CombinedOutput()
		require.NoError(t, err, "%s: %s", dirs, out)
		assert.Contains(t, string(out), want, dirs)
		assert.Contains(t, string(out), "WENT-ON", dirs)
		assert.Equal(t, dirs == "[/tmp]", exists(ran), "%s: the clean ran or not", dirs)
	}
}

// indent sets a role task's lines, written at the file's left edge, into a play's task list.
func indent(task string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(task, "\n"), "\n") {
		if strings.HasPrefix(l, "#") {
			break // the comment before the next task
		}
		b.WriteString("    " + l + "\n")
	}
	return b.String()
}
