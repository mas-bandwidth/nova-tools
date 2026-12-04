//go:build functional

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

// github_runner_needrestart_functional_test.go: no package upgrade restarts a runner under a running job
// (roles/github-runner/tasks/needrestart.yml). needrestart's apt hook restarted every github-runner unit on hetzner1 at
// 06:00:48Z on 2026-12-04, a second after an unattended openssl upgrade, mid-job. The role writes a drop-in that deselects
// the runner units, and its check reads needrestart's configuration as needrestart does (first override_rc regex in
// sorted order, else !defno) and fails naming any runner unit it would still restart. The check's own shell runs here
// against a needrestart.conf of the test's own, with the role's drop-in in it or planted without it. Needs perl.

func needrestartCheck(t *testing.T, conf string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("perl"); err != nil {
		t.Fatalf("perl is not on PATH; needrestart's configuration is perl and the check reads it with perl")
	}
	tasks := roleTaskFile(t, "needrestart.yml")
	shell, _ := runnerTask(t, tasks, "needrestart would restart no runner unit (Linux)")["ansible.builtin.shell"].(map[string]any)
	cmd := asText(shell["cmd"])
	dir := t.TempDir()
	units := filepath.Join(dir, "system")
	require.NoError(t, os.MkdirAll(units, 0o755))
	for _, u := range []string{"github-runner-o-r-1.service", "github-runner-org-2.service", "other.service"} {
		require.NoError(t, os.WriteFile(filepath.Join(units, u), nil, 0o644))
	}
	mainConf := filepath.Join(dir, "needrestart.conf")
	require.NoError(t, os.WriteFile(mainConf, []byte(conf), 0o644))
	for old, new := range map[string]string{
		"{{ github_runner_unit_dir | quote }}":         units,
		"{{ github_runner_needrestart_main | quote }}": mainConf,
		"{{ inventory_hostname }}":                     "h",
	} {
		require.Contains(t, cmd, old)
		cmd = strings.ReplaceAll(cmd, old, new)
	}
	require.NotContains(t, cmd, "{{")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", cmd).CombinedOutput()
	return string(out), err
}

// the role's drop-in, as the copy task writes it
func needrestartDropIn(t *testing.T) string {
	t.Helper()
	tasks := roleTaskFile(t, "needrestart.yml")
	cp, _ := runnerTask(t, tasks, "needrestart leaves the runner units alone (Linux)")["ansible.builtin.copy"].(map[string]any)
	return asText(cp["content"])
}

const needrestartUbuntu = "$nrconf{override_rc} = {\n    qr(^dbus) => 0,\n    qr(^gdm) => 0,\n    qr(^systemd-logind) => 0,\n};\n"

func TestFunctionalNeedrestartLeavesTheRunnersAlone(t *testing.T) {
	t.Parallel()
	drop := needrestartDropIn(t)
	assert.Contains(t, drop, "$nrconf{override_rc}->{qr(^github-runner-.+\\.service$)} = 0;")

	out, err := needrestartCheck(t, needrestartUbuntu+drop)
	require.NoError(t, err, out)
	assert.Contains(t, out, "NEEDRESTART h: restarts none of its 2 runner units")

	// planted: the vendor's configuration alone (hetzner1 on 2026-12-04) restarts every runner
	out, err = needrestartCheck(t, needrestartUbuntu)
	require.Error(t, err, out)
	assert.Contains(t, out, "NEEDRESTART-RESTARTS-RUNNER h: github-runner-o-r-1.service github-runner-org-2.service")

	// planted: a regex that sorts before the role's and selects the runners wins, as it does in needrestart
	out, err = needrestartCheck(t, needrestartUbuntu+drop+"$nrconf{override_rc}->{qr(^git)} = 1;\n")
	require.Error(t, err, out)
	assert.Contains(t, out, "NEEDRESTART-RESTARTS-RUNNER h:")

	// needrestart's defno (every service deselected by default) restarts none, with or without the drop-in
	out, err = needrestartCheck(t, needrestartUbuntu+"$nrconf{defno} = 1;\n")
	require.NoError(t, err, out)

	// a configuration that does not parse fails the check, never passes it
	out, err = needrestartCheck(t, "$nrconf{override_rc} = {\n")
	require.Error(t, err, out)
	assert.Contains(t, out, "needrestart.conf:")
}

// The role runs it on every Linux host it converges, before the runners, and alone with --tags needrestart.
func TestFunctionalNeedrestartIsInTheRole(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "main.yml")
	inc := runnerTask(t, tasks, "needrestart leaves the runners alone (Linux)")
	assert.Contains(t, asText(inc["when"]), "ansible_facts['system'] == 'Linux'")
	assert.Equal(t, []any{"needrestart"}, inc["tags"])
	assert.Less(t, taskIndex(tasks, "needrestart leaves the runners alone"), taskIndex(tasks, "every runner of the machine record"))
	d := runnerDefaults(t)
	assert.Equal(t, "/etc/needrestart/conf.d/90-nova-github-runner.conf", asText(d["github_runner_needrestart_conf"]))
}
