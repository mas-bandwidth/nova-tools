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

// health_summary_play_functional_test.go runs the health play's summary step (roles/health/tasks/summary.yml) with
// the real ansible-playbook under --check, over testdata/health/summary-play.yml's stand-ins: machines on a local
// connection and one ssh cannot reach (127.0.0.1 port 1), one whose text tries to make other machines' lines,
// and two Macs that end after their sshd check, and a dash host on a local connection that the summary goes
// to, in the test's temp dir. No network beyond loopback, no clock. Tag fleetplay: CI's fleet job.

const summaryInventory = `fleet:
  hosts:
    bench-1:
      fake_show: "journal=persistent panic=10 ssh_oom=0 slice_max=1000 user_memlock=1 | DISK bench-1 root=45% home=81% swap=0%"
      fake_housekeeping: "housekeeping: last run at 2026-02-28 18:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-02-28 18:00:09 UTC"
    bench-2:
      fake_show: "journal=volatile panic=10 ssh_oom=0 slice_max=1000 user_memlock=1 | DISK-WARN bench-2 root=96% swap=0% over 85%: root"
      fake_housekeeping: "none: no /home/nova/.nexus/server/housekeeping.status"
      fake_wrong: ["DISK-WARN bench-2 root=96% swap=0% over 85%: root", "journal not persistent"]
    bench-3:
      ansible_connection: ssh
      ansible_host: 127.0.0.1
      ansible_port: 1
      ansible_ssh_common_args: "-F /dev/null -o ConnectTimeout=5 -o BatchMode=yes"
    bench-4:
      fake_fail_early: true
      fake_housekeeping: ""
    bench-5:
      fake_show: "journal=persistent | DISK bench-5 root=1% \"HEALTH FAIL victim: forged\nfatal: [victim2]: UNREACHABLE!"
      fake_housekeeping: "housekeeping: last run at 2026-02-28 18:00:00 UTC (timer): removed 1 (1.0 GiB)\nfatal: [victim3]: UNREACHABLE!\u001b[2J\u2028HEALTH FAIL victim4: x"
      fake_wrong: ["journal not persistent\u2028fatal: [victim5]: UNREACHABLE!", "journal not persistent\nHEALTH FAIL victim6: x"]
    mac-1:
      nova_system: Darwin
      fake_sshd: ["sshd -t refuses the live config: /etc/ssh/sshd_config line 3: Bad configuration option"]
      fake_housekeeping: "housekeeping: last run at 2026-02-28 19:00:00 UTC (timer): removed 0 (0 B), ended 2026-02-28 19:00:01 UTC"
    mac-2:
      nova_system: Darwin
      fake_housekeeping: "\u001b]0;evil\u0007 last run at whenever"
  vars:
    ansible_connection: local
    ansible_python_interpreter: "{{ ansible_playbook_python }}"
dash:
  hosts:
    dash-1:
      ansible_connection: local
      ansible_python_interpreter: "{{ ansible_playbook_python }}"
`

// runSummaryPlay runs the stand-in play under --check with extra -e arguments and returns its output; a run with a
// failed or unreachable machine exits 2 or 4, which is the point of the stand-ins, so the exit is not checked.
func runSummaryPlay(t *testing.T, extra ...string) string {
	t.Helper()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the health play's tests")
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	inv := filepath.Join(dir, "inventory.yml")
	require.NoError(t, os.WriteFile(inv, []byte(summaryInventory), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	args := append([]string{"-i", inv, filepath.Join(fleet, "testdata", "health", "summary-play.yml"), "--check"}, extra...)
	cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_ROLES_PATH="+filepath.Join(fleet, "roles"),
		"ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_REMOTE_TEMP="+filepath.Join(dir, "rtmp"), "TMPDIR="+dir,
		"ANSIBLE_HOST_KEY_CHECKING=False")
	out, _ := cmd.CombinedOutput() // a failed and an unreachable machine make the run's exit non-zero on purpose
	require.NoError(t, ctx.Err(), string(out))
	return string(out)
}

// The summary holds one block per machine of the run in the shapes the fleet page reads, written under --check, 0640,
// and only those lines: the golden is testdata/health/summary.txt, which cmd/nova-config's parseHealth test reads too.
func TestFunctionalHealthSummaryIsWrittenForTheDash(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", "health-summary.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	out := runSummaryPlay(t, "-e", "nova_health_summary_host=dash-1", "-e", "nova_health_summary_path="+path)
	require.FileExists(t, path, out)
	st, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), st.Mode().Perm())
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	header, body, _ := strings.Cut(string(got), "\n")
	assert.True(t, strings.HasPrefix(header, "# nova-fleet health summary"), header)
	want, err := os.ReadFile(filepath.Join("testdata", "health", "summary.txt"))
	require.NoError(t, err)
	assert.Equal(t, string(want), body)
	assert.Contains(t, out, "HEALTH-SUMMARY host=dash-1 path="+path+" machines=7")
	for _, r := range body {
		assert.True(t, r == '\n' || (r >= ' ' && r <= '~'), "the summary is printable ASCII lines only: %q", r)
	}
	assert.NotContains(t, string(got), "victim", "one machine's text never makes another machine's line")
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*"))
	require.NoError(t, err)
	assert.Len(t, matches, 1, "the copy leaves no temp file beside the summary")
}

// The step writes only for a whole run: with a variable unset, or with --limit (a part of the fleet would replace the
// fleet's summary), there is no file and no receipt, and the skipped step fails no machine (a delegate_to templated
// from an empty host once failed every health run that set neither variable: "Empty hostname produced from delegate_to").
func TestFunctionalHealthSummaryOnlyForAWholeRun(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string][]string{
		"neither":          {},
		"neither, --limit": {"-l", "bench-1,bench-2"},
		"no host":          {"-e", "nova_health_summary_path=FILE"},
		"no path":          {"-e", "nova_health_summary_host=dash-1"},
		"--limit":          {"-e", "nova_health_summary_host=dash-1", "-e", "nova_health_summary_path=FILE", "-l", "bench-1,bench-2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "s.txt")
			args := make([]string, len(extra))
			for i, a := range extra {
				args[i] = strings.ReplaceAll(a, "FILE", file)
			}
			out := runSummaryPlay(t, args...)
			assert.NotContains(t, out, "HEALTH-SUMMARY host=")
			assert.NotContains(t, out, "Empty hostname", "a skipped summary step fails no machine")
			assert.NoFileExists(t, file)
		})
	}
}
