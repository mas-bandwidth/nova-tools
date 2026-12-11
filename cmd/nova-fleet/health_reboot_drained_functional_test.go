//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// health_reboot_drained_functional_test.go runs roles/health/files/nova-reboot-drained against a fake systemctl, cgroup
// tree, /proc, clock and sleep: nothing is done unless a reboot is asked for inside the window; an idle runner unit is
// stopped at once and a busy one once its job ends, then the machine reboots; a job still running when the window ends
// leaves the machine up with every unit it stopped started again.

type rebootRig struct{ dir, calls string }

// newRebootRig: units r1 (idle) and r2 (a Runner.Worker in its cgroup); hour is the clock's first answer; sleep runs
// onSleep (shell) each time the script waits.
func newRebootRig(t *testing.T, required bool, hour, onSleep string) rebootRig {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not on PATH")
	}
	d := t.TempDir()
	r := rebootRig{dir: d, calls: filepath.Join(d, "calls")}
	w := func(p, c string, mode os.FileMode) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(d, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(d, p), []byte(c), mode))
	}
	if required {
		w("reboot-required", "", 0o644)
	}
	w("hour", hour+"\n", 0o644)
	w("cg/system.slice/github-runner-r1.service/cgroup.procs", "10\n", 0o644)
	w("proc/10/cmdline", "./bin/Runner.Listener\x00run\x00", 0o644)
	w("cg/system.slice/github-runner-r2.service/cgroup.procs", "20\n", 0o644)
	w("proc/20/cmdline", "./bin/Runner.Worker\x00spawnclient\x00", 0o644)
	w("bin/systemctl", `#!/bin/bash
echo "$*" >> `+r.calls+`
case "$1" in
  list-units) printf 'github-runner-r1.service loaded active running r1\ngithub-runner-r2.service loaded active running r2\n' ;;
  show) echo "/system.slice/$4" ;;
esac
`, 0o755)
	w("bin/hour", "#!/bin/sh\ncat "+filepath.Join(d, "hour")+"\n", 0o755)
	w("bin/sleep", "#!/bin/bash\necho \"sleep $*\" >> "+r.calls+"\nD="+d+"\n"+onSleep+"\n", 0o755)
	return r
}

func (r rebootRig) run(t *testing.T) (string, string) {
	t.Helper()
	cmd := exec.Command("bash", "roles/health/files/nova-reboot-drained")
	cmd.Env = append(os.Environ(),
		"NOVA_REBOOT_REQUIRED="+filepath.Join(r.dir, "reboot-required"),
		"NOVA_REBOOT_SYSTEMCTL="+filepath.Join(r.dir, "bin/systemctl"),
		"NOVA_REBOOT_CGROOT="+filepath.Join(r.dir, "cg"),
		"NOVA_REBOOT_PROC="+filepath.Join(r.dir, "proc"),
		"NOVA_REBOOT_HOUR="+filepath.Join(r.dir, "bin/hour"),
		"NOVA_REBOOT_SLEEP="+filepath.Join(r.dir, "bin/sleep"),
		"NOVA_REBOOT_HOLD_DIRS="+filepath.Join(r.dir, "hold.d"),
		"NOVA_REBOOT_BUSY_PATTERNS="+filepath.Join(r.dir, "no-patterns"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	calls, _ := os.ReadFile(r.calls) // ignored: no call made leaves no file
	return string(out), string(calls)
}

func TestFunctionalRebootDrainedDoesNothingUnlessAskedInsideTheWindow(t *testing.T) {
	t.Parallel()
	out, calls := newRebootRig(t, false, "03", "").run(t)
	assert.Contains(t, out, "REBOOT none-required")
	assert.Empty(t, calls)
	out, calls = newRebootRig(t, true, "14", "").run(t)
	assert.Contains(t, out, "REBOOT outside-window hour=14 window=2-6")
	assert.Empty(t, calls)
}

func TestFunctionalRebootDrainedWaitsForTheJobThenReboots(t *testing.T) {
	t.Parallel()
	// the job on r2 ends during the first wait
	out, calls := newRebootRig(t, true, "02", `rm -f "$D/proc/20/cmdline"`).run(t)
	assert.Contains(t, out, "REBOOT rebooting stopped=github-runner-r1.service,github-runner-r2.service")
	assert.Equal(t, "list-units --type=service --state=active --plain --no-legend github-runner-*.service\n"+
		"show -P ControlGroup github-runner-r1.service\nstop github-runner-r1.service\n"+
		"show -P ControlGroup github-runner-r2.service\nsleep 30\n"+
		"show -P ControlGroup github-runner-r2.service\nstop github-runner-r2.service\nreboot\n", calls,
		"the idle unit at once, the busy one only once its job is gone, then the reboot")
}

func TestFunctionalRebootDrainedGivesUpWhenTheWindowEnds(t *testing.T) {
	t.Parallel()
	// the clock passes the window's end during the first wait; the job on r2 never ends
	out, calls := newRebootRig(t, true, "05", `echo 06 > "$D/hour"`).run(t)
	assert.Contains(t, out, "REBOOT gave-up busy=github-runner-r2.service restarted=github-runner-r1.service")
	assert.Contains(t, calls, "start github-runner-r1.service\n")
	assert.NotContains(t, calls, "reboot")
	assert.NotContains(t, calls, "stop github-runner-r2.service")
}

func TestFunctionalRebootDrainedWaitsForAHold(t *testing.T) {
	t.Parallel()
	// no job on r2; a protected job's hold file, gone after the first wait
	r := newRebootRig(t, true, "04", `rm -f "$D/hold.d/job"`)
	require.NoError(t, os.Remove(filepath.Join(r.dir, "proc/20/cmdline")))
	require.NoError(t, os.MkdirAll(filepath.Join(r.dir, "hold.d"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "hold.d/job"), nil, 0o644))
	out, calls := r.run(t)
	assert.Contains(t, out, "REBOOT rebooting")
	assert.Contains(t, calls, "sleep 30\n", "it waited for the hold")
}
