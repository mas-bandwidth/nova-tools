//go:build functional

package main

// Unit tests of the CI-rules hooks every runner carries (roles/github-runner/files/ci-rules, README "CI rules").
// They run the scripts' pure verbs with fixed inputs: no clock (time is an argument), no sleep, no network, and never
// the started path of a limited event, which would look for a real Runner.Worker.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ciRulesDir = "roles/github-runner/files/ci-rules"

type ciShell struct {
	name string
	argv func(script string, args ...string) []string
	ext  string
}

// ciShells is sh always, and pwsh (or powershell) where this machine has one.
func ciShells(t *testing.T) []ciShell {
	t.Helper()
	sh := ciShell{"sh", func(s string, a ...string) []string { return append([]string{"sh", s}, a...) }, ".sh"}
	out := []ciShell{sh}
	for _, ps := range []string{"pwsh", "powershell"} {
		if p, err := exec.LookPath(ps); err == nil {
			out = append(out, ciShell{ps, func(s string, a ...string) []string {
				return append([]string{p, "-NoProfile", "-NonInteractive", "-File", s}, a...)
			}, ".ps1"})
			break
		}
	}
	return out
}

// ciRun runs a verb of the script in dir with stdin and env added; it returns the exit code and stdout.
func ciRun(t *testing.T, sh ciShell, dir, stdin string, env []string, args ...string) (int, string) {
	t.Helper()
	argv := sh.argv(filepath.Join(dir, "nova-ci-rules"+sh.ext), args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(append(os.Environ(), "GITHUB_WORKSPACE=", "GITHUB_EVENT_PATH=", "GITHUB_WORKFLOW_REF="), env...) // never the CI job's checkout or event
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	} else if err != nil {
		t.Fatalf("%s %v: %v", sh.name, args, err)
	}
	return 0, string(out)
}

// ciCopy copies the hooks into a fresh directory, as apply does into <runner dir>/.nova-ci-rules.
func ciCopy(t *testing.T, limit string) string {
	t.Helper()
	dir := t.TempDir()
	entries, err := os.ReadDir(ciRulesDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(ciRulesDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		// Disposable hooks represent an ordinary runner. PowerShell on Unix has no
		// WindowsPrincipal. Model that one Windows input in the test copy only.
		if runtime.GOOS != "windows" && e.Name() == "nova-ci-rules.ps1" {
			b = []byte(strings.Replace(string(b), "function Get-AdminRefusal {", "function Get-AdminRefusal { return $null\n", 1))
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if limit != "" {
		if err := os.WriteFile(filepath.Join(dir, "limit"), []byte(limit+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCIRulesFilesAreEmbedded(t *testing.T) {
	for _, f := range []string{"nova-ci-rules.sh", "job-started.sh", "job-completed.sh", "nova-ci-rules.ps1", "job-started.ps1", "job-completed.ps1"} {
		if _, err := os.Stat(filepath.Join(ciRulesDir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if !hasFile(t, ciRulesDir+"/"+f) {
			t.Errorf("%s is not in the embedded tree", f)
		}
	}
}

func hasFile(t *testing.T, p string) bool {
	t.Helper()
	return slices.Contains(files(tree), p)
}

func TestCIRulesPushScope(t *testing.T) {
	for _, sh := range ciShells(t) {
		for ref, want := range map[string]int{
			"refs/heads/main":                     0,
			"refs/heads/v2":                       0,
			"refs/heads/v2/x":                     1,
			"refs/heads/v20":                      1,
			"refs/heads/sprint/v2":                0,
			"refs/tags/v1.2.3":                    0,
			"refs/heads/sprint/v2-review/card-12": 1,
			"refs/heads/sprint/":                  1,
			"refs/heads/feature":                  1,
			"refs/heads/mainline":                 1,
			"refs/heads/Main":                     1,
			"refs/tags/":                          1,
			"refs/pull/12/merge":                  1,
		} {
			if got, _ := ciRun(t, sh, ciRulesDir, "", nil, "push-ok", ref); got != want {
				t.Errorf("%s push-ok %s = %d, want %d", sh.name, ref, got, want)
			}
		}
	}
}

func TestFunctionalCINightlyWindow(t *testing.T) {
	t.Parallel()
	const marked = `{"inputs":{"nexus_nightly":"1797487200-3-381ea4e77644deef"}}`
	const night = "nightly.yml"
	const manual = "workflow_dispatch"
	const open = 1797487200 // 2026-12-17 01:00 EST
	const closeAt = 1797508800
	for _, sh := range ciShells(t) {
		path := filepath.Join(t.TempDir(), "event.json")
		for _, tc := range []struct {
			event, file, payload string
			now, want            int
		}{
			{"schedule", night, "", open - 1, -1},
			{"schedule", night, "", open, closeAt},
			{"schedule", "nightly-tests.yaml", "", closeAt - 1, closeAt},
			{"schedule", "nightly.yaml", "", closeAt, -1},
			{"schedule", "nightly-tests.yml", "", closeAt + 1, -1},
			{"schedule", "fuzz-nightly.yml", "", open, closeAt},
			{"schedule", "fuzz-nightly.yaml", "", closeAt, -1},
			{"schedule", "schema-nightly-tests.yml", "", open, closeAt},
			{"schedule", "schema-nightly-tests.yaml", "", closeAt, -1},
			{"schedule", "fortnightly-tests.yml", "", closeAt, 0},
			{"schedule", "nightly-watch.yml", "", closeAt, 0},
			{"schedule", "cache-warm.yml", "", closeAt, 0},
			{"schedule", "ci.yml", "", closeAt, 0},
			{"pull_request", night, marked, closeAt, 0},
			{manual, night, "", closeAt, 0},
			{manual, night, "{", closeAt, 0},
			{manual, night, `{"inputs":{"nexus_nightly":"true"}}`, closeAt, 0},
			{manual, night, `{"inputs":{"NEXUS_NIGHTLY":"1797487200-3-381ea4e77644deef"}}`, closeAt, 0},
			{manual, night, `{"inputs":{"nexus_nightly":"1797487200-3-381ea4e77644deefx"}}`, closeAt, 0},
			{manual, night, marked, open, closeAt},
			{manual, night, marked, open + 86400, -1},
			{manual, night, marked, closeAt, -1},
			// A spring-forward night lasts five hours. Both occurrences of 01:00
			// in the autumn fold share the same seven-hour window.
			{"schedule", night, "", 1772949600, 1772967600},
			{"schedule", night, "", 1793509200, 1793534400},
			{"schedule", night, "", 1793512800, 1793534400},
		} {
			env := []string{"GITHUB_EVENT_NAME=" + tc.event, "GITHUB_WORKFLOW_REF=org/repo/.github/workflows/" + tc.file + "@refs/heads/main"}
			if tc.payload != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.payload), 0o600))
				env = append(env, "GITHUB_EVENT_PATH="+path)
			}
			code, out := ciRun(t, sh, ciRulesDir, "", env, "nightly-deadline", strconv.Itoa(tc.now))
			require.Equalf(t, 0, code, "%s %v: %q", sh.name, tc, out)
			assert.Equalf(t, strconv.Itoa(tc.want), strings.TrimSpace(out), "%s %v", sh.name, tc)
		}
	}
}

func TestFunctionalCINightlyHooks(t *testing.T) {
	t.Parallel()
	for _, sh := range ciShells(t) {
		dir := ciCopy(t, "")
		event := filepath.Join(dir, "event.json")
		require.NoError(t, os.WriteFile(event, []byte(`{"inputs":{"nexus_nightly":"1000-3-381ea4e77644deef"}}`), 0o600))
		env := []string{"GITHUB_EVENT_NAME=workflow_dispatch", "GITHUB_EVENT_PATH=" + event, "NOVA_CI_WORKER_PID=",
			"NOVA_CI_CHAIN_JOB_STARTED=", "NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_JOBS_LOG=" + filepath.Join(dir, "log")}
		code, out := ciRun(t, sh, dir, "", env, "started")
		require.Equal(t, 1, code, out)
		assert.Contains(t, out, "nightly outside")
		// A job completing after the deadline but before the watchdog's next tick also fails.
		state := filepath.Join(dir, "state")
		require.NoError(t, os.MkdirAll(state, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(state, "nightly"), []byte("1000"), 0o600))
		code, out = ciRun(t, sh, dir, "", env, "completed")
		require.Equal(t, 1, code, out)
		assert.Contains(t, out, "nightly reached 07:00")
		assert.NoFileExists(t, filepath.Join(state, "nightly"))
	}
}

func TestCIRulesLimitedEvents(t *testing.T) {
	for _, sh := range ciShells(t) {
		for ev, want := range map[string]int{"push": 0, "pull_request": 0, "merge_group": 0, "schedule": 1, "workflow_dispatch": 1, "": 1} {
			if got, _ := ciRun(t, sh, ciRulesDir, "", nil, "limited", ev); got != want {
				t.Errorf("%s limited %q = %d, want %d", sh.name, ev, got, want)
			}
		}
	}
}

// TestCIRulesOnBattery: the job-started hook refuses a job on a laptop drawing from its battery (it may be carried
// and sleep with the job in flight). The verb reads `pmset -g batt` output on stdin; these are the two first lines macOS
// prints, plus no output at all (a machine without pmset). The sh hook only: Windows runners have no battery rule.
func TestCIRulesOnBattery(t *testing.T) {
	sh := ciShells(t)[0]
	for in, want := range map[string]int{
		"Now drawing from 'Battery Power'\n -InternalBattery-0 (id=36372579)\t88%; discharging; 5:10 remaining present: true\n": 0,
		"Now drawing from 'AC Power'\n -InternalBattery-0 (id=36372579)\t88%; charging; 0:41 remaining present: true\n":         1,
		"Now drawing from 'UPS Power'\n": 1,
		"":                               1,
	} {
		if got, out := ciRun(t, sh, ciRulesDir, in, nil, "on-battery"); got != want {
			t.Errorf("on-battery < %q = %d %q, want %d", in, got, out, want)
		}
	}
}

func TestCIRulesOverdueAndText(t *testing.T) {
	for _, sh := range ciShells(t) {
		for _, tc := range []struct {
			now, deadline string
			want          int
		}{{"1000", "1120", 1}, {"1119", "1120", 1}, {"1120", "1120", 0}, {"5000", "1120", 0}} {
			if got, _ := ciRun(t, sh, ciRulesDir, "", nil, "overdue", tc.now, tc.deadline); got != tc.want {
				t.Errorf("%s overdue %s %s = %d, want %d", sh.name, tc.now, tc.deadline, got, tc.want)
			}
		}
		for s, want := range map[string]string{"120": "2m", "60": "1m", "90": "90s"} {
			if _, out := ciRun(t, sh, ciRulesDir, "", nil, "limit-text", s); strings.TrimSpace(out) != want {
				t.Errorf("%s limit-text %s = %q, want %q", sh.name, s, out, want)
			}
		}
	}
}

func TestCIRulesFindsTheWorker(t *testing.T) {
	ps := "1 0 init\n100 1 /r/bin/Runner.Listener\n200 100 /r/bin/Runner.Worker\n300 200 bash\n400 300 sh\n500 1 Runner.Worker\n"
	for _, sh := range ciShells(t) {
		if code, out := ciRun(t, sh, ciRulesDir, ps, nil, "ancestor", "400", "Runner.Worker"); code != 0 || strings.TrimSpace(out) != "200" {
			t.Errorf("%s ancestor 400 = %d %q, want 200", sh.name, code, out)
		}
		if code, out := ciRun(t, sh, ciRulesDir, "1 0 init\n10 1 bash\n11 10 sh\n", nil, "ancestor", "11", "Runner.Worker"); code == 0 {
			t.Errorf("%s ancestor with no worker = %q, want a refusal", sh.name, out)
		}
	}
}

// The kill list is everything under the worker but the hooks themselves and what they run.
func TestCIRulesTreeSparesTheHooks(t *testing.T) {
	ps := strings.Join([]string{
		"200 100 /r/bin/Runner.Worker spawnclient",
		"300 200 bash -e /r/_work/_temp/step.sh",
		"301 300 go test ./...",
		"302 301 /tmp/go-build/pkg.test",
		"310 200 bash -e /r/.nova-ci-rules/job-completed.sh",
		"311 310 ps -A",
		"999 1 sshd",
		"998 999 bash",
	}, "\n") + "\n"
	for _, sh := range ciShells(t) {
		_, out := ciRun(t, sh, ciRulesDir, ps, nil, "tree", "200", "/r/.nova-ci-rules")
		if got := strings.Join(strings.Fields(out), " "); got != "300 301 302" {
			t.Errorf("%s tree = %q, want 300 301 302", sh.name, got)
		}
	}
}

func TestCIRulesEnvEdit(t *testing.T) {
	sh := ciShells(t)[0]
	x := t.TempDir() // the hooks a .env held before ours, present on disk
	for _, f := range []string{"hold-start.sh", "hold-stop.sh"} {
		if err := os.WriteFile(filepath.Join(x, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ours := "ACTIONS_RUNNER_HOOK_JOB_STARTED=/h/job-started.sh\nACTIONS_RUNNER_HOOK_JOB_COMPLETED=/h/job-completed.sh\n"
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ours},
		{"keeps the rest", "LANG=C.UTF-8\nJAVA_HOME=/j\n", "LANG=C.UTF-8\nJAVA_HOME=/j\n" + ours},
		{"chains a hook that was there", "LANG=C\nACTIONS_RUNNER_HOOK_JOB_STARTED=" + x + "/hold-start.sh\nACTIONS_RUNNER_HOOK_JOB_COMPLETED=" + x + "/hold-stop.sh\n",
			"LANG=C\nNOVA_CI_CHAIN_JOB_COMPLETED=" + x + "/hold-stop.sh\nNOVA_CI_CHAIN_JOB_STARTED=" + x + "/hold-start.sh\n" + ours},
		// the unchain rule: a chain to a file that is gone goes; a live one stays
		{"unchains a missing file, keeps a present one", "NOVA_CI_CHAIN_JOB_STARTED=/gone/start.sh\nNOVA_CI_CHAIN_JOB_COMPLETED=" + x + "/hold-stop.sh\n" + ours,
			"NOVA_CI_CHAIN_JOB_COMPLETED=" + x + "/hold-stop.sh\n" + ours},
		{"never chains a hook that is gone", "ACTIONS_RUNNER_HOOK_JOB_STARTED=/gone/start.sh\nACTIONS_RUNNER_HOOK_JOB_COMPLETED=/gone/stop.sh\n", ours},
	} {
		_, got := ciRun(t, sh, ciRulesDir, tc.in, nil, "env-edit", "/h")
		if sortLines(got) != sortLines(tc.want) {
			t.Errorf("env-edit %s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
		// a second pass changes nothing: our own hooks are never chained to themselves
		if _, again := ciRun(t, sh, ciRulesDir, got, nil, "env-edit", "/h"); sortLines(again) != sortLines(got) {
			t.Errorf("env-edit %s is not idempotent:\n once %q\ntwice %q", tc.name, got, again)
		}
	}
}

func sortLines(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	slices.Sort(l)
	return strings.Join(l, "\n")
}

func TestCIRulesStartedRefusesAPushOutsideTheScope(t *testing.T) {
	for _, sh := range ciShells(t) {
		dir := ciCopy(t, "")
		code, out := ciRun(t, sh, dir, "", []string{"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/sprint/v2-review/c1", "NOVA_CI_CHAIN_JOB_STARTED="}, "started")
		if code == 0 || !strings.Contains(out, "::error::CI rule: push CI runs only on main, v2, sprint/* and tags, not refs/heads/sprint/v2-review/c1") {
			t.Errorf("%s started on a card branch push = %d %q, want a refusal naming the ref", sh.name, code, out)
		}
	}
}

func TestFunctionalCIUnmarkedJobsHaveNoDeadline(t *testing.T) {
	t.Parallel()
	for _, sh := range ciShells(t) {
		for _, ev := range []string{"schedule", "workflow_dispatch"} {
			dir := ciCopy(t, "")
			code, out := ciRun(t, sh, dir, "", []string{"GITHUB_EVENT_NAME=" + ev, "GITHUB_REF=refs/heads/feature", "NOVA_CI_CHAIN_JOB_STARTED="}, "started")
			if code != 0 || !strings.Contains(out, "has no time limit") {
				t.Errorf("%s started on %s = %d %q, want no limit", sh.name, ev, code, out)
			}
			if _, err := os.Stat(filepath.Join(dir, "state", "watchdog.pid")); err == nil {
				t.Errorf("%s started on %s armed a watchdog", sh.name, ev)
			}
		}
	}
}

// Exercise the detached sh watchdog with a disposable worker and a clock fixed
// five seconds before cutoff. Only that worker's descendants can be targeted.
func TestFunctionalCINightlyAbsoluteWatchdog(t *testing.T) {
	t.Parallel()
	sh := ciShells(t)[0]
	dir := ciCopy(t, "")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "date"), []byte("#!/bin/sh\necho 1797508795\n"), 0o755))
	worker := exec.Command("sleep", "60")
	require.NoError(t, worker.Start())
	t.Cleanup(func() { _ = worker.Process.Kill(); _ = worker.Wait() })
	env := []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GITHUB_EVENT_NAME=schedule", "GITHUB_WORKFLOW_REF=org/repo/.github/workflows/nightly.yml@refs/heads/main",
		"NOVA_CI_WORKER_PID=" + strconv.Itoa(worker.Process.Pid), "NOVA_CI_CHAIN_JOB_STARTED=", "NOVA_CI_CHAIN_JOB_COMPLETED=",
		"NOVA_CI_JOBS_LOG=" + filepath.Join(dir, "log"),
	}
	code, out := ciRun(t, sh, dir, "", env, "started")
	require.Equal(t, 0, code, out)
	deadline, err := os.ReadFile(filepath.Join(dir, "state", "nightly"))
	require.NoError(t, err)
	assert.Equal(t, "1797508800", strings.TrimSpace(string(deadline)))
	pidFile := filepath.Join(dir, "state", "watchdog.pid")
	assert.FileExists(t, pidFile)
	code, out = ciRun(t, sh, dir, "", env, "completed")
	require.Equal(t, 0, code, out)
	assert.NoFileExists(t, pidFile)
}

// A read-only tree an earlier job left in the workspace (mode 555, and one with no bits at all below it) is made
// writable by its owner before the job's checkout, and a symlink to a directory outside the workspace is not followed.
func TestCIRulesStartedUnsealsTheWorkspace(t *testing.T) {
	t.Parallel()
	dir := ciCopy(t, "")
	ws, outside := filepath.Join(t.TempDir(), "ws"), t.TempDir()
	sealed := filepath.Join(ws, "tmp_rejected", "builds")
	locked := filepath.Join(sealed, "locked")
	require.NoError(t, os.MkdirAll(filepath.Join(locked, "deep"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(sealed, "out")))
	for _, d := range []string{filepath.Join(locked, "deep"), locked, sealed, filepath.Dir(sealed)} {
		require.NoError(t, os.Chmod(d, 0o555))
	}
	require.NoError(t, os.Chmod(locked, 0o000))
	require.NoError(t, os.Chmod(outside, 0o555))
	t.Cleanup(func() {
		_ = filepath.WalkDir(ws, func(p string, _ os.DirEntry, _ error) error { return os.Chmod(p, 0o755) })
	}) // ignored: best effort, so TempDir can remove it

	code, out := ciRun(t, ciShells(t)[0], dir, "", []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main", "NOVA_CI_CHAIN_JOB_STARTED=", "GITHUB_WORKSPACE=" + ws}, "started")
	require.Equal(t, 0, code, out)
	assert.NotContains(t, out, "::warning::")
	for _, d := range []string{filepath.Dir(sealed), sealed, locked, filepath.Join(locked, "deep")} {
		fi, err := os.Stat(d)
		require.NoError(t, err)
		want := os.FileMode(0o755) // u+rwx on 555
		if d == locked {
			want = 0o700 // u+rwx on 000: only the owner's bits change
		}
		assert.Equal(t, want, fi.Mode().Perm(), "%s is its owner's again", d)
	}
	fi, err := os.Stat(outside)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o555), fi.Mode().Perm(), "the directory a symlink names, outside the workspace, is untouched")

	code, out = ciRun(t, ciShells(t)[0], dir, "", []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main", "NOVA_CI_CHAIN_JOB_STARTED=", "GITHUB_WORKSPACE=" + filepath.Join(ws, "gone")}, "started")
	assert.Equal(t, 0, code, "a workspace not there yet is no failure: %s", out)
}

// inside says whether a path list holds the directory or a path under it, and not a sibling that shares its prefix.
func TestCIRulesInsideTheWorkspace(t *testing.T) {
	t.Parallel()
	sh := ciShells(t)[0]
	for _, tc := range []struct {
		in   string
		want int
	}{
		{"", 1},
		{"/w/repo\n", 0},
		{"/tmp\n/w/repo/sub\n", 0},
		{"/w/repo2\n/w\n", 1},
	} {
		code, _ := ciRun(t, sh, ciRulesDir, tc.in, nil, "inside", "/w/repo/")
		assert.Equal(t, tc.want, code, "inside /w/repo/ < %q", tc.in)
	}
}

// Lock-file times are fixed instants, never the clock: oldLock is far past any age limit, newLock is in the future, so
// it is younger than any limit however long the test takes.
var (
	oldLock = time.Unix(1000, 0)
	newLock = time.Unix(4_000_000_000, 0)
)

// lockFile writes an empty file at path (directories made) with the given modification time.
func lockFile(t *testing.T, path string, at time.Time) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	require.NoError(t, os.Chtimes(path, at, at))
}

// unlockRun runs the unlock verb over ws with the git process listing read from the file listing (a name that is not
// there is a listing that failed), and env added. The real process table is never read: started passes git_paths, and
// the verb is the only way a listing is given.
func unlockRun(t *testing.T, ws, listing string, env ...string) (int, string) {
	t.Helper()
	return ciRun(t, ciShells(t)[0], ciCopy(t, ""), "", env, "unlock", ws, listing)
}

// noGit is a listing in which no git process works anywhere.
func noGit(t *testing.T) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "git-paths")
	require.NoError(t, os.WriteFile(f, []byte("/elsewhere\n"), 0o644))
	return f
}

// The stale lock files a killed git left in the workspace's .git directories (its own, and a repository checked out two
// levels down) are removed before the job's checkout, a line each; a young lock, and the source lock files at the
// workspace root (Cargo.lock, package-lock.json, yarn.lock, flake.lock), stay.
func TestCIRulesStartedRemovesStaleGitLocks(t *testing.T) {
	t.Parallel()
	ws := filepath.Join(t.TempDir(), "ws")
	stale := []string{
		filepath.Join(ws, ".git", "info", "sparse-checkout.lock"),
		filepath.Join(ws, ".git", "index.lock"),
		filepath.Join(ws, "libs", "dep", ".git", "refs", "heads", "main.lock"),
	}
	for _, f := range stale {
		lockFile(t, f, oldLock)
	}
	young := filepath.Join(ws, ".git", "HEAD.lock")
	lockFile(t, young, newLock)
	var source []string
	for _, n := range []string{"Cargo.lock", "package-lock.json", "yarn.lock", "flake.lock", filepath.Join("build", "cargo.lock")} {
		source = append(source, filepath.Join(ws, n))
		lockFile(t, source[len(source)-1], oldLock)
	}

	code, out := unlockRun(t, ws, noGit(t))
	require.Equal(t, 0, code, out)
	assert.NotContains(t, out, "::warning::")
	for _, f := range stale {
		assert.NoFileExists(t, f)
		assert.Contains(t, out, "removed a lock left by a git that was killed: "+f)
	}
	assert.FileExists(t, young, "a lock younger than the age limit stays")
	assert.NotContains(t, out, young)
	for _, f := range source {
		assert.FileExists(t, f, "a source lock file outside .git stays")
	}
}

// A lock a git process may be using stays, with a warning: one working in the workspace (by its working directory,
// a file it holds open, or its GIT_DIR, all of which the listing carries as physical paths), and any lock when the
// listing fails.
func TestCIRulesStartedKeepsLocksAGitMayHold(t *testing.T) {
	t.Parallel()
	for name, listing := range map[string]func(ws string) string{
		"a git holds the lock open":     func(ws string) string { return filepath.Join(ws, ".git", "index.lock") },
		"a git works in a subdirectory": func(ws string) string { return filepath.Join(ws, "src") },
		"the listing failed":            func(string) string { return "" },
	} {
		ws := filepath.Join(t.TempDir(), "ws")
		lock := filepath.Join(ws, ".git", "index.lock")
		lockFile(t, lock, oldLock)
		phys, err := filepath.EvalSymlinks(ws)
		require.NoError(t, err)
		f := filepath.Join(t.TempDir(), "git-paths")
		if p := listing(phys); p != "" {
			require.NoError(t, os.WriteFile(f, []byte("/elsewhere\n"+p+"\n"), 0o644))
		}

		code, out := unlockRun(t, ws, f)
		require.Equal(t, 0, code, "%s: %s", name, out)
		assert.FileExists(t, lock, name)
		assert.Contains(t, out, "::warning::CI rule: stale git lock files are in", name)
		assert.NotContains(t, out, "removed a lock", name)
	}
}

// A path a job chose cannot steer the removal: a newline in a lock's path never names another file, a name that looks
// like a workflow command is printed harmless, and a symlinked .git or *.lock is neither followed nor removed.
func TestCIRulesStartedUnlockIsSafeFromCraftedPaths(t *testing.T) {
	t.Parallel()
	ws := filepath.Join(t.TempDir(), "ws")
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o644))
	crafted := filepath.Join(ws, ".git", "a\n"+victim+"\nx.lock") // the lines a split list would read: .../a, victim, x.lock
	lockFile(t, crafted, oldLock)
	command := filepath.Join(ws, ".git", "::error::pwned.lock")
	lockFile(t, command, oldLock)

	linkedDir := filepath.Join(outside, "dotgit")
	lockFile(t, filepath.Join(linkedDir, "index.lock"), oldLock)
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "dep"), 0o755))
	require.NoError(t, os.Symlink(linkedDir, filepath.Join(ws, "dep", ".git")))
	target := filepath.Join(outside, "target.lock")
	lockFile(t, target, oldLock)
	link := filepath.Join(ws, ".git", "link.lock")
	require.NoError(t, os.Symlink(target, link))

	code, out := unlockRun(t, ws, noGit(t))
	require.Equal(t, 0, code, out)
	assert.FileExists(t, victim, "a newline in a lock's path named no other file")
	assert.NoFileExists(t, crafted, "the crafted lock itself is a stale lock and goes")
	assert.NoFileExists(t, command)
	for _, l := range strings.Split(out, "\n") {
		assert.False(t, strings.HasPrefix(l, "::") && !strings.HasPrefix(l, "::warning::CI rule: "), "a line the runner reads as a command: %q", l)
		assert.NotContains(t, l, "::error::", "a file name printed as a workflow command")
	}
	assert.FileExists(t, filepath.Join(linkedDir, "index.lock"), "a symlinked .git is not followed")
	_, err := os.Lstat(link)
	assert.NoError(t, err, "a *.lock symlink is not removed")
	assert.FileExists(t, target, "nor is what it names")
}

// The age guard holds whatever NOVA_CI_LOCK_AGE_MIN says: a value that is not whole minutes (-5, which turns -mmin off
// on BSD find, or text) is warned and the default kept, so a lock just written stays; whole minutes are taken.
func TestCIRulesUnlockAgeIsWholeMinutesOnly(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"-5", "+0", "2m", "1 -o -true"} {
		ws := filepath.Join(t.TempDir(), "ws")
		fresh := filepath.Join(ws, ".git", "index.lock")
		require.NoError(t, os.MkdirAll(filepath.Dir(fresh), 0o755))
		require.NoError(t, os.WriteFile(fresh, nil, 0o644)) // written now: younger than the default 2 minutes
		code, out := unlockRun(t, ws, noGit(t), "NOVA_CI_LOCK_AGE_MIN="+v)
		require.Equal(t, 0, code, "%q: %s", v, out)
		assert.Contains(t, out, "::warning::CI rule: NOVA_CI_LOCK_AGE_MIN=", v)
		assert.FileExists(t, fresh, "NOVA_CI_LOCK_AGE_MIN=%q kept the default age guard", v)
	}
	ws := filepath.Join(t.TempDir(), "ws")
	stale := filepath.Join(ws, ".git", "index.lock")
	lockFile(t, stale, oldLock)
	code, out := unlockRun(t, ws, noGit(t), "NOVA_CI_LOCK_AGE_MIN=30")
	require.Equal(t, 0, code, out)
	assert.NotContains(t, out, "::warning::")
	assert.NoFileExists(t, stale, "whole minutes are taken")
}

func TestCIRulesChainedHookFailureFailsTheJob(t *testing.T) {
	sh := ciShells(t)[0]
	dir := ciCopy(t, "")
	hook := filepath.Join(t.TempDir(), "hold.sh")
	if err := os.WriteFile(hook, []byte("echo held; exit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out := ciRun(t, sh, dir, "", []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main", "NOVA_CI_CHAIN_JOB_STARTED=" + hook}, "started")
	if code != 3 || !strings.Contains(out, "held") {
		t.Errorf("started with a failing chained hook = %d %q, want 3 and its output", code, out)
	}
}

// A job the watchdog stopped fails at completion with the rule's line; the limit text follows the limit file.
// The job's memory is sampled from its runner's cgroup: cgroup-of reads the caller's cgroup v2 path, and sample keeps
// the larger of the maxima so far and the cgroup's memory.current and memory.stat anon.
func TestCIRulesSampleKeepsTheMaxima(t *testing.T) {
	sh := ciShells(t)[0]
	if code, out := ciRun(t, sh, ciRulesDir, "0::/system.slice/github-runner-o-r-1.service\n", nil, "cgroup-of"); code != 0 || out != "/system.slice/github-runner-o-r-1.service\n" {
		t.Errorf("cgroup-of = %d %q", code, out)
	}
	cg := t.TempDir()
	write := func(cur, anon string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(cg, "memory.current"), []byte(cur+"\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(cg, "memory.stat"), []byte("anon "+anon+"\nfile 9999999\n"), 0o644))
	}
	write("5000", "3000")
	for _, c := range []struct{ peak, anon, want string }{
		{"0", "0", "5000 3000\n"},
		{"7000", "1000", "7000 3000\n"},
		{"1000", "4000", "5000 4000\n"},
	} {
		if code, out := ciRun(t, sh, ciRulesDir, "", nil, "sample", c.peak, c.anon, cg); code != 0 || out != c.want {
			t.Errorf("sample %s %s = %d %q, want %q", c.peak, c.anon, code, out, c.want)
		}
	}
	if code, _ := ciRun(t, sh, ciRulesDir, "", nil, "sample", "0", "0", filepath.Join(cg, "gone")); code == 0 {
		t.Error("sample of a cgroup with no memory.current succeeded; the sampler would never stop")
	}
}

// completed prints the job's MEMORY-PEAK line into its log and the host's ci-jobs log, and a JOB-LOAD line (load and
// nova-reserve holders) for a job over 100 s; neither ever changes the job's result, even when nothing can be read or
// written.
func TestCIRulesCompletedPrintsTheMeasurement(t *testing.T) {
	sh := ciShells(t)[0]
	dir := ciCopy(t, "")
	state := filepath.Join(dir, "state")
	require.NoError(t, os.MkdirAll(state, 0o755))
	reserve := filepath.Join(t.TempDir(), "reserve")
	require.NoError(t, os.WriteFile(reserve, []byte("#!/bin/sh\necho 'capacity=2 set_by_pid=1'\necho 'slot1 held pid=7 since=x why=fix-a cmd=make'\necho 'slot2 held pid=8 since=x why=hunt-b cmd=test'\necho 'slot3 free'\necho 'all held pid=9 since=x why=excl-c cmd=bench # the exclusive lock'\n"), 0o755))
	log := filepath.Join(t.TempDir(), "ci-jobs.log")
	env := []string{"NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_JOBS_LOG=" + log, "NOVA_CI_RESERVE=" + reserve,
		"RUNNER_NAME=h-1", "GITHUB_REPOSITORY=o/r", "GITHUB_WORKFLOW=CI", "GITHUB_JOB=unit", "GITHUB_RUN_ID=42"}

	require.NoError(t, os.WriteFile(filepath.Join(state, "job.start"), []byte("1\n"), 0o644)) // long ago: over 100 s
	require.NoError(t, os.WriteFile(filepath.Join(state, "mem"), []byte("3221225472 2147483648\n"), 0o644))
	code, out := ciRun(t, sh, dir, "", env, "completed")
	assert.Equal(t, 0, code, out)
	assert.Regexp(t, `MEMORY-PEAK host=\S+ runner=h-1 repo=o/r workflow="CI" job=unit run=42 secs=\d+ peak_mib=3072 anon_mib=2048\n`, out)
	assert.Regexp(t, `JOB-LOAD host=\S+ runner=h-1 .* load1=\S+ holders=3 why=fix-a,hunt-b,excl-c\n`, out)
	b, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(b), "\n"), "both lines are in the host's log")
	assert.NoFileExists(t, filepath.Join(state, "mem"))
	assert.NoFileExists(t, filepath.Join(state, "job.start"))

	// garbage in the state, an unwritable log, no nova-reserve: the job's result is untouched
	require.NoError(t, os.WriteFile(filepath.Join(state, "job.start"), []byte("not-a-time\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(state, "mem"), []byte("x y\n"), 0o644))
	bad := []string{"NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_JOBS_LOG=/dev/null/nope/ci-jobs.log", "NOVA_CI_RESERVE=/nonexistent"}
	code, out = ciRun(t, sh, dir, "", bad, "completed")
	assert.Equal(t, 0, code, out)
	assert.NotContains(t, out, "::error::")

	// a failing chained hook still decides the result, as before
	hook := filepath.Join(t.TempDir(), "hook.sh")
	require.NoError(t, os.WriteFile(hook, []byte("exit 3\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(state, "job.start"), []byte("1\n"), 0o644))
	code, _ = ciRun(t, sh, dir, "", []string{"NOVA_CI_CHAIN_JOB_COMPLETED=" + hook, "NOVA_CI_JOBS_LOG=" + log, "NOVA_CI_RESERVE=" + reserve}, "completed")
	assert.Equal(t, 3, code)
}

func TestCIRulesCompletedFailsAStoppedJob(t *testing.T) {
	for _, sh := range ciShells(t) {
		for limit, text := range map[string]string{"": "2m", "90": "90s"} {
			dir := ciCopy(t, limit)
			env := []string{"NOVA_CI_CHAIN_JOB_COMPLETED="}
			if code, out := ciRun(t, sh, dir, "", env, "completed"); code != 0 || strings.Contains(out, "::error::") {
				t.Errorf("%s completed with no watchdog fired = %d %q, want 0", sh.name, code, out)
			}
			if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "state", "fired"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			code, out := ciRun(t, sh, dir, "", env, "completed")
			want := "::error::CI rule: per-commit jobs finish in " + text + "; move longer work to a nightly (schedule) workflow"
			if code == 0 || !strings.Contains(out, want) {
				t.Errorf("%s completed after the watchdog fired = %d %q, want a failure with %q", sh.name, code, out, want)
			}
			if _, err := os.Stat(filepath.Join(dir, "state", "fired")); err == nil {
				t.Errorf("%s completed left the fired marker for the next job", sh.name)
			}
		}
	}
}

// A verdict an earlier job left (its runner died before the completed hook) never fails the next job.
func TestCIRulesStartedForgetsAnEarlierVerdict(t *testing.T) {
	for _, sh := range ciShells(t) {
		dir := ciCopy(t, "")
		if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state", "fired"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		env := []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main", "NOVA_CI_CHAIN_JOB_STARTED=", "NOVA_CI_CHAIN_JOB_COMPLETED="}
		if code, out := ciRun(t, sh, dir, "", env, "started"); code != 0 {
			t.Fatalf("%s started = %d %q", sh.name, code, out)
		}
		if code, out := ciRun(t, sh, dir, "", env, "completed"); code != 0 || strings.Contains(out, "::error::") {
			t.Errorf("%s completed after a stale verdict = %d %q, want 0", sh.name, code, out)
		}
	}
}

// A refused job-started hook ends Runner.Worker inside a real runner (or NOVA_CI_WORKER_PID in tests) so workflow
// steps with if: always() cannot run, while preserving a chained hook's exit code and never touching processes outside
// a runner's .nova-ci-rules directory.
func TestCIRulesStartedRefusalKillsScopedRunnerWorker(t *testing.T) {
	for _, sh := range ciShells(t) {
		dir := ciCopy(t, "")
		// 1. Disallowed push kills NOVA_CI_WORKER_PID.
		w1 := exec.Command("sleep", "60")
		require.NoError(t, w1.Start())
		t.Cleanup(func() { _ = w1.Process.Kill(); _ = w1.Wait() })
		code, out := ciRun(t, sh, dir, "", []string{
			"GITHUB_EVENT_NAME=push",
			"GITHUB_REF=refs/heads/sprint/v2-review/c1",
			"NOVA_CI_CHAIN_JOB_STARTED=",
			"NOVA_CI_WORKER_PID=" + strconv.Itoa(w1.Process.Pid),
		}, "started")
		assert.Equal(t, 1, code, "%s: %s", sh.name, out)
		assert.Error(t, w1.Wait(), "%s: disallowed push must kill Runner.Worker", sh.name)

		// 2. Failing chained hook kills NOVA_CI_WORKER_PID and preserves its exit code.
		w2 := exec.Command("sleep", "60")
		require.NoError(t, w2.Start())
		t.Cleanup(func() { _ = w2.Process.Kill(); _ = w2.Wait() })
		hook := filepath.Join(t.TempDir(), "fail.sh")
		require.NoError(t, os.WriteFile(hook, []byte("echo chain-denied; exit 7\n"), 0o755))
		code, out = ciRun(t, sh, dir, "", []string{
			"GITHUB_EVENT_NAME=schedule",
			"GITHUB_REF=refs/heads/main",
			"NOVA_CI_CHAIN_JOB_STARTED=" + hook,
			"NOVA_CI_WORKER_PID=" + strconv.Itoa(w2.Process.Pid),
		}, "started")
		assert.Equal(t, 7, code, "%s: %s", sh.name, out)
		assert.Contains(t, out, "chain-denied")
		assert.Error(t, w2.Wait(), "%s: failing chained hook must kill Runner.Worker", sh.name)

		// 3. Outside .nova-ci-rules (no NOVA_CI_WORKER_PID), measure_start spawns no sampler in a temp dir.
		cg := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(cg, "memory.current"), []byte("1024\n"), 0o644))
		code, _ = ciRun(t, sh, dir, "", []string{
			"GITHUB_EVENT_NAME=schedule",
			"GITHUB_REF=refs/heads/main",
			"NOVA_CI_CHAIN_JOB_STARTED=",
			"NOVA_CI_CGROUP=" + cg,
		}, "started")
		assert.Equal(t, 0, code)
		assert.NoFileExists(t, filepath.Join(dir, "state", "sampler.pid"), "%s: non-runner dir must not spawn a sampler", sh.name)
	}
}

// A refusal is said where it can be read after the kill that takes the step's log: the ::error:: line on stdout, one
// line in state/refused.log naming the run, the job and why, and the exit unchanged (12-18..12-22: main's nexus nightly
// was refused every night with nothing on GitHub to say why). A failing chained hook is announced and recorded too.
func TestCIRulesRefusalIsRecorded(t *testing.T) {
	for _, sh := range ciShells(t) {
		if sh.ext != ".sh" {
			continue
		}
		dir := ciCopy(t, "")
		ids := []string{"GITHUB_REPOSITORY=o/r", "GITHUB_RUN_ID=42", "GITHUB_RUN_ATTEMPT=1", "GITHUB_JOB=build", "NOVA_CI_CHAIN_JOB_STARTED="}
		code, out := ciRun(t, sh, dir, "", append([]string{"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/card/x"}, ids...), "started")
		assert.Equal(t, 1, code, "%s: %s", sh.name, out)
		assert.Contains(t, out, "::error::CI rule: push CI runs only on")
		b, err := os.ReadFile(filepath.Join(dir, "state", "refused.log"))
		require.NoError(t, err, "%s: a refusal writes state/refused.log", sh.name)
		assert.Regexp(t, `^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ refused repo=o/r run=42/1 job=build event=push ref=refs/heads/card/x workflow=\?: push CI runs only on `, string(b))

		hook := filepath.Join(t.TempDir(), "fail.sh")
		require.NoError(t, os.WriteFile(hook, []byte("exit 7\n"), 0o755))
		env := append([]string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main"}, ids...)
		code, out = ciRun(t, sh, dir, "", append(env, "NOVA_CI_CHAIN_JOB_STARTED="+hook), "started")
		assert.Equal(t, 7, code, "%s: %s", sh.name, out)
		assert.Contains(t, out, "::error::CI rule: the chained job-started hook "+hook+" exited 7")
		b, err = os.ReadFile(filepath.Join(dir, "state", "refused.log"))
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		require.Len(t, lines, 2, "%s: one line per refusal, appended", sh.name)
		assert.Contains(t, lines[1], "event=schedule ref=refs/heads/main workflow=?: the chained job-started hook "+hook+" exited 7")
	}
}

// NOVA_CI_REFUSE_PAUSE holds the kill so the runner can send the ::error:: annotation first; the worker still ends.
func TestCIRulesRefusalPausesBeforeTheKill(t *testing.T) {
	for _, sh := range ciShells(t) {
		if sh.ext != ".sh" {
			continue
		}
		dir := ciCopy(t, "")
		w := exec.Command("sleep", "60")
		require.NoError(t, w.Start())
		t.Cleanup(func() { _ = w.Process.Kill(); _ = w.Wait() })
		start := time.Now()
		code, out := ciRun(t, sh, dir, "", []string{
			"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/card/x", "NOVA_CI_CHAIN_JOB_STARTED=",
			"NOVA_CI_WORKER_PID=" + strconv.Itoa(w.Process.Pid), "NOVA_CI_REFUSE_PAUSE=1",
		}, "started")
		assert.Equal(t, 1, code, "%s: %s", sh.name, out)
		assert.GreaterOrEqual(t, time.Since(start), time.Second, "%s: the kill waits NOVA_CI_REFUSE_PAUSE", sh.name)
		assert.Error(t, w.Wait(), "%s: the refusal still ends Runner.Worker", sh.name)
	}
}

// The refusal line is one line of printable text whatever the job's names carry (a workflow ref with a newline or an
// escape), so a job cannot forge a second line in state/refused.log or the system log.
func TestCIRulesRefusalLineIsSanitised(t *testing.T) {
	for _, sh := range ciShells(t) {
		if sh.ext != ".sh" {
			continue
		}
		dir := ciCopy(t, "")
		code, out := ciRun(t, sh, dir, "", []string{
			"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/card/x", "NOVA_CI_CHAIN_JOB_STARTED=",
			"GITHUB_WORKFLOW_REF=o/r/.github/workflows/a.yml\n2026-01-01T00:00:00Z refused forged\x1b[31m@refs/heads/main",
		}, "started")
		assert.Equal(t, 1, code, "%s: %s", sh.name, out)
		b, err := os.ReadFile(filepath.Join(dir, "state", "refused.log"))
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		require.Len(t, lines, 1, "%s: one refusal is one line: %q", sh.name, b)
		assert.Contains(t, lines[0], "workflow=o/r/.github/workflows/a.yml?2026-01-01T00:00:00Z refused forged?[31m@refs/heads/main: push CI runs only on")
	}
}

// A signal that ends the hook during the pause still kills Runner.Worker first (else the refused job's always() steps
// would run), and is taken at once rather than after the pause.
func TestCIRulesRefusalSignalDuringThePauseKillsTheWorker(t *testing.T) {
	for _, sh := range ciShells(t) {
		if sh.ext != ".sh" {
			continue
		}
		dir := ciCopy(t, "")
		w := exec.Command("sleep", "60")
		require.NoError(t, w.Start())
		t.Cleanup(func() { _ = w.Process.Kill(); _ = w.Wait() })
		argv := sh.argv(filepath.Join(dir, "nova-ci-rules"+sh.ext), "started")
		hook := exec.Command(argv[0], argv[1:]...)
		hook.Env = append(os.Environ(), "GITHUB_WORKSPACE=", "GITHUB_EVENT_PATH=", "GITHUB_WORKFLOW_REF=",
			"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/card/x", "NOVA_CI_CHAIN_JOB_STARTED=",
			"NOVA_CI_WORKER_PID="+strconv.Itoa(w.Process.Pid), "NOVA_CI_REFUSE_PAUSE=20")
		require.NoError(t, hook.Start())
		// the pause has begun once the refusal is recorded
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "state", "refused.log")); err == nil {
				break
			}
			require.True(t, time.Now().Before(deadline), "%s: no refusal recorded", sh.name)
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		start := time.Now()
		require.NoError(t, hook.Process.Signal(syscall.SIGTERM))
		err := hook.Wait()
		assert.Less(t, time.Since(start), 5*time.Second, "%s: the signal is taken at once, not after the pause", sh.name)
		var ee *exec.ExitError
		require.ErrorAs(t, err, &ee, "%s: the hook exits non-zero", sh.name)
		assert.Error(t, w.Wait(), "%s: Runner.Worker is killed even when the hook is signalled during the pause", sh.name)
	}
}
