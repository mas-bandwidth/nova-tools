package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redis_darwin_play_test.go is the structural half of the redis role on macOS (roles/redis/tasks/darwin.yml): it adopts a
// server another supervisor runs and owns its passwords and users.acl only; it writes no config or unit, never saves,
// reconfigures or restarts the server, and no handler or notify can reach it there.

const redisDarwinFile = "roles/redis/tasks/darwin.yml"

const darwinGuard = "ansible_facts['system'] != 'Darwin'"

func TestRedisOnMacOSManagesOnlyTheACL(t *testing.T) {
	t.Parallel()
	tasks := roleFileTasks(t, "roles/redis/tasks/main.yml")
	inc := taskIndex(tasks, "an existing server on macOS, its users.acl only")
	end := taskIndex(tasks, "nothing else of the role applies on macOS")
	deb := taskIndex(tasks, "a Debian-family machine")
	require.GreaterOrEqual(t, inc, 0)
	assert.Equal(t, inc+1, end)
	assert.Less(t, end, deb)
	assert.Equal(t, "end_host", tasks[end]["ansible.builtin.meta"])
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", asText(tasks[end]["when"]))
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", asText(tasks[inc]["when"]))

	// the modules darwin.yml may use; a template, a unit, a package or a copy is not among them
	allowed := map[string]bool{
		"ansible.builtin.assert": true, "ansible.builtin.stat": true, "ansible.builtin.shell": true, "ansible.builtin.set_fact": true,
		"ansible.builtin.file": true, "ansible.builtin.include_tasks": true, "ansible.builtin.fail": true, "ansible.builtin.debug": true,
	}
	keywords := map[string]bool{
		"name": true, "when": true, "block": true, "args": true, "register": true, "changed_when": true, "failed_when": true,
		"check_mode": true, "vars": true,
	}
	var includes []string
	for _, task := range roleFileTasks(t, redisDarwinFile) {
		for k := range task {
			if !keywords[k] {
				assert.True(t, allowed[k], "darwin.yml %q uses %s", task["name"], k)
			}
		}
		if f, ok := task["ansible.builtin.include_tasks"]; ok {
			includes = append(includes, asText(f))
		}
		if f, ok := task["ansible.builtin.file"].(map[string]any); ok {
			assert.Equal(t, "absent", f["state"], "darwin.yml's only file task removes users.acl.next")
			assert.Contains(t, asText(f["path"]), "/users.acl.next")
		}
	}
	assert.Equal(t, []string{"acl.yml"}, includes, "apply.yml (restart requests) is not run on macOS")
}

// No shell body the macOS path runs may save, rewrite, reconfigure or stop the server, or touch its supervisor.
func TestRedisOnMacOSShellNeverTouchesTheServerProcess(t *testing.T) {
	t.Parallel()
	bad := regexp.MustCompile(`\b(SHUTDOWN|SAVE|BGSAVE|BGREWRITEAOF)\b|CONFIG +(SET|REWRITE)|launchctl|brew +services`)
	for _, f := range []string{redisDarwinFile, "roles/redis/tasks/acl.yml", "roles/redis/tasks/apply.yml"} {
		for _, task := range roleFileTasks(t, f) {
			body := asText(task["ansible.builtin.shell"])
			if m, ok := task["ansible.builtin.shell"].(map[string]any); ok {
				body = asText(m["cmd"])
			}
			assert.Empty(t, bad.FindAllString(body, -1), "%s %q", f, task["name"])
		}
	}
}

// A restart is only ever reached through a notify or a handler; each is guarded off macOS on its own, so --start-at-task
// past the end_host cannot reach one.
func TestRedisRestartIsGuardedOffMacOS(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"roles/redis/tasks/main.yml", "roles/redis/tasks/acl.yml", "roles/redis/tasks/apply.yml", redisDarwinFile} {
		for _, task := range roleFileTasks(t, f) {
			if _, ok := task["notify"]; ok {
				assert.Contains(t, asText(task["when"]), darwinGuard, "%s %q notifies without the macOS guard", f, task["name"])
			}
		}
	}
	handlers := roleFileTasks(t, "roles/redis/handlers/main.yml")
	require.NotEmpty(t, handlers)
	for _, h := range handlers {
		assert.Contains(t, asText(h["when"]), darwinGuard, "handler %q", h["name"])
	}
	tasks := roleFileTasks(t, "roles/redis/tasks/apply.yml")
	stop := taskIndex(tasks, "on macOS the server is never restarted")
	require.GreaterOrEqual(t, stop, 0)
	assert.Less(t, stop, taskIndex(tasks, "request a restart"))
}

// An error from ACL LOAD can quote a users.acl line: its hashes are redacted before it is printed.
func TestRedisACLLoadErrorIsRedacted(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"roles/redis/tasks/apply.yml", redisDarwinFile} {
		for _, task := range roleFileTasks(t, f) {
			body := asText(task["ansible.builtin.shell"])
			if regexp.MustCompile(`ACL LOAD refused`).MatchString(body) {
				assert.Contains(t, body, `s/#[0-9a-f]{64}/#REDACTED/g`, "%s %q", f, task["name"])
			}
		}
	}
}

// Every users.acl the server will read passes the scratch-server check first: before a rendered file is moved in, before
// each ACL LOAD (Linux and macOS), and before a restart (which reads it at startup).
func TestRedisACLIsCheckedBeforeItIsUsed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ file, task, before string }{
		{"roles/redis/tasks/acl.yml", "users.acl from the hashes", "mv \"$t\""},
		{"roles/redis/tasks/apply.yml", "ACL LOAD", "ACL LOAD"},
		{redisDarwinFile, "users.acl.next checked by a scratch server", "ACL LOAD"},
	} {
		body := asText(roleTask(t, c.file, c.task)["ansible.builtin.shell"])
		check := strings.Index(body, "redis_acl_check \"")
		if check < 0 {
			check = strings.Index(body, "redis_acl_check {{")
		}
		require.GreaterOrEqual(t, check, 0, "%s %q runs no scratch check", c.file, c.task)
		assert.Contains(t, body, "{{ redis_acl_check_fn }}")
		assert.Less(t, check, strings.Index(body, c.before), "%s %q: the check comes before %s", c.file, c.task, c.before)
	}
	tasks := roleFileTasks(t, "roles/redis/tasks/checkpoint.yml")
	assert.Contains(t, asText(tasks[0]["name"]), "scratch-server check", "a restart is preceded by the check")
}

// The scratch check cleans up however it ends (a killed task too), and a Linux server is not started from an unchecked
// users.acl.
func TestRedisScratchCheckCleansUpAndPrecedesAStart(t *testing.T) {
	t.Parallel()
	fn := roleTask(t, "roles/redis/tasks/acl.yml", "the scratch-server check")["ansible.builtin.set_fact"].(map[string]any)["redis_acl_check_fn"]
	assert.Contains(t, asText(fn), "redis_acl_check() (", "a subshell, so its trap is its own")
	// cleanup on EXIT only (a bash INT/TERM/HUP trap runs and then carries on); a signal exits, which runs it
	assert.Contains(t, asText(fn), `trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; rm -rf "$t"' EXIT`)
	assert.Contains(t, asText(fn), "set +e", "a caller's errexit would end the EXIT trap before the dir is removed")
	assert.Contains(t, asText(fn), `trap 'exit 1' INT TERM HUP`)
	render := asText(roleTask(t, "roles/redis/tasks/acl.yml", "users.acl from the hashes")["ansible.builtin.shell"])
	assert.Contains(t, render, `trap 'rm -f "$t"' EXIT; trap 'exit 1' INT TERM HUP`)
	assert.Contains(t, render, `trap 'rm -rf "$c"' EXIT; trap 'exit 1' INT TERM HUP`)
	for _, f := range []string{"roles/redis/tasks/acl.yml", redisDarwinFile} {
		for _, task := range roleFileTasks(t, f) {
			body := asText(task["ansible.builtin.shell"])
			if m, ok := task["ansible.builtin.set_fact"].(map[string]any); ok {
				body = asText(m["redis_acl_check_fn"])
			}
			assert.NotRegexp(t, `trap '[^']*(rm|mv|kill)[^']*' [A-Z ]*(INT|TERM|HUP)`, body, "%s %q: cleanup on a signal trap carries on", f, task["name"])
		}
	}

	tasks := roleFileTasks(t, "roles/redis/tasks/main.yml")
	check := taskIndex(tasks, "users.acl passes the scratch-server check before the server starts")
	require.GreaterOrEqual(t, check, 0)
	assert.Less(t, check, taskIndex(tasks, "enabled and running"))
	assert.Contains(t, asText(tasks[check]["ansible.builtin.shell"]), "redis_acl_check {{ nova_redis_dir }}/users.acl")
}

// The scratch check's temp dirs follow TMPDIR: a CI runner's wall may have no /tmp (it sets TMPDIR instead).
func TestRedisScratchDirsFollowTMPDIR(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/redis/tasks/acl.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "mktemp -d /tmp/", "a hard-coded /tmp fails where only TMPDIR exists")
	assert.Contains(t, string(b), `mktemp -d "${TMPDIR:-/tmp}/nova-redis-aclcheck.XXXXXX"`)
}
