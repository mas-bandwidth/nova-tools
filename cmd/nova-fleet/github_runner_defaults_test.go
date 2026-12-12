package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// github_runner_defaults_test.go pins three defaults of the github-runner role (cmd/nova-fleet/README.md
// "github-runners"): every Linux runner's service starts with a TMPDIR of the login's, which the play creates; every
// runner is labelled fleet, as the Windows side is, and a registered runner lacking a label gets it in GitHub without
// re-registering; and the service's environment is the machine record's runner_env, read from the inventory, so a run
// without -e keeps it. The render through ansible's templar is github_runner_path_functional_test.go; the relabel run
// is TestFunctionalRunnerGetsTheLabelsItLacks.

func roleTaskFile(t *testing.T, name string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile("roles/github-runner/tasks/" + name)
	require.NoError(t, err)
	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &tasks))
	return tasks
}

func runnerTask(t *testing.T, tasks []map[string]any, name string) map[string]any {
	t.Helper()
	for _, task := range tasks {
		if task["name"] == name {
			return task
		}
	}
	t.Fatalf("no task named %q", name)
	return nil
}

// The environment is the record's: nova-config machine set <machine> --runner_env, the inventory's nova_runner_env.
func TestRunnerEnvDefaultsToTheMachineRecord(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	assert.Equal(t, "{{ nova_runner_env | default({}) }}", asText(d["github_runner_env"]))
}

// The Linux unit sets TMPDIR once, to the runner's own job temp (github_runner_tmpdir: <runner dir>/_work/_temp, which the
// runner empties after each job), never the record's: a TMPDIR in the record's runner_env fails the run (RUNNER-TMPDIR), and
// each runner's temp is made before its unit starts. The macOS daemon writes a TMPDIR only from github_runner_env: without
// one its jobs use /tmp, which macOS cleans.
func TestRunnerServiceFilesSetTmpdir(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	assert.Equal(t, "{{ github_runner_dir }}/_work/_temp", asText(d["github_runner_job_temp"]))
	assert.Equal(t, "/srv/runner-tmp", asText(d["github_runner_tmpdir"]), "a short path: a unix socket path is 107 bytes at most")
	b, err := os.ReadFile("roles/github-runner/templates/runner.service.j2")
	require.NoError(t, err)
	service := string(b)
	assert.Contains(t, service, "\nEnvironment=TMPDIR={{ github_runner_tmpdir if github_runner_sandbox | bool else github_runner_job_temp }}\n", "TMPDIR is the runner's own job temp, whatever the record names")
	assert.Contains(t, service, "\nBindPaths={{ github_runner_job_temp }}:{{ github_runner_tmpdir }}\n", "the unit binds the runner's job temp at the short path")
	assert.Equal(t, 1, strings.Count(service, "TMPDIR="), "TMPDIR is set once")
	assert.Contains(t, service, "github_runner_env.items() | sort if k not in ['PATH', 'TMPDIR']", "the env loop writes PATH or TMPDIR a second time")
	b, err = os.ReadFile("roles/github-runner/templates/runner.plist.j2")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "github_runner_tmpdir", "the macOS daemon sets no TMPDIR of its own")

	tasks := roleTaskFile(t, "unix.yml")
	refuse := runnerTask(t, tasks, "no shared TMPDIR (Linux)")
	assert.Contains(t, asText(refuse["when"]), "'TMPDIR' in github_runner_env", "a record's TMPDIR is refused on Linux")
	assert.Contains(t, asText(refuse["when"]), "ansible_facts['system'] == 'Linux'")
	mac := runnerTask(t, tasks, "the runners' TMPDIR")
	assert.Contains(t, asText(mac["when"]), "ansible_facts['system'] != 'Linux' and 'TMPDIR' in github_runner_env", "only a Mac's record TMPDIR is made")
	assert.Less(t, taskIndex(tasks, "no shared TMPDIR"), taskIndex(tasks, "each wanted runner"), "refused before any unit is written")

	per := roleTaskFile(t, "unix-runner.yml")
	task := runnerTask(t, per, "this runner's job temp (Linux)")
	file, _ := task["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "{{ github_runner_job_temp }}", file["path"])
	mount := runnerTask(t, tasks, "the mount point of the runners' job temp (Linux)")
	mfile, _ := mount["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "{{ github_runner_tmpdir }}", mfile["path"])
	assert.Equal(t, "root", mfile["owner"], "the mount point is root's: no job can replace it")
	assert.Less(t, taskIndex(tasks, "the mount point of the runners' job temp"), taskIndex(tasks, "each wanted runner"), "made before any unit starts")
	assert.Equal(t, "directory", file["state"])
	assert.Equal(t, "0755", file["mode"], "the runner's own mode, set again: /srv/runner-tmp in the sandbox is searchable by others, so a 0700 left by hand is undone")
	assert.Equal(t, "{{ github_runner_user }}", file["owner"])
	assert.Equal(t, "{{ github_runner_other }}", task["become"], "the login's own runners': made as the login; a runner login of its own: as root, owned by it")
	assert.Less(t, taskIndex(per, "this runner's job temp (Linux)"), taskIndex(per, "the unit (Linux)"), "made before its unit starts")
}

// Every runner is labelled fleet before the machine's roles, os and arch: one definition for Linux, macOS and the Windows
// side of a WSL machine.
func TestRunnersAreLabelledFleet(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	assert.Equal(t, []any{"fleet"}, d["github_runner_base_labels"])
	assert.Equal(t, "{{ github_runner_base_labels + [inventory_hostname] }}", asText(d["github_runner_wsl_labels"]))
	task := runnerTask(t, roleTaskFile(t, "scope.yml"), "the labels")
	assert.Contains(t, asText(task["ansible.builtin.set_fact"].(map[string]any)["github_runner_label_list"]), "github_runner_base_labels")
}

// A record scope written `:=<label>+...` (nova-config's only:true) has its labels alone: no fleet, roles, os or arch, so
// a runner kept for one job takes no job that asks for those. Off unless the record says so.
func TestRunnerScopeOnlyLabels(t *testing.T) {
	t.Parallel()
	assert.Equal(t, false, runnerDefaults(t)["github_runner_only"], "off by default: every other runner keeps fleet and its roles")
	list := strings.Join(strings.Fields(asText(runnerTask(t, roleTaskFile(t, "scope.yml"), "the labels")["ansible.builtin.set_fact"].(map[string]any)["github_runner_label_list"])), " ")
	only, rest, found := strings.Cut(list, " else ")
	require.True(t, found, list)
	assert.Contains(t, only, "github_runner_labels")
	assert.Contains(t, only, "if github_runner_only | bool")
	assert.NotContains(t, only, "github_runner_base_labels")
	assert.NotContains(t, only, "group_names")
	assert.Contains(t, rest, "github_runner_base_labels")
	assert.Contains(t, rest, "group_names")
	vars := runnerTask(t, roleTaskFile(t, "record.yml"), "each scope of the record")["vars"].(map[string]any)
	assert.Equal(t, "{{ github_runner_record_scope.only | default(false) }}", vars["github_runner_only"], "each record scope passes its own")
}

// A registered runner whose labels lack a wanted one gets it added in GitHub by the control node's gh (POST
// .../actions/runners/<id>/labels, the body on stdin): no re-registration, so the runner keeps its session and the jobs
// queued for it. Nothing in the relabel runs config.sh, and --check calls nothing.
func TestRunnerLabelsAreAddedWithoutReregistering(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "unix-runner.yml")
	block := runnerTask(t, tasks, "a registered runner that lacks a wanted label gets it in GitHub")
	assert.Contains(t, asText(block["when"]), "not ansible_check_mode")
	assert.Contains(t, asText(block["when"]), "runner_index not in github_runner_need", "a runner registered in this run has its labels")
	inner := mapsOf(t, block["block"])
	add := runnerTask(t, inner, "the labels it lacks, added in GitHub")
	cmd, _ := add["ansible.builtin.command"].(map[string]any)
	argv := strings.Join(func() []string {
		var a []string
		for _, v := range cmd["argv"].([]any) {
			a = append(a, asText(v))
		}
		return a
	}(), " ")
	assert.Contains(t, argv, "api -X POST ")
	assert.Contains(t, argv, "/actions/runners/{{ github_runner_gh_entry[0].id }}/labels --input -")
	assert.Contains(t, asText(cmd["stdin"]), "to_json", "the body rides on stdin")
	assert.Equal(t, "localhost", add["delegate_to"])
	assert.Equal(t, false, add["become"])
	runnerTask(t, inner, "the labels it holds now, recorded")
	for _, task := range append(tasks, inner...) {
		b, err := yaml.Marshal(task)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "./config.sh", "unix-runner.yml never runs config.sh itself (unix-register.yml does, once)")
	}
	assert.Equal(t, -1, taskIndex(tasks, "label drift"), "a missing label is added, never only reported")
}

// The sandbox is in the unit template and its write set lists only the runner's own directory and named caches: the role's
// defaults name no /tmp, no /var/tmp, no bare home. The rendered half is github_runner_sandbox_functional_test.go.
func TestRunnerSandboxIsInTheTemplate(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/templates/runner.service.j2")
	require.NoError(t, err)
	service := string(b)
	for _, want := range []string{"ProtectSystem=strict\n", "ProtectHome=read-only\n", "ReadWritePaths={{ p }}\n", "BindPaths={{ github_runner_tmp }}:/tmp\n", "{% for p in github_runner_write_paths %}"} {
		assert.Contains(t, service, want)
	}
	assert.Equal(t, 1, strings.Count(service, "ProtectSystem="))
	d := runnerDefaults(t)
	assert.Equal(t, true, d["github_runner_sandbox"], "every Linux runner is sandboxed by default")
	assert.Equal(t, []any{}, d["github_runner_write_extra"])
	paths := asText(d["github_runner_write_paths"])
	assert.Contains(t, paths, "[github_runner_dir, github_runner_tmpdir, '/var/tmp', '/tmp']", "its own directory and its job temp (at its short path and over /var/tmp) are always in the write set")
	for _, bad := range []string{"'/tmp/", "'/var/tmp/"} {
		assert.NotContains(t, paths, bad)
	}
	tools := asText(d["github_runner_write_tools"])
	for _, want := range []string{"'.cache/go-build'", "'go/pkg/mod'", "'go/pkg/sumdb'", "'.cache/staticcheck'", "'.cache/golangci-lint'", "'.cache/nexus-ci'", "'.cache/framework-ccache'", "'.cache/vg-android'", "'.cache/pp-android'"} {
		assert.Contains(t, tools, want, "a tool cache jobs use, named one by one")
	}
	for _, bad := range []string{"'.cache'", "''", "'.'", "/tmp", "'.ansible'", "'.config'"} {
		assert.NotContains(t, tools, bad, "never the whole ~/.cache, the home, or /tmp")
	}
	env, _ := d["github_runner_sandbox_env"].(map[string]any)
	assert.Contains(t, env, "ANSIBLE_HOME", "ansible's home is per runner, in the runner directory")
	for _, v := range env {
		assert.Contains(t, asText(v), "{{ github_runner_dir }}/_cache/")
	}
}

// The write set's caches under the login's home (github_runner_write_caches) are made by the play, as the login, before any
// unit starts, and the unit names them without `-`: an optional entry whose path was missing was skipped, the cache stayed
// read-only under ProtectHome, and the job's own `mkdir -p` failed (hulk, 2026-12-04: CCACHE_DIR missing, every rocketnet
// ccache step "mkdir: Read-only file system"). The rendered half is TestRunnerWriteSetCachesAreMadeNeverSkipped.
func TestRunnerWriteSetCachesAreMadeBeforeTheUnits(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	caches := asText(d["github_runner_write_caches"])
	for _, want := range []string{"github_runner_write_env_keys", "github_runner_write_tools", "github_runner_write_extra", "github_runner_home ~ '/'"} {
		assert.Contains(t, caches, want)
	}
	paths := asText(d["github_runner_write_paths"])
	assert.Contains(t, paths, "+ github_runner_write_caches + ", "the made caches are named as they are, without `-`")
	for _, bad := range []string{"github_runner_write_tools | map('regex_replace', '^', '-')", "select('match', github_runner_home ~ '/') | map('regex_replace', '^', '-')"} {
		assert.NotContains(t, paths, bad, "a cache under the login's home named optional is skipped when missing")
	}

	tasks := roleTaskFile(t, "unix.yml")
	name := "the write set's caches in the runner login's home (Linux)"
	task := runnerTask(t, tasks, name)
	file, _ := task["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "directory", file["state"])
	assert.Equal(t, "{{ github_runner_user }}", file["owner"])
	assert.Equal(t, "{{ github_runner_write_caches }}", task["loop"])
	assert.Equal(t, "{{ github_runner_user }}", task["become_user"], "made as the login, so every parent it makes is the login's")
	assert.Contains(t, asText(task["when"]), "github_runner_sandbox | bool")
	assert.Less(t, taskIndex(tasks, name), taskIndex(tasks, "each wanted runner"), "made before any unit starts")
}
