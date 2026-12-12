//go:build functional

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// github_runner_record_functional_test.go runs the github-runner role's record tasks (tasks/record.yml and the files it
// includes) on localhost against the test's temp dir, with fakes for gh and pgrep: which runners on a host the record
// does not want, the refusal of a record that names runners but no scopes, a stray's url read from its .runner, the
// GitHub entries of the host that are deleted (offline and not wanted) and left (online), and the wait for a running job.

var recordScopes = []any{
	map[string]any{"url": "https://github.com/o/r", "count": 2, "labels": []any{}},
	map[string]any{"url": "https://github.com/org", "count": 1, "labels": []any{"x"}},
}

// TestFunctionalRecordFindsTheRunnersItDoesNotWant: a directory or a service named <slug>-<i> that no scope wants is a
// stray (above a scope's count, of a url the record does not name, a service with no directory); the wanted ones, the
// cache directory and a service's drop-in directory are not.
func TestFunctionalRecordFindsTheRunnersItDoesNotWant(t *testing.T) {
	t.Parallel()
	base, units := t.TempDir(), t.TempDir()
	for _, d := range []string{"o-r-1", "o-r-2", "o-r-3", "org-1", "x-y-1", ".cache"} {
		require.NoError(t, os.MkdirAll(filepath.Join(base, d), 0o755))
	}
	for _, f := range []string{"github-runner-o-r-1.service", "github-runner.o-r-1.plist", "github-runner-z-1.service", "github-runner.z-1.plist", "other.service"} {
		require.NoError(t, os.WriteFile(filepath.Join(units, f), nil, 0o644))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(units, "github-runner-q-1.service.d"), 0o755))
	tasks := append(taskRange(t, "roles/github-runner/tasks/record.yml", "the runners the record wants", "retire each runner"),
		map[string]any{"name": "print", "ansible.builtin.debug": map[string]any{"msg": "STRAYS={{ github_runner_record_strays | join(',') }} WANT={{ github_runner_record_want | join(',') }}"}})
	out, err := runTasksLocally(t, tasks, map[string]any{"nova_runner_scopes": recordScopes, "github_runner_base_dir": base, "github_runner_unit_dir": units}, nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "STRAYS=o-r-3,x-y-1,z-1 WANT=o-r-1,o-r-2,org-1")
}

// A record with runners above 0 and no runner_scopes is refused (it would read as none and retire them); runners 0 and
// no scopes is a host with no runners.
func TestFunctionalRecordRefusesRunnersWithoutScopes(t *testing.T) {
	t.Parallel()
	tasks := taskRange(t, "roles/github-runner/tasks/record.yml", "the record names this host's runners", "the runners the record wants")
	out, err := runTasksLocally(t, tasks, map[string]any{"runners": 2, "github_runner_state": "present"}, nil)
	require.Error(t, err, out)
	assert.Contains(t, out, "has runners=2 and no runner_scopes")
	out, err = runTasksLocally(t, tasks, map[string]any{"runners": 0, "github_runner_state": "present"}, nil)
	require.NoError(t, err, out)
	out, err = runTasksLocally(t, tasks, map[string]any{"runners": 0, "nova_runner_scopes": recordScopes, "github_runner_state": "absent"}, nil)
	require.Error(t, err, out)
}

// A stray's url is its .runner's gitHubUrl (the file starts with a byte-order mark); with no .runner it has none.
func TestFunctionalRecordReadsAStraysURL(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ file, url, path, scope string }{
		"repo":       {file: "\xef\xbb\xbf{\n  \"agentId\": 7,\n  \"agentName\": \"h-3\",\n  \"gitHubUrl\": \"https://github.com/o/r\",\n  \"workFolder\": \"_work\"\n}", url: "https://github.com/o/r", path: "o/r", scope: "repo"},
		"org":        {file: "{\"gitHubUrl\":\"https://github.com/org\"}", url: "https://github.com/org", path: "org", scope: "org"},
		"no .runner": {url: "", path: "", scope: "org"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(base, "o-r-3"), 0o755))
			if c.file != "" {
				require.NoError(t, os.WriteFile(filepath.Join(base, "o-r-3", ".runner"), []byte(c.file), 0o644))
			}
			tasks := append(taskRange(t, "roles/github-runner/tasks/record-retire.yml", "the stray runner's registration", "a removal token"),
				map[string]any{"name": "print", "ansible.builtin.debug": map[string]any{"msg": "GOT url={{ github_runner_stray_url }} path={{ github_runner_path }} scope={{ github_runner_scope }} slug={{ github_runner_slug }} index={{ github_runner_stray_index }} urls={{ github_runner_stray_urls | join(',') }}"}})
			out, err := runTasksLocally(t, tasks, map[string]any{"github_runner_base_dir": base, "github_runner_stray": "o-r-3", "github_runner_stray_urls": []any{}}, nil)
			require.NoError(t, err, out)
			assert.Contains(t, out, "GOT url="+c.url+" path="+c.path+" scope="+c.scope+" slug=o-r index=3 urls="+c.url)
			assert.Contains(t, out, "RUNNER-STRAY localhost o-r-3")
		})
	}
}

// GitHub's list of every scope the fleet's records name (this host's and another's): this host's entries the record
// does not want are deleted when offline and left when online; the other host's and the wanted ones are not touched;
// --check deletes nothing.
func TestFunctionalRecordDeletesOfflineGitHubEntriesItDoesNotWant(t *testing.T) {
	t.Parallel()
	for _, check := range []bool{false, true} {
		dir := t.TempDir()
		inv := filepath.Join(dir, "inv.yml")
		require.NoError(t, os.WriteFile(inv, []byte(`all:
  hosts:
    localhost:
      ansible_connection: local
      nova_runner_scopes: [{url: "https://github.com/o/r", count: 2, labels: []}, {url: "https://github.com/org", count: 1, labels: []}]
    other:
      nova_runner_scopes: [{url: "https://github.com/p/q", count: 1, labels: []}]
`), 0o644))
		calls := filepath.Join(dir, "gh.calls")
		gh := `echo "$*" >> ` + calls + `
[ "$2" = "-X" ] && exit 0
case "$2" in
  orgs/org/actions/runners) printf '11 localhost-1 online\n12 localhost-2 offline\n13 other-1 offline\n' ;;
  repos/o/r/actions/runners) printf '21 localhost-1 online\n22 localhost-2 online\n23 localhost-3 offline\n24 localhost-30 online\n' ;;
  repos/p/q/actions/runners) printf '31 localhost-1 offline\n32 other-1 online\n' ;;
  *) echo "unexpected: $*" >&2; exit 9 ;;
esac`
		var extra []string
		if check {
			extra = append(extra, "--check")
		}
		out, err := runTasksLocally(t, taskGroups(t, "roles/github-runner/tasks/record-github.yml")[0],
			map[string]any{"github_runner_gh": "gh", "github_runner_record_want": []any{"o-r-1", "o-r-2", "org-1"}, "github_runner_stray_urls": []any{}},
			map[string]string{"gh": gh}, append(extra, "-i", inv, "-l", "localhost")...)
		require.NoError(t, err, out)
		got, _ := os.ReadFile(calls) // ignored: compared below
		deletes := []string{}
		for _, l := range strings.Split(string(got), "\n") {
			if strings.HasPrefix(l, "api -X DELETE ") {
				deletes = append(deletes, strings.TrimPrefix(l, "api -X DELETE "))
			}
		}
		if check {
			assert.Empty(t, deletes, "--check deletes nothing")
		} else {
			assert.ElementsMatch(t, []string{"orgs/org/actions/runners/12", "repos/o/r/actions/runners/23", "repos/p/q/actions/runners/31"}, deletes)
		}
		assert.Contains(t, out, "GITHUB-STRAY localhost localhost-30 o/r online: online, so something still runs it; left")
		assert.NotContains(t, out, "other-1")
		assert.NotContains(t, out, "GITHUB-STRAY localhost localhost-1 o/r", "a wanted runner is no stray")
		assert.NotContains(t, out, "GITHUB-STRAY localhost localhost-2 o/r", "a wanted runner is no stray")
		assert.NotContains(t, out, "GITHUB-STRAY localhost localhost-1 org", "a wanted runner is no stray")
	}
}

// A registered runner is handed no new job while it is made idle: its custom labels come off on GitHub first, GitHub
// is asked until it shows the runner idle, then the host until no Worker runs; the labels are kept on root's side
// (github_runner_state_dir) and idle-restore.yml puts them back and removes the file. The runner is found on GitHub by
// the play's name for it under the record's scope: a .runner a job rewrote (another url, another id) is never read.
// The calls are a fake gh's log, in order.
func TestFunctionalWaitIdleTakesTheLabelsOffFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rdir := filepath.Join(dir, "o-r-1")
	state := filepath.Join(dir, "state")
	require.NoError(t, os.MkdirAll(rdir, 0o755))
	// what a job could leave in its own directory: another API path and id, and a link where a file was kept before
	require.NoError(t, os.WriteFile(filepath.Join(rdir, ".runner"), []byte("{\"agentId\": 999, \"agentName\": \"h-1\", \"gitHubUrl\": \"https://github.com/o/r/collaborators/x?\"}\n"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(rdir, ".nova-labels-off")))
	calls := filepath.Join(dir, "calls")
	n := filepath.Join(dir, "n")
	gh := `echo "$*" >> ` + calls + `
case "$*" in
*"repos/o/r/actions/runners?name=h-1 "*) echo 182 ;;
*"-q [.labels[] | select(.type == \"custom\") | .name] | join(\",\")"*) echo fleet,schema,amd64,runner ;;
*"-q [.labels[] | select(.type != \"custom\") | .name | ascii_downcase] | join(\",\")"*) echo self-hosted,linux,x64 ;;
*"-q .busy"*) c=$(cat ` + n + ` 2>/dev/null || echo 0); c=$((c+1)); echo $c > ` + n + `; [ $c -le 2 ] && echo true || echo false ;;
esac`
	vars := map[string]any{"github_runner_dir": rdir, "github_runner_name": "h-1", "github_runner_scope": "repo", "github_runner_path": "o/r",
		"github_runner_state_dir": state, "github_runner_state_become": false,
		"github_runner_idle_retries": 5, "github_runner_idle_delay": 0, "github_runner_gh": "gh"}
	out, err := runTasksLocally(t, taskGroups(t, "roles/github-runner/tasks/wait-idle.yml")[0], vars, map[string]string{"gh": gh, "pgrep": "exit 1"})
	require.NoError(t, err, out)
	b, err := os.ReadFile(calls)
	require.NoError(t, err)
	log := strings.Split(strings.TrimSpace(string(b)), "\n")
	for _, l := range log {
		assert.NotContains(t, l, "collaborators", "the url in .runner is never used")
		assert.NotContains(t, l, "999", "the id in .runner is never used")
	}
	del := slices.IndexFunc(log, func(l string) bool { return l == "api -X DELETE repos/o/r/actions/runners/182/labels" })
	busy := slices.IndexFunc(log, func(l string) bool { return strings.HasPrefix(l, "api repos/o/r/actions/runners/182 -q .busy") })
	require.GreaterOrEqual(t, del, 0, "the custom labels come off: %v", log)
	require.Greater(t, busy, del, "GitHub is asked about busy only once no new job can come: %v", log)
	b, _ = os.ReadFile(n) // ignored: compared below
	assert.Equal(t, "3\n", string(b), "asked until GitHub showed it idle")
	kept, err := os.ReadFile(filepath.Join(state, "labels-off", "h-1"))
	require.NoError(t, err)
	assert.Equal(t, "fleet,schema,amd64,runner\n", string(kept))
	_, err = os.Lstat(filepath.Join(dir, "elsewhere"))
	assert.True(t, os.IsNotExist(err), "nothing is written through the runner's directory")
	st, err := os.Stat(filepath.Join(state, "labels-off"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), st.Mode().Perm())

	require.NoError(t, os.WriteFile(calls, nil, 0o644))
	out, err = runTasksLocally(t, taskGroups(t, "roles/github-runner/tasks/idle-restore.yml")[0], vars, map[string]string{"gh": gh})
	require.NoError(t, err, out)
	b, err = os.ReadFile(calls)
	require.NoError(t, err)
	log = strings.Split(strings.TrimSpace(string(b)), "\n")
	require.Len(t, log, 2, "%v", log)
	assert.True(t, strings.HasPrefix(log[0], "api repos/o/r/actions/runners?name=h-1 "), log[0])
	assert.Equal(t, "api -X PUT repos/o/r/actions/runners/182/labels -f labels[]=fleet -f labels[]=schema -f labels[]=amd64 -f labels[]=runner", log[1])
	_, err = os.Stat(filepath.Join(state, "labels-off", "h-1"))
	assert.True(t, os.IsNotExist(err), "the file goes once the labels are back")

	// an earlier run took the labels off and stopped (GitHub holds no custom one): its kept file stays, never emptied
	require.NoError(t, os.WriteFile(filepath.Join(state, "labels-off", "h-1"), []byte("fleet,schema\n"), 0o600))
	require.NoError(t, os.WriteFile(calls, nil, 0o644))
	none := strings.Replace(gh, "echo fleet,schema,amd64,runner", "echo", 1)
	none = strings.Replace(none, "[ $c -le 2 ] && echo true || echo false", "echo false", 1)
	out, err = runTasksLocally(t, taskGroups(t, "roles/github-runner/tasks/wait-idle.yml")[0], vars, map[string]string{"gh": none, "pgrep": "exit 1"})
	require.NoError(t, err, out)
	b, _ = os.ReadFile(calls) // ignored: compared below
	assert.NotContains(t, string(b), "-X DELETE", "nothing to take off")
	kept, err = os.ReadFile(filepath.Join(state, "labels-off", "h-1"))
	require.NoError(t, err)
	assert.Equal(t, "fleet,schema\n", string(kept))

	// a runner GitHub does not list: no label call, its Worker only
	require.NoError(t, os.WriteFile(calls, nil, 0o644))
	out, err = runTasksLocally(t, taskGroups(t, "roles/github-runner/tasks/wait-idle.yml")[0], vars, map[string]string{"gh": `echo "$*" >> ` + calls, "pgrep": "exit 1"})
	require.NoError(t, err, out)
	b, _ = os.ReadFile(calls) // ignored: compared below
	assert.NotContains(t, string(b), "/labels")
	assert.NotContains(t, string(b), ".busy")
}

// A runner with a job (a Runner.Worker from its bin) is waited for; one that stays busy fails the run, never stopped.
func TestFunctionalWaitIdleWaitsForTheJob(t *testing.T) {
	t.Parallel()
	tasks := taskGroups(t, "roles/github-runner/tasks/wait-idle.yml")[0]
	dir := t.TempDir()
	n := filepath.Join(dir, "n")
	// busy twice, then idle
	pgrep := `c=$(cat ` + n + ` 2>/dev/null || echo 0); c=$((c+1)); echo $c > ` + n + `
case "$*" in "-f /r/x-1/bin/[R]unner.Worker") ;; *) exit 3 ;; esac
[ $c -le 2 ] && { echo 4242; exit 0; }
exit 1`
	out, err := runTasksLocally(t, tasks, map[string]any{"github_runner_dir": "/r/x-1", "github_runner_idle_retries": 5, "github_runner_idle_delay": 0, "github_runner_scope": "repo", "github_runner_path": "o/r"}, map[string]string{"pgrep": pgrep})
	require.NoError(t, err, out)
	b, _ := os.ReadFile(n) // ignored: compared below
	assert.Equal(t, "3\n", string(b), "asked until the worker was gone")

	out, err = runTasksLocally(t, tasks, map[string]any{"github_runner_dir": "/r/x-1", "github_runner_idle_retries": 2, "github_runner_idle_delay": 0, "github_runner_scope": "repo", "github_runner_path": "o/r"}, map[string]string{"pgrep": "echo 4242"})
	require.Error(t, err, out, "a runner that stays busy fails the run")
}

// A set (@<set>) is a second set of runners on a url: wanted as <slug>-<set>-<i> beside the url's plain <slug>-<i>, so a
// record with both retires neither, and a set's directory above its count is a stray like any other.
func TestFunctionalRecordWantsASetBesideItsURL(t *testing.T) {
	t.Parallel()
	base, units := t.TempDir(), t.TempDir()
	for _, d := range []string{"o-r-1", "o-r-2", "o-r-nightly-1", "o-r-nightly-2", "org-1"} {
		require.NoError(t, os.MkdirAll(filepath.Join(base, d), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(units, "github-runner-o-r-nightly-1.service"), nil, 0o644))
	scopes := append(slices.Clone(recordScopes), map[string]any{"url": "https://github.com/o/r", "count": 1, "labels": []any{"n"}, "set": "nightly", "group": "g"})
	tasks := append(taskRange(t, "roles/github-runner/tasks/record.yml", "the runners the record wants", "retire each runner"),
		map[string]any{"name": "print", "ansible.builtin.debug": map[string]any{"msg": "STRAYS={{ github_runner_record_strays | join(',') }} WANT={{ github_runner_record_want | join(',') }}"}})
	out, err := runTasksLocally(t, tasks, map[string]any{"nova_runner_scopes": scopes, "github_runner_base_dir": base, "github_runner_unit_dir": units}, nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "STRAYS=o-r-nightly-2 WANT=o-r-1,o-r-2,org-1,o-r-nightly-1")
}

// A set's runners are named <host>-<set>-<i> in <slug>-<set>-<i>; a plain scope's are <host>-<i> in <slug>-<i>.
func TestFunctionalScopeNamesASet(t *testing.T) {
	t.Parallel()
	tasks := append(taskRange(t, "roles/github-runner/tasks/scope.yml", "the platform, the names and the labels", "the runner count"),
		map[string]any{"name": "print", "ansible.builtin.debug": map[string]any{"msg": "SLUG={{ github_runner_slug }} STEM={{ github_runner_name_stem }}"}})
	for set, want := range map[string]string{"": "SLUG=o-r STEM=localhost", "nightly": "SLUG=o-r-nightly STEM=localhost-nightly"} {
		out, err := runTasksLocally(t, tasks, map[string]any{"github_runner_url": "https://github.com/o/r", "github_runner_set": set}, nil)
		require.NoError(t, err, out)
		assert.Contains(t, out, want, set)
	}
}

// The runner group as gh reads it ("<id>|<restricted>|<workflow> <workflow>") parses into its three fields: the id
// alone (group-members.yml puts it in a URL), restricted, and the sorted workflows.
func TestFunctionalRunnerGroupReadParsesItsFields(t *testing.T) {
	t.Parallel()
	tasks := append(taskRange(t, "roles/github-runner/tasks/group-check.yml", "the group as GitHub has it", "the scope's runner group is one it may be in"),
		map[string]any{"name": "print", "ansible.builtin.debug": map[string]any{"msg": "GROUP id=[{{ github_runner_group_have.id }}] restricted={{ github_runner_group_have.restricted }} workflows={{ github_runner_group_have.workflows | join(',') }} found={{ github_runner_group_have.found }}"}})
	read := map[string]any{"stdout": "4|true|o/r/.github/workflows/y.yml@refs/heads/v2 o/r/.github/workflows/x.yml@refs/heads/main"}
	out, err := runTasksLocally(t, tasks, map[string]any{"github_runner_group_read": read}, nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "GROUP id=[4] restricted=True workflows=o/r/.github/workflows/x.yml@refs/heads/main,o/r/.github/workflows/y.yml@refs/heads/v2 found=True")
	out, err = runTasksLocally(t, tasks, map[string]any{"github_runner_group_read": map[string]any{"stdout": "5|true|o/r/.github/workflows/x.yml@refs/heads/main|x"}}, nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "GROUP id=[5] restricted=True workflows=o/r/.github/workflows/x.yml@refs/heads/main|x found=True", "a | in a workflow is kept")
	out, err = runTasksLocally(t, tasks, map[string]any{"github_runner_group_read": map[string]any{"stdout": "7|false|"}}, nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "GROUP id=[7] restricted=False workflows= found=True")
}

// A held runner (github_runner_hold, by directory basename) is not waited for online: the filter drops exactly the held
// runners of this slug (another slug's, a -01 and a -1x are not this slug's runner 1); the receipt counts online over
// every wanted runner and says how many are held; the assert passes with a held runner offline and fails with an
// unheld one offline.
func TestFunctionalRunnerHoldLeavesOnlyTheHeldOnesOffline(t *testing.T) {
	t.Parallel()
	const file = "roles/github-runner/tasks/scope.yml"
	tasks := taskRange(t, file, "the wanted runners that must come online", "the runners as GitHub lists them")
	tasks = append(tasks, map[string]any{"name": "print", "ansible.builtin.debug": map[string]any{"msg": "ONLINE-WANT={{ github_runner_want_online | join(',') }}"}})
	tasks = append(tasks, taskRange(t, file, "the runners' receipt", "")...)
	vars := func(listed []string) map[string]any {
		return map[string]any{
			"github_runner_want":      []any{1, 2, 3},
			"github_runner_slug":      "o-r",
			"github_runner_hold":      []any{"o-r-2", "x-y-1", "o-r-01", "o-r-1x"},
			"github_runner_name_stem": "h",
			"github_runner_verify":    true,
			"github_runner_scope":     "repo",
			"github_runner_path":      "o/r",
			"github_runner_gh":        "gh",
			"github_runner_listed":    map[string]any{"rc": 0, "stdout_lines": listed},
		}
	}
	out, err := runTasksLocally(t, tasks, vars([]string{"h-1 online", "h-2 offline", "h-3 online"}), nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "ONLINE-WANT=1,3")
	assert.Contains(t, out, "RUNNERS localhost want=3 held=1 online=2 listed=h-1,h-2,h-3")
	// a held runner that is online is counted online (not want=3 online=2 with all three up)
	out, err = runTasksLocally(t, tasks, vars([]string{"h-1 online", "h-2 online", "h-3 online"}), nil)
	require.NoError(t, err, out)
	assert.Contains(t, out, "RUNNERS localhost want=3 held=1 online=3 listed=h-1,h-2,h-3")
	out, err = runTasksLocally(t, tasks, vars([]string{"h-1 offline", "h-2 online", "h-3 online"}), nil)
	require.Error(t, err, out)
	assert.Contains(t, out, "are not all online in GitHub")
}
