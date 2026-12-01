//go:build functional

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// services_retire_foreign_functional_test.go runs services.yml's checks and retirement tasks, as the play holds them
// and with its own vars, through ansible-core on localhost, over unit directories in the test's own temporary
// directory: a unit nova_retire_foreign names is retired (under nova_service_only too), --check lists it as
// WOULD-RETIRE, and a name no unit has, a glob, one of the play's own names or a string is refused before anything is
// removed. No unit is loaded or stopped: the tasks that call launchctl or systemctl are not in the run.

// retireForeignTasks are the play's tasks a run of the retirement needs, in the play's order.
var retireForeignTasks = []string{
	"nova_retire_units is a list",
	"nova_retire_foreign is a list",
	"every name nova_retire_foreign gives is an exact unit name",
	"nova_retire_foreign names none of this play's own units",
	"the units nova_retire_foreign names, in either place",
	"every unit nova_retire_foreign names is on this machine",
	"the launchd label of each unit nova_retire_foreign names (darwin)",
	"the units in either place",
	"the units this play wrote (they carry its mark)",
	"the units to retire",
	"an empty service list retires nothing unless asked",
	"what --check would retire",
	"remove the retired unit files",
}

// retireForeignPlay is a localhost playbook of services.yml's vars and the retirement tasks, ending in a line that
// prints the units the run retires as JSON.
func retireForeignPlay(t *testing.T) []byte {
	t.Helper()
	plays := servicesPlays(t)
	all := flattenTasks(t, tasksOf(t, plays[0]))
	tasks := []map[string]any{}
	for _, name := range retireForeignTasks {
		i := taskIndex(all, name)
		require.GreaterOrEqual(t, i, 0, "services.yml has no task %q", name)
		tasks = append(tasks, all[i])
	}
	tasks = append(tasks, map[string]any{"ansible.builtin.debug": map[string]any{"msg": "RETIRE={{ service_retire | to_json }}"}})
	b, err := yaml.Marshal([]map[string]any{{
		"hosts": "localhost", "connection": "local", "gather_facts": false,
		"vars": plays[0]["vars"], "tasks": tasks,
	}})
	require.NoError(t, err)
	return b
}

type retireRun struct {
	out     string
	err     error
	retired []map[string]any
}

// runRetire runs the retirement play over a home with the given extra vars; check adds --check.
func runRetire(t *testing.T, playbook string, vars map[string]any, check bool) retireRun {
	t.Helper()
	extra, err := json.Marshal(vars)
	require.NoError(t, err)
	args := []string{"-i", "localhost,", "-e", string(extra), playbook}
	if check {
		args = append(args, "--check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1")
	out, err := cmd.CombinedOutput()
	r := retireRun{out: string(out), err: err}
	if m := regexp.MustCompile(`"msg": "RETIRE=(.*)"`).FindStringSubmatch(r.out); m != nil {
		var s string
		require.NoError(t, json.Unmarshal([]byte(`"`+m[1]+`"`), &s), r.out)
		require.NoError(t, json.Unmarshal([]byte(s), &r.retired), r.out)
	}
	return r
}

// retireFixture is a login place and a system place in a temporary directory, the vars that point the play at them,
// and the playbook.
func retireFixture(t *testing.T, system string) (vars map[string]any, user string, playbook string) {
	t.Helper()
	dir := t.TempDir()
	user, sys := filepath.Join(dir, "user"), filepath.Join(dir, "system")
	require.NoError(t, os.MkdirAll(user, 0o755))
	require.NoError(t, os.MkdirAll(sys, 0o755))
	playbook = filepath.Join(dir, "retire.yml")
	require.NoError(t, os.WriteFile(playbook, retireForeignPlay(t), 0o644))
	vars = map[string]any{
		"nova_system": system, "nova_home": filepath.Join(dir, "home"), "service_system": false,
		"service_user_dir": user, "service_system_dir": sys,
		"nova_services":     []any{map[string]any{"name": "app", "argv": []any{"/bin/true"}}},
		"nova_service_only": "app", "nova_retire_units": []any{}, "nova_service_retire_all": false,
	}
	return vars, user, playbook
}

func withVar(vars map[string]any, k string, v any) map[string]any {
	out := map[string]any{}
	for key, val := range vars {
		out[key] = val
	}
	out[k] = v
	return out
}

func TestFunctionalServicesPlayRetiresANamedForeignUnit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestServicesPlayRetiresForeignUnitsBeforeLoading still runs")
	}

	t.Run("linux: --check lists it, a run removes it, under nova_service_only", func(t *testing.T) {
		t.Parallel()
		vars, user, playbook := retireFixture(t, "Linux")
		unit := filepath.Join(user, "example-app.service")
		other := filepath.Join(user, "example-other.service")
		require.NoError(t, os.WriteFile(unit, []byte("[Service]\nExecStart=/bin/true\n"), 0o644))
		require.NoError(t, os.WriteFile(other, []byte("[Service]\nExecStart=/bin/true\n"), 0o644))
		vars = withVar(vars, "nova_retire_foreign", []any{"example-app"})

		r := runRetire(t, playbook, vars, true)
		require.NoError(t, r.err, r.out)
		assert.Contains(t, r.out, "WOULD-RETIRE example-app.service on localhost ("+unit+")", r.out)
		assert.FileExists(t, unit, "--check changes nothing")

		r = runRetire(t, playbook, vars, false)
		require.NoError(t, r.err, r.out)
		require.Len(t, r.retired, 1, r.out)
		assert.Equal(t, unit, r.retired[0]["file"])
		assert.Equal(t, true, r.retired[0]["foreign"])
		assert.Equal(t, false, r.retired[0]["system"])
		assert.NoFileExists(t, unit, "the named unit is retired")
		assert.FileExists(t, other, "a unit not named is left as it is")
	})

	t.Run("refused before anything is removed", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			given any
			want  string
		}{
			{"a name no unit has", []any{"example-app", "com.example.absent"}, "nova_retire_foreign names com.example.absent, which no unit on localhost is"},
			{"a glob", []any{"example-*"}, "never a glob or a path"},
			{"a path", []any{"../example-app"}, "never a glob or a path"},
			{"one of the play's own", []any{"nova-service-app"}, "which this play writes"},
			{"a string, not a list", "example-app", "nova_retire_foreign must be a list"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				vars, user, playbook := retireFixture(t, "Linux")
				unit := filepath.Join(user, "example-app.service")
				require.NoError(t, os.WriteFile(unit, []byte("[Service]\nExecStart=/bin/true\n"), 0o644))
				r := runRetire(t, playbook, withVar(vars, "nova_retire_foreign", tc.given), false)
				require.Error(t, r.err, r.out)
				assert.Contains(t, r.out, tc.want, r.out)
				assert.FileExists(t, unit, "a refused run removes nothing")
			})
		}
	})

	t.Run("darwin: the job's Label is read from its plist", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("plutil"); err != nil {
			t.Skip("plutil is macOS's; the Linux subtest covers the retirement")
		}
		vars, user, playbook := retireFixture(t, "Darwin")
		unit := filepath.Join(user, "com.example.app.plist")
		require.NoError(t, os.WriteFile(unit, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>Label</key><string>com.example.job</string></dict></plist>
`), 0o644))
		vars = withVar(vars, "nova_retire_foreign", []any{"com.example.app"})

		r := runRetire(t, playbook, vars, true)
		require.NoError(t, r.err, r.out)
		assert.Contains(t, r.out, "WOULD-RETIRE com.example.app.plist on localhost ("+unit+")", r.out)
		require.Len(t, r.retired, 1, r.out)
		assert.Equal(t, "com.example.job", r.retired[0]["label"])
		assert.FileExists(t, unit, "--check changes nothing")

		r = runRetire(t, playbook, vars, false)
		require.NoError(t, r.err, r.out)
		assert.NoFileExists(t, unit, "the named unit is retired")
	})
}
