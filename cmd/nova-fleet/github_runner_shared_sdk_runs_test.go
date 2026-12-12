package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A runner login of its own (Linux and macOS) proves, as itself, that it can run each command of the shared SDK: the
// SDK is the fleet login's, so a tool left closed to other logins (mini-m5, 2026-12-12: dotnet-10.0.403 at 0700) fails
// the github-runners run by name rather than every job that needs it. Its script is run on temp trees in
// TestFunctionalRunnerLoginSDKCheck.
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
	}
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
