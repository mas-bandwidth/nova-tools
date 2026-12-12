package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A runner login of its own (Linux and macOS) proves, as itself, that it can run each command of the shared SDK: the
// SDK is the fleet login's, so a tool left closed to other logins (mini-m5, 2026-12-12: dotnet-10.0.403 at 0700) fails
// the github-runners run by name rather than every job that needs it.
func TestRunnerLoginRunsTheSharedSDKAsItself(t *testing.T) {
	t.Parallel()
	const name = "the runner login can run each command in the shared SDK, as that login"
	for _, file := range []string{"unix-login.yml", "macos-login.yml"} {
		tasks := roleTaskFile(t, file)
		task := runnerTask(t, tasks, name)
		assert.Equal(t, true, task["become"], file)
		assert.Equal(t, "{{ github_runner_user }}", task["become_user"], "%s: as the runner login, so its own permissions count", file)
		sh := asText(task["ansible.builtin.shell"])
		assert.Contains(t, sh, `bin={{ (nova_shared_dir ~ '/sdk/bin') | quote }}`, file)
		assert.Contains(t, asText(task["failed_when"]), "select('match', '^(CLOSED|DANGLING|EMPTY) ')", "%s: a closed, dangling or empty bin fails the run", file)
		assert.Equal(t, false, task["changed_when"], file)
		assert.Equal(t, false, task["check_mode"], "%s: a read, so --check runs it too", file)
		assert.Contains(t, asText(task["when"]), "github_runner_shared_sdk.stat.isdir", file)
		assert.Contains(t, asText(task["when"]), "'ABSENT' in github_runner_existing.stdout", "%s: not before the login exists", file)
		assert.Less(t, taskIndex(tasks, "the runner login's ~/sdk names it"), taskIndex(tasks, name), "%s: after its ~/sdk names the shared SDK", file)
		runRunnerSDKCheck(t, file, sh)
	}
}

// runRunnerSDKCheck runs the check's script, as this test's login, on temp trees: an open bin passes, a closed one,
// an empty one, a dangling link and a command this login cannot execute are each named.
func runRunnerSDKCheck(t *testing.T, file, sh string) {
	t.Helper()
	run := func(bin string) []string {
		out, err := exec.Command("/bin/sh", "-c", strings.ReplaceAll(sh, "{{ (nova_shared_dir ~ '/sdk/bin') | quote }}", "'"+bin+"'")).CombinedOutput()
		require.NoError(t, err, "%s: %s", file, out)
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	tmp := t.TempDir()
	tool := filepath.Join(tmp, "go1.26.12", "go")
	require.NoError(t, os.MkdirAll(filepath.Dir(tool), 0o755))
	require.NoError(t, os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755))

	open := filepath.Join(tmp, "open")
	require.NoError(t, os.Mkdir(open, 0o755))
	require.NoError(t, os.Symlink(tool, filepath.Join(open, "go")))
	assert.Equal(t, []string{"CHECKED 1"}, run(open), "%s: an open bin passes", file)

	empty := filepath.Join(tmp, "empty")
	require.NoError(t, os.Mkdir(empty, 0o755))
	assert.Equal(t, []string{"EMPTY " + empty, "CHECKED 0"}, run(empty), "%s: nothing to check is not a pass", file)

	dangling := filepath.Join(tmp, "dangling")
	require.NoError(t, os.Mkdir(dangling, 0o755))
	require.NoError(t, os.Symlink(filepath.Join(tmp, "gone", "go"), filepath.Join(dangling, "go")))
	assert.Equal(t, []string{"DANGLING " + filepath.Join(dangling, "go") + " -> " + filepath.Join(tmp, "gone", "go") + " (gone, or closed to this login)", "CHECKED 1"}, run(dangling), file)

	plain := filepath.Join(tmp, "plain")
	require.NoError(t, os.Mkdir(plain, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plain, "noexec"), []byte("x"), 0o644))
	assert.Equal(t, []string{"CLOSED " + filepath.Join(plain, "noexec"), "CHECKED 1"}, run(plain), "%s: a plain file is named once, without an arrow", file)

	if os.Geteuid() == 0 {
		return // root reads and enters a closed directory; the rest needs an ordinary login
	}
	closed := filepath.Join(tmp, "closed")
	require.NoError(t, os.Mkdir(closed, 0o755))
	require.NoError(t, os.Symlink(tool, filepath.Join(closed, "go")))
	require.NoError(t, os.Chmod(closed, 0o000))
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	assert.Equal(t, []string{"CLOSED " + closed}, run(closed), "%s: a bin this login cannot enter fails, not CHECKED 0", file)
}

// sdk-toolchain opens what an installer left closed in the shared SDK (never NuGet's user config), before the check
// that proves it, and the extra .NET SDK's unpack no longer closes the dotnet directory.
func TestSDKToolchainSharedSDKIsOpenToOtherLogins(t *testing.T) {
	t.Parallel()
	link := taskFileOf(t, sdkToolchainRole+"/tasks/link.yml")
	open := runnerTask(t, link, "nothing in the shared SDK is closed to other logins")
	sh := asText(open["ansible.builtin.shell"])
	assert.Contains(t, sh, `-path "$d/dotnet-home/.nuget" -prune`)
	assert.Contains(t, sh, `-exec chmod o+rX {} +`)
	assert.NotContains(t, open, "become", "the SDK is the login's")
	assert.Less(t, taskIndex(link, "nothing in the shared SDK is closed to other logins"), taskIndex(link, "everything in the shared SDK is readable by other logins"))

	dotnet := taskFileOf(t, sdkToolchainRole+"/tasks/dotnet.yml")
	unpack := asText(runnerTask(t, dotnet, "each missing SDK unpacked beside the dotnet directory's own")["ansible.builtin.shell"].(map[string]any)["cmd"])
	assert.Less(t, strings.Index(unpack, `chmod 0755 "$stage"`), strings.Index(unpack, `cp -Rp "$stage/." "$home/"`), "the stage is opened before cp -p copies its mode")
}
