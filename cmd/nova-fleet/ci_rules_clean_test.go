//go:build functional

package main

// The CI rules' job-end cleanup (clean-workspace) and build slots (build-slots, build-repos): README "CI rules",
// roles/github-runner/files/ci-rules/nova-ci-rules.sh clean_job and build_slot. sh only: the .ps1 hooks have neither.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ciRunner lays out a runner directory as the GitHub runner does: <runner>/.nova-ci-rules (the hooks, as apply puts
// them) and <runner>/_work. It returns the hook directory and the physical _work.
func ciRunner(t *testing.T, settings map[string]string) (hooks, work string) {
	t.Helper()
	src := ciCopy(t, "")
	root, err := filepath.EvalSymlinks(t.TempDir()) // macOS: /var is a link to /private/var
	require.NoError(t, err)
	hooks = filepath.Join(root, ".nova-ci-rules")
	require.NoError(t, os.Rename(src, hooks))
	work = filepath.Join(root, "_work")
	require.NoError(t, os.MkdirAll(filepath.Join(work, "_temp"), 0o755))
	for k, v := range settings {
		require.NoError(t, os.WriteFile(filepath.Join(hooks, k), []byte(v+"\n"), 0o644))
	}
	return hooks, work
}

func writeTree(t *testing.T, files ...string) {
	t.Helper()
	for _, f := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(f), 0o755))
		require.NoError(t, os.WriteFile(f, []byte("x\n"), 0o644))
	}
}

func TestCIRulesCleanable(t *testing.T) {
	sh := ciShells(t)[0]
	dir := ciCopy(t, "")
	w := "/r/_work"
	for _, c := range []struct {
		kind, d string
		ok      bool
	}{
		{"workspace", "/r/_work/nexus/nexus", true},
		{"workspace", "/r/_work/nexus/nexus/", true},
		{"workspace", "/r/_work/a/b/c", true},
		{"workspace", "/r/_work/nexus", false}, // the repository's directory: its build caches live there
		{"workspace", "/r/_work", false},
		{"workspace", "/r/_work/_actions/x", false},
		{"workspace", "/r/_work/_tool/go", false},
		{"workspace", "/r/_work/_temp/x", false},
		{"workspace", "/r/_work/nexus/_PipelineMapping", false},
		{"workspace", "/r/_workx/a/b", false},
		{"workspace", "/r/other/a/b", false},
		{"workspace", "/r/_work/a/../../etc", false},
		{"workspace", "/r/_work/a/./b", false},
		{"workspace", "r/_work/a/b", false},
		{"workspace", "/", false},
		{"temp", "/r/_work/_temp", true},
		{"temp", "/r/_work/_temp/x", false},
		{"temp", "/tmp", false},
		{"other", "/r/_work/a/b", false},
	} {
		code, out := ciRun(t, sh, dir, "", nil, "cleanable", c.kind, c.d, w)
		assert.Equal(t, c.ok, code == 0, "cleanable %s %s = %d %q", c.kind, c.d, code, out)
		if !c.ok {
			assert.NotEmpty(t, strings.TrimSpace(out), "a refusal says why: %s %s", c.kind, c.d)
		}
	}
}

// With clean-workspace on, the completed hook empties the job's workspace and temp directory, read-only trees too,
// removes a symlink and never what it names, leaves the build cache a workflow keeps beside the workspace, and the
// runner's own _actions; with it off, nothing is removed.
func TestCIRulesCompletedEmptiesTheWorkspace(t *testing.T) {
	sh := ciShells(t)[0]
	for _, on := range []bool{true, false} {
		setting := map[string]string{"clean-workspace": "off"}
		if on {
			setting["clean-workspace"] = "on"
		}
		hooks, work := ciRunner(t, setting)
		ws := filepath.Join(work, "nexus", "nexus")
		temp := filepath.Join(work, "_temp")
		outside := t.TempDir()
		writeTree(t, filepath.Join(ws, ".git", "HEAD"), filepath.Join(ws, "src", "a.c"), filepath.Join(ws, "build", "o", "a.o"),
			filepath.Join(work, "nexus", "v2-build", "keep.o"), filepath.Join(work, "_actions", "checkout", "action.yml"),
			filepath.Join(temp, "job.sh"), filepath.Join(temp, "_runner_file_commands", "add_path_1"), filepath.Join(outside, "precious"))
		require.NoError(t, os.Symlink(outside, filepath.Join(ws, "out")))
		require.NoError(t, os.Symlink(filepath.Join(outside, "precious"), filepath.Join(ws, "src", "link")))
		sealed := filepath.Join(ws, "build", "o")
		require.NoError(t, os.Chmod(sealed, 0o555))
		require.NoError(t, os.Chmod(filepath.Join(ws, "build"), 0o555))
		t.Cleanup(func() {
			_ = filepath.WalkDir(work, func(p string, _ os.DirEntry, _ error) error { return os.Chmod(p, 0o755) })
		}) // ignored: best effort, so TempDir can remove it

		code, out := ciRun(t, sh, hooks, "", []string{"NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_RESERVE=/nonexistent",
			"GITHUB_WORKSPACE=" + ws, "RUNNER_TEMP=" + temp}, "completed")
		require.Equal(t, 0, code, out)
		assert.NotContains(t, out, "::warning::")
		left, err := os.ReadDir(ws)
		require.NoError(t, err)
		tleft, err := os.ReadDir(temp)
		require.NoError(t, err)
		if on {
			assert.Empty(t, left, "the workspace is emptied")
			require.Len(t, tleft, 1, "the temp directory is emptied but for the runner's own")
			assert.Equal(t, "_runner_file_commands", tleft[0].Name())
			assert.Contains(t, out, "CI rule: emptied the job's workspace "+ws)
			assert.DirExists(t, ws, "the workspace itself stays")
		} else {
			assert.NotEmpty(t, left)
			assert.NotEmpty(t, tleft)
			assert.NotContains(t, out, "emptied")
		}
		assert.FileExists(t, filepath.Join(outside, "precious"), "what a symlink names is never removed")
		assert.FileExists(t, filepath.Join(work, "nexus", "v2-build", "keep.o"), "a build cache beside the workspace stays")
		assert.FileExists(t, filepath.Join(work, "_actions", "checkout", "action.yml"), "the runner's own directories stay")
	}
}

// A workspace the hook may not empty is left with a warning, and the job's result is unchanged.
func TestCIRulesCompletedLeavesWhatIsNotTheJobs(t *testing.T) {
	sh := ciShells(t)[0]
	hooks, work := ciRunner(t, map[string]string{"clean-workspace": "on"})
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	writeTree(t, filepath.Join(elsewhere, "repo", "repo", "f"))
	real := filepath.Join(work, "real", "real")
	writeTree(t, filepath.Join(real, "f"))
	require.NoError(t, os.MkdirAll(filepath.Join(work, "linked"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(elsewhere, "repo", "repo"), filepath.Join(work, "linked", "linked")))
	for _, c := range []struct{ ws, keep, says string }{
		{filepath.Join(elsewhere, "repo", "repo"), filepath.Join(elsewhere, "repo", "repo", "f"), "is not under the runner's"},
		{filepath.Join(work, "linked", "linked"), filepath.Join(elsewhere, "repo", "repo", "f"), "through a symlink"},
		{filepath.Join(work, "real"), filepath.Join(real, "f"), "not its workspace"},
		{work, filepath.Join(real, "f"), "is not under the runner's"},
	} {
		code, out := ciRun(t, sh, hooks, "", []string{"NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_RESERVE=/nonexistent", "GITHUB_WORKSPACE=" + c.ws}, "completed")
		assert.Equal(t, 0, code, out)
		assert.Contains(t, out, "::warning::CI rule: the job's workspace")
		assert.Contains(t, out, c.says, "GITHUB_WORKSPACE=%s", c.ws)
		assert.FileExists(t, c.keep)
	}
	// a failing chained hook still decides the result, and the workspace is still emptied
	hook := filepath.Join(t.TempDir(), "hook.sh")
	require.NoError(t, os.WriteFile(hook, []byte("exit 3\n"), 0o755))
	code, _ := ciRun(t, sh, hooks, "", []string{"NOVA_CI_CHAIN_JOB_COMPLETED=" + hook, "NOVA_CI_RESERVE=/nonexistent", "GITHUB_WORKSPACE=" + real}, "completed")
	assert.Equal(t, 3, code)
	assert.NoFileExists(t, filepath.Join(real, "f"))
}

func TestCIRulesRepoIn(t *testing.T) {
	sh := ciShells(t)[0]
	dir := ciCopy(t, "")
	globs := "robotgamedevelopers/nexus\nmas-bandwidth/* other/x?\n"
	for repo, want := range map[string]bool{
		"robotgamedevelopers/nexus": true, "mas-bandwidth/rocketnet": true, "other/xy": true,
		"robotgamedevelopers/nexus-app": false, "other/x": false, "robotgamedevelopers/inky": false, "": false,
	} {
		code, _ := ciRun(t, sh, dir, globs, nil, "repo-in", repo)
		assert.Equal(t, want, code == 0, "repo-in %q", repo)
	}
}

// Two runners share one build slot (build-slots 1) through the repository's own nova-reserve: the second job's started
// hook waits until the first job's completed hook frees it; a repository not in build-repos takes no slot.
func TestCIRulesBuildSlotsAreShared(t *testing.T) {
	sh := ciShells(t)[0]
	rsv := filepath.Join(t.TempDir(), "nova-reserve")
	out, err := exec.Command("go", "build", "-o", rsv, "../nova-reserve").CombinedOutput()
	require.NoError(t, err, string(out))
	pool := filepath.Join(t.TempDir(), "builds")
	settings := map[string]string{"build-slots": "1", "build-repos": "o/cpp", "build-dir": pool}
	hooksA, _ := ciRunner(t, settings)
	hooksB, _ := ciRunner(t, settings)
	workers := map[int]*exec.Cmd{}
	worker := func() int {
		w := exec.Command("sleep", "120")
		require.NoError(t, w.Start())
		t.Cleanup(func() { _ = w.Process.Kill(); _ = w.Wait() })
		workers[w.Process.Pid] = w
		return w.Process.Pid
	}
	env := func(w int, repo string) []string {
		return []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main", "NOVA_CI_CHAIN_JOB_STARTED=",
			"NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_RESERVE=" + rsv, "NOVA_CI_WORKER_MATCH=sleep", "GITHUB_REPOSITORY=" + repo,
			"GITHUB_JOB=build", "NOVA_CI_WORKER_PID=" + strconv.Itoa(w), "NOVA_CI_JOBS_LOG=" + filepath.Join(t.TempDir(), "log")}
	}
	wa, wb := worker(), worker()

	code, outA := ciRun(t, sh, hooksA, "", env(wa, "o/cpp"), "started")
	require.Equal(t, 0, code, outA)
	assert.Contains(t, outA, "CI rule: holds a build slot")
	assert.FileExists(t, filepath.Join(hooksA, "state", "build-slot.hold"))
	assert.FileExists(t, filepath.Join(hooksA, "state", "build-slot.reserve"))

	// B waits for A's slot
	argv := sh.argv(filepath.Join(hooksB, "nova-ci-rules.sh"), "started")
	b := exec.Command(argv[0], argv[1:]...)
	b.Env = append(append(os.Environ(), "GITHUB_WORKSPACE="), env(wb, "o/cpp")...)
	var bout strings.Builder
	b.Stdout = &bout
	require.NoError(t, b.Start())
	done := make(chan error, 1)
	go func() { done <- b.Wait() }()
	select {
	case err := <-done:
		t.Fatalf("B started while A held the only slot: %v %q", err, bout.String())
	case <-time.After(3 * time.Second):
	}

	// a job of another repository takes no slot and does not wait
	code, outC := ciRun(t, sh, ciCopy(t, ""), "", env(worker(), "o/go"), "started")
	require.Equal(t, 0, code, outC)
	assert.NotContains(t, outC, "build slot")

	code, outA = ciRun(t, sh, hooksA, "", env(wa, "o/cpp"), "completed")
	require.Equal(t, 0, code, outA)
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(hooksA, "state", "build-slot.hold"))
		return os.IsNotExist(err)
	}, 10*time.Second, 200*time.Millisecond, "the holder removes its pid file as it ends")
	select {
	case err := <-done:
		require.NoError(t, err, bout.String())
	case <-time.After(30 * time.Second):
		_ = b.Process.Kill()
		t.Fatalf("B never took the slot A freed: %q", bout.String())
	}
	assert.Contains(t, bout.String(), "CI rule: waiting for one of the 1 build slots")
	assert.Contains(t, bout.String(), "CI rule: holds a build slot")

	// B's worker ends (the job is gone without a completed hook): the hold ends and the slot is free again
	// killed and reaped, as the runner's listener reaps its worker
	require.NoError(t, workers[wb].Process.Kill())
	_ = workers[wb].Wait() // ignored: killed on purpose
	require.Eventually(t, func() bool {
		st, _ := exec.Command(rsv, "status", "--dir", pool).CombinedOutput()
		return strings.Contains(string(st), "free=1/1")
	}, 30*time.Second, 500*time.Millisecond, "the slot is freed when the job's worker is gone")
}

// No nova-reserve on PATH: a warning, and the job starts.
func TestCIRulesBuildSlotWithoutReserve(t *testing.T) {
	sh := ciShells(t)[0]
	hooks, _ := ciRunner(t, map[string]string{"build-slots": "2", "build-repos": "o/*"})
	code, out := ciRun(t, sh, hooks, "", []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main",
		"NOVA_CI_CHAIN_JOB_STARTED=", "NOVA_CI_RESERVE=/nonexistent/nova-reserve", "GITHUB_REPOSITORY=o/r",
		"NOVA_CI_JOBS_LOG=" + filepath.Join(t.TempDir(), "log")}, "started")
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "::warning::CI rule: no nova-reserve on PATH")
}

// apply writes the settings into the hooks directory from its environment, normalised, and refuses what is not sound.
func TestCIRulesApplyWritesTheSettings(t *testing.T) {
	sh := ciShells(t)[0]
	src := ciCopy(t, "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	runner := filepath.Join(root, "o-r-1")
	require.NoError(t, os.MkdirAll(filepath.Join(runner, "bin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(runner, ".env"), []byte("LANG=C\n"), 0o644))
	good := []string{"NOVA_CI_CLEAN_WORKSPACE=TRUE", "NOVA_CI_BUILD_SLOTS=08", "NOVA_CI_BUILD_REPOS=o/a o/b*", "NOVA_CI_BUILD_DIR=/var/lib/nova-ci-builds"}
	code, out := ciRun(t, sh, src, "", good, "apply", "120", "main", runner)
	require.Equal(t, 0, code, out)
	hd := filepath.Join(runner, ".nova-ci-rules")
	ino := func() uint64 {
		fi, err := os.Stat(filepath.Join(hd, "nova-ci-rules.sh"))
		require.NoError(t, err)
		return fi.Sys().(*syscall.Stat_t).Ino
	}
	before := ino()
	b, err := os.ReadFile(filepath.Join(hd, "nova-ci-rules.sh"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(src, "nova-ci-rules.sh"), append(b, []byte("# changed\n")...), 0o755))
	code, out = ciRun(t, sh, src, "", good, "apply", "120", "main", runner)
	require.Equal(t, 0, code, out)
	assert.NotEqual(t, before, ino(), "a changed script is renamed into place, never written over one a hold or watchdog runs")
	for f, want := range map[string]string{"clean-workspace": "on", "build-slots": "8", "build-repos": "o/a o/b*", "build-dir": "/var/lib/nova-ci-builds"} {
		b, err := os.ReadFile(filepath.Join(runner, ".nova-ci-rules", f))
		require.NoError(t, err)
		assert.Equal(t, want+"\n", string(b), f)
	}
	for _, bad := range [][]string{
		{"NOVA_CI_CLEAN_WORKSPACE=maybe"}, {"NOVA_CI_BUILD_SLOTS=1025"}, {"NOVA_CI_BUILD_SLOTS=01025"}, {"NOVA_CI_BUILD_SLOTS=-1"}, {"NOVA_CI_BUILD_SLOTS=2x"},
		{"NOVA_CI_BUILD_REPOS=o/a;rm"}, {"NOVA_CI_BUILD_DIR=rel/dir"}, {"NOVA_CI_BUILD_DIR=/var/lib/../tmp"},
	} {
		code, _ := ciRun(t, sh, src, "", bad, "apply", "120", "main", runner)
		assert.Equal(t, 2, code, "apply with %v", bad)
	}
}

// A sandboxed Linux unit opens the machine's one build-slot pool when slots are on, and not otherwise: /var/tmp is
// each runner's own there, so a pool under it would be one per runner.
func TestRunnerUnitOpensTheBuildSlotPool(t *testing.T) {
	// the template itself, with or without ansible: the entry is optional and only under the slots switch
	b, err := os.ReadFile("roles/github-runner/templates/runner.service.j2")
	require.NoError(t, err)
	assert.Contains(t, string(b), "{% if github_runner_ci_build_slots | int > 0 %}")
	assert.Contains(t, string(b), "ReadWritePaths=-{{ github_runner_ci_build_dir }}\n")
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; the template's text was checked above")
	}
	off, _, _ := renderRunnerUnits(t)
	assert.NotContains(t, off, "nova-ci-builds")
	on, _, _ := renderRunnerUnits(t, "-e", `{"github_runner_env": {"NOVA_CI_BUILD_SLOTS": "2"}}`)
	// optional (-): the unit starts while the pool is missing (made later, or removed), and never crash-loops on it
	assert.Contains(t, on, "ReadWritePaths=-/var/lib/nova-ci-builds\n")
	assert.NotContains(t, on, "ReadWritePaths=/var/lib/nova-ci-builds")
	assert.Contains(t, on, "BindPaths=/runners/o-r-1/_work/_var-tmp:/var/tmp", "the pool is not under the bound /var/tmp")
}

// A job cancelled while its started hook still waits for a slot: the completed hook ends that wait (it ends the waiting
// nova-reserve), the started hook goes on without a slot, and nothing is left holding or waiting.
func TestCIRulesCompletedEndsAWaitingStart(t *testing.T) {
	sh := ciShells(t)[0]
	rsv := filepath.Join(t.TempDir(), "nova-reserve")
	out, err := exec.Command("go", "build", "-o", rsv, "../nova-reserve").CombinedOutput()
	require.NoError(t, err, string(out))
	pool := filepath.Join(t.TempDir(), "builds")
	settings := map[string]string{"build-slots": "1", "build-repos": "o/*", "build-dir": pool}
	hooksA, _ := ciRunner(t, settings)
	hooksB, _ := ciRunner(t, settings)
	worker := func() int {
		w := exec.Command("sleep", "120")
		require.NoError(t, w.Start())
		t.Cleanup(func() { _ = w.Process.Kill(); _ = w.Wait() })
		return w.Process.Pid
	}
	env := func(w int) []string {
		return []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main", "NOVA_CI_CHAIN_JOB_STARTED=",
			"NOVA_CI_CHAIN_JOB_COMPLETED=", "NOVA_CI_RESERVE=" + rsv, "NOVA_CI_WORKER_MATCH=sleep", "GITHUB_REPOSITORY=o/r",
			"GITHUB_JOB=build", "NOVA_CI_WORKER_PID=" + strconv.Itoa(w), "NOVA_CI_JOBS_LOG=" + filepath.Join(t.TempDir(), "log")}
	}
	wa, wb := worker(), worker()
	code, outA := ciRun(t, sh, hooksA, "", env(wa), "started")
	require.Equal(t, 0, code, outA)
	require.Contains(t, outA, "holds a build slot")

	argv := sh.argv(filepath.Join(hooksB, "nova-ci-rules.sh"), "started")
	b := exec.Command(argv[0], argv[1:]...)
	b.Env = append(append(os.Environ(), "GITHUB_WORKSPACE="), env(wb)...)
	var bout syncBuffer
	b.Stdout = &bout
	require.NoError(t, b.Start())
	done := make(chan error, 1)
	go func() { done <- b.Wait() }()
	require.Eventually(t, func() bool { return strings.Contains(bout.String(), "waiting for one of the 1 build slots") },
		15*time.Second, 200*time.Millisecond)

	code, outB := ciRun(t, sh, hooksB, "", env(wb), "completed")
	require.Equal(t, 0, code, outB)
	select {
	case err := <-done:
		require.NoError(t, err, bout.String())
	case <-time.After(30 * time.Second):
		_ = b.Process.Kill()
		t.Fatalf("the waiting started hook never ended: %q", bout.String())
	}
	assert.Contains(t, bout.String(), "no build slot was taken")
	assert.NotContains(t, bout.String(), "holds a build slot")

	code, outA = ciRun(t, sh, hooksA, "", env(wa), "completed")
	require.Equal(t, 0, code, outA)
	require.Eventually(t, func() bool {
		st, _ := exec.Command(rsv, "status", "--dir", pool).CombinedOutput()
		return strings.Contains(string(st), "free=1/1")
	}, 30*time.Second, 500*time.Millisecond, "nothing holds the slot once both jobs are done")
}

// syncBuffer is a strings.Builder safe to read while a process writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
