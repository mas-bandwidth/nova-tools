package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// services_play_test.go pins cmd/nova-fleet/services.yml's Linux unit state (cmd/nova-fleet/README.md, "services").
// The state of ansible.builtin.systemd_service is built before the module call,
// because the ansible-core templar stops at a parenthesised ternary chained to a
// second `if ... else` ("expected token ')', got 'else'"): service_unit_changed,
// service_unit_wants_restart and service_unit_state are task vars, and the module
// reads `state: "{{ service_unit_state }}"`.

// servicesPlays reads cmd/nova-fleet/services.yml as the list of plays it holds.
func servicesPlays(t *testing.T) []map[string]any {
	t.Helper()
	b, err := os.ReadFile("services.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	return plays
}

// linuxStateTask is the task that starts or stops a Linux unit.
func linuxStateTask(t *testing.T, plays []map[string]any) map[string]any {
	t.Helper()
	for _, play := range plays {
		tasks := flattenTasks(t, tasksOf(t, play))
		for _, task := range tasks {
			if _, ok := task["ansible.builtin.systemd_service"].(map[string]any); !ok {
				continue
			}
			if asText(task["name"]) == "start the enabled, stop the disabled (linux)" {
				return task
			}
		}
	}
	require.FailNow(t, "no systemd_service task starts the Linux units")
	return nil
}

// nestedIf is the shape that broke: a parenthesised ternary closed by `)`
// immediately before a second `if`, or any expression chaining more than one
// `if` keyword.
var nestedIf = regexp.MustCompile(`\)\s*if `)

// holdsInlineConditional says expr is a state argument with an inline
// conditional nested in parentheses: it closes a `)` into a second `if`, or it
// carries more than one `if` keyword.
func holdsInlineConditional(expr string) bool {
	return nestedIf.MatchString(expr) || strings.Count(expr, " if ") > 1
}

// serviceUnitState is the truth table the task's service_unit_state expression writes
// down, the same four outcomes the module saw before: a disabled record is
// stopped; an enabled record whose unit file changed, or one nova_service_restart
// names, is restarted; any other enabled record is started.
func serviceUnitState(enabled, changed, restart bool) string {
	if !enabled {
		return "stopped"
	}
	if changed || restart {
		return "restarted"
	}
	return "started"
}

func TestServicesPlayStateExpressionIsBuiltOutsideTheModuleArgs(t *testing.T) {
	t.Parallel()
	plays := servicesPlays(t)
	task := linuxStateTask(t, plays)

	// The module call reads one var: no inline conditional is built inside the
	// module args, where the templar stopped at the `else`.
	systemd, ok := task["ansible.builtin.systemd_service"].(map[string]any)
	require.True(t, ok, "the Linux state task is not a systemd_service task")
	state := asText(systemd["state"])
	assert.Equal(t, "{{ service_unit_state }}", state,
		"the module's state is not the service_unit_state var built before the call")
	assert.False(t, holdsInlineConditional(state),
		"the module's state holds an inline conditional nested in parentheses: %q", state)

	// The branches are short named task vars.
	changed := taskVar(t, task, "service_unit_changed")
	assert.Contains(t, changed, "selectattr('changed')",
		"service_unit_changed is not the selectattr('changed') chain")
	assert.Contains(t, changed, "service_timers.results | default([])",
		"service_unit_changed does not fold the timers' results in")

	wants := taskVar(t, task, "service_unit_wants_restart")
	assert.Contains(t, wants, "service_unit_changed",
		"service_unit_wants_restart does not read service_unit_changed")
	assert.Contains(t, wants, "item.name in service_restart",
		"service_unit_wants_restart does not read nova_service_restart")

	stateExpr := taskVar(t, task, "service_unit_state")
	assert.False(t, nestedIf.MatchString(stateExpr),
		"service_unit_state closes a `)` into a second `if`: %q", stateExpr)
	assert.Contains(t, stateExpr, "'stopped' if not item.enabled",
		"service_unit_state does not stop a disabled record")
	assert.Contains(t, stateExpr, "'restarted'")
	assert.Contains(t, stateExpr, "'started'")

	// The four outcomes, disabled / enabled changed / enabled named / enabled
	// unchanged, are the same as before the split.
	for _, tc := range []struct {
		name                      string
		enabled, changed, restart bool
		want                      string
	}{
		{"disabled", false, false, false, "stopped"},
		{"enabled and changed", true, true, false, "restarted"},
		{"enabled and named by nova_service_restart", true, false, true, "restarted"},
		{"enabled, unchanged and not restarted", true, false, false, "started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, serviceUnitState(tc.enabled, tc.changed, tc.restart))
		})
	}
}

// The play and its templates name no tool this repository no longer ships.
func TestFleetFilesNameNoRetiredTool(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"services.yml", "templates/nova-service.plist.j2", "templates/nova-service.service.j2",
		"templates/nova-service.timer.j2", "group_vars/all.yml", "install.yml"} {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, word := range []string{"nova-swarm", "nova-sprint", "nova-update", "disk-guard", "nova-card"} {
			assert.NotContains(t, string(b), word, "%s", f)
		}
	}
}

// The install defaults: nova-tools' release and the eight tools.
func TestInstallRoleDefaults(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/nova-tools-install/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	g, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var gv map[string]any
	require.NoError(t, yaml.Unmarshal(g, &gv))
	assert.Equal(t, []any{"nova-bus", "nova-cairn", "nova-config", "nova-sandbox", "nova-secrets", "nova-reserve", "nova-fleet", "nova-roadmap"}, gv["nova_tools_names"])
	assert.Equal(t, "mas-bandwidth/nova-tools", d["nova_tools_repo"])
	assert.Equal(t, "https://github.com/{{ nova_tools_repo }}/releases/download", d["nova_tools_release_url"])
}

// taskIndex is the position of the first task whose name has the prefix, or -1.
func taskIndex(tasks []map[string]any, prefix string) int {
	for i, task := range tasks {
		if strings.HasPrefix(asText(task["name"]), prefix) {
			return i
		}
	}
	return -1
}

// tasksOf is a play's top-level tasks.
func tasksOf(t *testing.T, play map[string]any) []map[string]any {
	t.Helper()
	return mapsOf(t, play["tasks"])
}

// flattenTasks is tasks in document order, each block's tasks inlined.
func flattenTasks(t *testing.T, tasks []map[string]any) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	for _, task := range tasks {
		out = append(out, task)
		if block := mapsOf(t, task["block"]); len(block) > 0 {
			out = append(out, flattenTasks(t, block)...)
		}
	}
	return out
}

// mapsOf is the []map[string]any a YAML task list decodes to.
func mapsOf(t *testing.T, v any) []map[string]any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(l))
	for _, e := range l {
		m, ok := e.(map[string]any)
		require.True(t, ok, "a task is not a mapping: %T", e)
		out = append(out, m)
	}
	return out
}

func asText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// taskVar is a task's own vars key, set on the task itself (not a play var).
func taskVar(t *testing.T, task map[string]any, key string) string {
	t.Helper()
	vars, _ := task["vars"].(map[string]any)
	if v, ok := vars[key]; ok {
		return asText(v)
	}
	require.FailNow(t, "no task var "+key)
	return ""
}

// The mark the play finds its units by matches the first comment of every template it writes.
func TestServiceMarkMatchesTheTemplates(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("services.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "service_mark: written by fleet/services[.]yml from the service record\n")
	mark := regexp.MustCompile(`written by fleet/services[.]yml from the service record`)
	for _, f := range []string{"templates/nova-service.plist.j2", "templates/nova-service.service.j2", "templates/nova-service.timer.j2"} {
		tmpl, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.True(t, mark.Match(tmpl), f)
	}
}

// -e nova_retire_units='[...]' reaches the play as a string, and `name in` a string is a
// substring match ("web" in "web-old"): the play refuses anything but a list first.
func TestRetireUnitsMustBeAList(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("services.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	tasks := flattenTasks(t, tasksOf(t, plays[0]))
	i := taskIndex(tasks, "nova_retire_units is a list")
	require.GreaterOrEqual(t, i, 0, "services.yml takes nova_retire_units without checking it is a list")
	a, ok := tasks[i]["ansible.builtin.assert"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "nova_retire_units is not string and nova_retire_units is not mapping and nova_retire_units is iterable", asText(a["that"]))
	assert.Contains(t, asText(a["fail_msg"]), `-e '{"nova_retire_units":["name"]}'`)
	assert.Less(t, i, taskIndex(tasks, "the units to retire"))
}

// logDirTasks are the tasks that read and make the directories of the records' logs: every task whose loop names the
// records' log paths or the stat of them.
func logDirTasks(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, play := range servicesPlays(t) {
		for _, task := range flattenTasks(t, tasksOf(t, play)) {
			loop := asText(task["loop"])
			if strings.Contains(loop, "map(attribute='log')") || strings.Contains(loop, "service_log_dirs") {
				out = append(out, task)
			}
		}
	}
	return out
}

// A record's log may sit in any directory, the home directory too: the play makes a missing directory 0700 and never
// changes the mode of one that exists.
func TestServicesPlayNeverChangesTheModeOfALogDirectoryThatExists(t *testing.T) {
	t.Parallel()
	tasks := logDirTasks(t)
	require.Len(t, tasks, 2, "a stat of each log's directory, then the directories that are missing")
	stat, ok := tasks[0]["ansible.builtin.stat"].(map[string]any)
	require.True(t, ok, "the first task reads whether each directory exists")
	assert.Equal(t, "{{ item }}", asText(stat["path"]))
	assert.Equal(t, "service_log_dirs", asText(tasks[0]["register"]))
	file, ok := tasks[1]["ansible.builtin.file"].(map[string]any)
	require.True(t, ok, "the second task makes the directories")
	assert.Equal(t, "{{ service_log_dirs.results }}", asText(tasks[1]["loop"]))
	assert.Equal(t, "{{ item.item }}", asText(file["path"]))
	assert.Equal(t, "0700", asText(file["mode"]), "a directory the play makes is the login's alone")
	assert.Equal(t, "not item.stat.exists", asText(tasks[1]["when"]), "a directory that exists keeps its mode")
}

// nova_retire_foreign hands a unit the play did not write over to a record: its names are checked and found before
// the play writes anything, it is retired outside nova_service_only's guard, a darwin job is booted out by its own
// Label and waited for, and every retirement runs before any unit is loaded, so the old listener is gone first.
func TestServicesPlayRetiresForeignUnitsBeforeLoading(t *testing.T) {
	t.Parallel()
	plays := servicesPlays(t)
	tasks := flattenTasks(t, tasksOf(t, plays[0]))
	at := func(name string) int {
		t.Helper()
		i := taskIndex(tasks, name)
		require.GreaterOrEqual(t, i, 0, "services.yml has no task %q", name)
		return i
	}
	firstWrite := at("the unit directory")
	for _, name := range []string{"nova_retire_foreign is a list", "every name nova_retire_foreign gives is an exact unit name",
		"nova_retire_foreign names none of this play's own units", "the units nova_retire_foreign names, in either place",
		"every unit nova_retire_foreign names is on this machine"} {
		assert.Less(t, at(name), firstWrite, "%q runs after the play writes", name)
	}
	a, ok := tasks[at("nova_retire_foreign is a list")]["ansible.builtin.assert"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "nova_retire_foreign is not string and nova_retire_foreign is not mapping and nova_retire_foreign is iterable", asText(a["that"]))

	retire, ok := tasks[at("the units to retire")]["ansible.builtin.set_fact"].(map[string]any)
	require.True(t, ok)
	expr := asText(retire["service_retire"])
	guard := regexp.MustCompile(`\{%-\s*endif\s*-%\}`).FindAllStringIndex(expr, -1)
	require.NotEmpty(t, guard)
	foreign := regexp.MustCompile(`service_foreign_found`).FindStringIndex(expr)
	require.NotNil(t, foreign, "service_retire does not take the units nova_retire_foreign names")
	assert.Greater(t, foreign[0], guard[len(guard)-1][1], "the foreign units are retired only without nova_service_only")

	bootout := tasks[at("unload the retired (darwin")]
	assert.Contains(t, asText(bootout["ansible.builtin.command"]), "item.label | default(", "a foreign job is booted out by its Label")
	wait := at("wait until launchd has let go of the retired foreign units (darwin)")
	assert.Greater(t, wait, at("unload the retired (darwin"))
	for _, load := range []string{"load the enabled (darwin)", "start the enabled, stop the disabled (linux)"} {
		assert.Less(t, at("remove the retired unit files"), at(load))
		assert.Less(t, at("stop the retired (linux)"), at(load))
		assert.Less(t, wait, at(load))
	}

	g, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var gv map[string]any
	require.NoError(t, yaml.Unmarshal(g, &gv))
	assert.Equal(t, []any{}, gv["nova_retire_foreign"])
}
