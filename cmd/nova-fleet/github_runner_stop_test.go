package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// github_runner_stop_test.go pins how a Linux runner's unit stops (roles/github-runner, cmd/nova-fleet/README.md
// "github-runners"). ExecStart is the release's run.sh, which starts run-helper.sh, which starts bin/Runner.Listener.
// Until 2026-11-08 the unit was KillMode=process: a stop sent SIGTERM to run.sh alone, which did not pass it on, and
// systemd left run-helper.sh and the listener running in the unit's cgroup. The restart's new listener then looped on
// "A session for this runner already exists" while the old one kept its session and took jobs with the old
// environment, so a unit change (a PATH) never reached a job (amd-1, amd-2, hetzner1, hulk: 9 units).
//
// The stop now has two halves. Graceful: RUNNER_MANUALLY_TRAP_SIG=1 is run.sh's own switch to run run-helper.sh in its
// own process group and turn the SIGTERM into SIGINT to that group, and run.sh then waits for the listener to shut
// down (Runner.Listener on SIGINT: "stop Runner.Listener and Runner.Worker"). Guaranteed: KillMode=mixed sends that
// SIGTERM to run.sh only, and SIGKILLs whatever is left in the cgroup once run.sh has exited, or at TimeoutStopSec.
// bin/runsvc.sh (svc.sh's ExecStart) is not used: it replaces PATH with .path, config.sh's snapshot of the shell that
// registered the runner, so the unit's PATH (github_runner_env, github_runner_path_test.go) would never reach a job.
// The render through ansible's templar is github_runner_stop_functional_test.go.

const runnerStopService = "roles/github-runner/templates/runner.service.j2"

func TestRunnerServiceStopEndsTheWholeRunner(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerStopService)
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, "\nExecStart={{ github_runner_dir }}/run.sh\n")
	assert.Contains(t, s, "\nEnvironment=RUNNER_MANUALLY_TRAP_SIG=1\n", "run.sh passes the stop on to the listener only with this")
	assert.Contains(t, s, "\nKillMode=mixed\n", "what is left in the cgroup after run.sh exits is killed")
	assert.NotContains(t, s, "KillMode=process", "a stop leaves the old listener running")
	assert.NotContains(t, s, "KillMode=none")
	assert.Contains(t, s, "\nKillSignal=SIGTERM\n")
	assert.Contains(t, s, "\nTimeoutStopSec=5min\n", "the bound on a graceful stop")
	assert.NotContains(t, s, "SendSIGKILL=no", "the guaranteed half is the SIGKILL")
	assert.Contains(t, s, "\nOOMPolicy=continue\n", "an OOM kill fails the job; it never stops the runner (amd-1, 2026-11-12)")
}

// macOS has no such flaw: launchd makes run.sh a process group leader, run-helper.sh and the listener stay in that
// group, and when the job stops launchd kills what is left of the group. Two settings would break that: launchd's
// AbandonProcessGroup, and RUNNER_MANUALLY_TRAP_SIG, whose set -m moves run-helper.sh into a group of its own.
func TestRunnerDaemonStopKeepsTheProcessGroup(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/templates/runner.plist.j2")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "AbandonProcessGroup")
	assert.NotContains(t, string(b), "RUNNER_MANUALLY_TRAP_SIG")
}

// launchd throttles a job with no ProcessType as background work (launchd.plist(5): "light resource limits ...
// throttling its CPU usage and I/O bandwidth"): the listener and every job it runs sat at scheduling priority 20 against
// a login's 31, and CI took 4-5x the time of the same work in a login session (studio, 2026-11-10). Interactive is the
// one value that lifts the limits: "the same resource limitations as apps, that is to say, none".
func TestRunnerDaemonRunsWithoutBackgroundLimits(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/templates/runner.plist.j2")
	require.NoError(t, err)
	assert.Contains(t, string(b), "<key>ProcessType</key>\n  <string>Interactive</string>\n")
	for _, limit := range []string{"<key>Nice</key>", "LowPriorityIO", "HardResourceLimits", "SoftResourceLimits"} {
		assert.NotContains(t, string(b), limit)
	}
}

// a template line opening or closing a Jinja condition, whitespace control or indentation allowed
var (
	templateIf    = regexp.MustCompile(`^\s*\{%-?\s*if\s`)
	templateEndif = regexp.MustCompile(`^\s*\{%-?\s*endif\b`)
)

// Every Linux runner unit hides other logins' processes from its jobs (hidepid=invisible on the unit's own /proc),
// whatever its sandbox setting: never inside a conditional block, and never a weaker value.
func TestRunnerServiceHidesOtherLoginsProcesses(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerStopService)
	require.NoError(t, err)
	s := string(b)
	assert.Equal(t, 1, strings.Count(s, "\nProtectProc="), "one ProtectProc line")
	require.Contains(t, s, "\nProtectProc=invisible\n")
	at := strings.Index(s, "\nProtectProc=invisible\n")
	depth := 0
	for _, l := range strings.Split(s[:at], "\n") {
		switch {
		case templateIf.MatchString(l):
			depth++
		case templateEndif.MatchString(l):
			depth--
		}
	}
	assert.Equal(t, 0, depth, "ProtectProc is on every runner unit, never under a condition")
}

// PrivatePIDs (a PID namespace per runner) is opt-in by github_runner_private_pids, off by default, until the bench
// trial of FLEET-CHANGE 2026-12-12 C3 says it is harmless.
func TestRunnerServicePrivatePIDsIsOptIn(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerStopService)
	require.NoError(t, err)
	s := string(b)
	assert.Equal(t, 1, strings.Count(s, "\nPrivatePIDs="), "one PrivatePIDs line")
	assert.Contains(t, s, "{% if github_runner_private_pids | bool %}\n# a PID namespace")
	assert.Contains(t, s, "\nPrivatePIDs=yes\n{% endif %}\n")
	d, err := os.ReadFile("roles/github-runner/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\ngithub_runner_private_pids: false\n")
	m, err := os.ReadFile("roles/github-runner/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(m), "- name: PrivatePIDs only for a runner login of its own, in the sandbox, on systemd 257 or later")
	assert.Contains(t, string(m), "      - github_runner_other | bool\n      - github_runner_sandbox | bool\n      - (github_runner_systemd_version.stdout_lines[0].split()[1] | int) >= 257\n")
}

// On Linux, a runner unit carries high CPU and I/O weights and negative nice inside /system.slice, so CI wins
// immediately under contention against background units.
func TestRunnerServiceCarriesHighPriorityWeights(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(runnerStopService)
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, "\nCPUWeight=10000\n")
	assert.Contains(t, s, "\nIOWeight=10000\n")
	assert.Contains(t, s, "\nNice=-10\n")
}

// A held runner (github_runner_hold) is left as it is on Linux: the enable-and-start task skips it, so one stopped and
// disabled by hand stays so, and scope.yml waits online only for the runners not held (amd-1, 2026-12-12).
func TestHeldRunnerIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	start := runnerTask(t, roleTaskFile(t, "unix-runner.yml"), "the service is enabled at boot and running (Linux)")
	assert.Contains(t, asText(start["when"]), "not in github_runner_hold", "a held runner is neither enabled nor started")
	s, err := os.ReadFile("roles/github-runner/tasks/scope.yml")
	require.NoError(t, err)
	ss := string(s)
	assert.Contains(t, ss, "- name: the wanted runners that must come online (the held ones left as they are)")
	assert.Contains(t, ss, "      - github_runner_want_online | map('regex_replace', '^', github_runner_name_stem ~ '-')")
	assert.NotContains(t, ss, "      - github_runner_want | map('regex_replace', '^', github_runner_name_stem ~ '-')")
}
