//go:build functional

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// playTask is the services play's task named name (a prefix), as the play holds it.
func playTask(t *testing.T, name string) map[string]any {
	t.Helper()
	tasks := flattenTasks(t, tasksOf(t, servicesPlays(t)[0]))
	i := taskIndex(tasks, name)
	require.GreaterOrEqual(t, i, 0, "services.yml has no task %q", name)
	return tasks[i]
}

// runOwnPlay runs tasks on localhost with vars as extra vars (they win over a task's own vars, as the play's inputs),
// and returns ansible's output and its error.
func runOwnPlay(t *testing.T, tasks []map[string]any, vars map[string]any) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	dir := t.TempDir()
	b, err := yaml.Marshal([]map[string]any{{"hosts": "localhost", "connection": "local", "gather_facts": false, "tasks": tasks}})
	require.NoError(t, err)
	playbook := filepath.Join(dir, "play.yml")
	require.NoError(t, os.WriteFile(playbook, b, 0o644))
	extra, err := json.Marshal(vars)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", string(extra), playbook)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The unit of a record that runs as a login of its own, written by the play's own task: a system unit (in the
// system's directory) with User= that login, its home as HOME and working directory, its log under that home, and
// wanted by multi-user.target; a record without a user is the login's own unit, with no User= line.
func TestFunctionalServicesPlayWritesAnOwnLoginUnit(t *testing.T) {
	t.Parallel()
	task := playTask(t, "one unit per record")
	tmpl := task["ansible.builtin.template"].(map[string]any)
	src, err := filepath.Abs(filepath.Join("templates", "nova-service.service.j2"))
	require.NoError(t, err)
	tmpl["src"] = src
	task["become"] = false
	dir := t.TempDir()
	system, login := filepath.Join(dir, "system"), filepath.Join(dir, "user")
	require.NoError(t, os.Mkdir(system, 0o755))
	require.NoError(t, os.Mkdir(login, 0o755))
	out, err := runOwnPlay(t, []map[string]any{task}, map[string]any{
		"service_records": []map[string]any{
			{"name": "rm", "argv": []string{"/usr/bin/true"}, "keepalive": true, "every": 0, "keys": []string{}, "env": map[string]string{}, "user": "roadmap-robot", "log": "~/.local/state/nova/services/rm.log"},
			{"name": "plain", "argv": []string{"/usr/bin/true"}, "keepalive": true, "every": 0, "keys": []string{}, "env": map[string]string{}, "user": "", "log": "~/.local/state/nova/services/plain.log"},
		},
		"service_own_names": []string{"rm"}, "service_own_home": map[string]string{"roadmap-robot": "/srv/roadmap-robot"},
		"service_darwin": false, "service_system": false, "service_system_dir": system, "service_dir": login,
		"service_found": map[string]any{"results": []any{}}, "nova_home": "/home/nova", "nova_bin_dir": "/home/nova/.local/bin",
		"nova_tools_names": []string{}, "nova_service_path": "/usr/bin:/bin", "nova_service_memlock": "1G",
	})
	require.NoError(t, err, out)
	b, err := os.ReadFile(filepath.Join(system, "nova-service-rm.service"))
	require.NoError(t, err, out)
	unit := string(b)
	for _, want := range []string{"\nUser=roadmap-robot\n", "\nWorkingDirectory=/srv/roadmap-robot\n", `Environment="HOME=/srv/roadmap-robot"`,
		"\nStandardOutput=journal\nStandardError=journal\n", "WantedBy=multi-user.target", "# " + system + "/nova-service-rm.service: written"} {
		assert.Contains(t, unit, want)
	}
	assert.NotContains(t, unit, "append:", "root opens an append: file before dropping to User=, so an own-login unit logs to the journal")
	assert.NoFileExists(t, filepath.Join(login, "nova-service-rm.service"))
	b, err = os.ReadFile(filepath.Join(login, "nova-service-plain.service"))
	require.NoError(t, err, out)
	unit = string(b)
	assert.NotContains(t, unit, "User=")
	assert.Contains(t, unit, "\nWorkingDirectory=/home/nova\n")
	assert.Contains(t, unit, "StandardOutput=append:/home/nova/.local/state/nova/services/plain.log")
	assert.Contains(t, unit, "WantedBy=default.target")
}

// A record's place is the system's when it runs as a login of its own, else the login's: a marked unit in its own
// place is kept, and one in the other place (a record that moved) is retired.
func TestFunctionalServicesPlayRetiresAnOwnLoginUnitOnlyOutOfPlace(t *testing.T) {
	t.Parallel()
	retire := playTask(t, "the units to retire")
	show := map[string]any{"ansible.builtin.debug": map[string]any{"msg": "RETIRE={{ service_retire | map(attribute='file') | sort | join(',') }}"}}
	files := func(dir string, names ...string) map[string]any {
		var fs []map[string]string
		for _, n := range names {
			fs = append(fs, map[string]string{"path": dir + "/" + n})
		}
		return map[string]any{"item": dir, "files": fs}
	}
	found := []any{files("/sys", "nova-service-rm.service", "nova-service-plain.service"), files("/usr", "nova-service-rm.service", "nova-service-plain.service")}
	out, err := runOwnPlay(t, []map[string]any{retire, show}, map[string]any{
		"service_only": []string{}, "service_dir": "/usr", "service_system_dir": "/sys", "service_system": false,
		"service_names": []string{"rm", "plain"}, "service_own_names": []string{"rm"}, "nova_retire_units": []string{},
		"service_present": map[string]any{"results": found}, "service_marked": map[string]any{"results": found},
		"service_foreign_found": map[string]any{"results": []any{}}, "service_foreign_labels": map[string]any{"results": []any{}},
	})
	require.NoError(t, err, out)
	assert.Contains(t, out, `"msg": "RETIRE=/sys/nova-service-plain.service,/usr/nova-service-rm.service"`, out)
}

// The refusals, run by ansible-core: an own-login record on darwin, one that names keys, and one whose login the
// machine lacks each fail the play, naming the record; a login the machine has passes, and its home is read.
func TestFunctionalServicesPlayRefusesOwnLoginRecords(t *testing.T) {
	t.Parallel()
	tasks := []map[string]any{
		playTask(t, "no record runs as a login of its own on darwin"),
		playTask(t, "no record that runs as a login of its own names keys"),
		playTask(t, "the login of each record that runs as one of its own (linux)"),
		playTask(t, "every login a record runs as is on this machine (linux)"),
		playTask(t, "the home of each login a record runs as (linux)"),
		{"ansible.builtin.debug": map[string]any{"msg": "HOMES={{ service_own_home | to_json }}"}},
	}
	rec := func(user string, keys ...string) map[string]any {
		return map[string]any{"name": "rm", "user": user, "keys": append([]string{}, keys...)}
	}
	for _, c := range []struct {
		name   string
		darwin bool
		rec    map[string]any
		want   string
	}{
		{"darwin", true, rec("roadmap-robot"), "service rm runs as user roadmap-robot, which a darwin machine does not take"},
		{"keys", false, rec("roadmap-robot", "A_KEY"), "service rm runs as a login of its own and names keys"},
		{"no such login", false, rec("no-such-login-x1"), "no login no-such-login-x1, which service rm runs as"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, err := runOwnPlay(t, tasks, map[string]any{"service_darwin": c.darwin, "service_own_records": []any{c.rec}, "service_own_names": []string{"rm"}})
			require.Error(t, err, out)
			assert.Contains(t, strings.Join(strings.Fields(out), " "), c.want, out)
		})
	}
	if runtime.GOOS != "linux" {
		return // getent is a Linux command: the passing case runs where the play's own-login records run
	}
	me, err := user.Current()
	require.NoError(t, err)
	out, err := runOwnPlay(t, tasks, map[string]any{"service_darwin": false, "service_own_records": []any{rec(me.Username)}, "service_own_names": []string{"rm"}})
	require.NoError(t, err, out)
	assert.Contains(t, out, `HOMES={\"`+me.Username+`\": \"`+me.HomeDir+`\"}`, out)
}

// The root check, run by ansible-core over getent answers: a login whose uid is 0 is refused, naming the record; a
// system account (uid 993, as roadmap-robot is) passes: there is no uid floor.
func TestFunctionalServicesPlayRefusesARootLogin(t *testing.T) {
	t.Parallel()
	task := playTask(t, "no record runs as root (linux)")
	for _, c := range []struct {
		name, user, entry string
		refused           bool
	}{
		{"root", "root", "root:x:0:0:root:/root:/bin/bash", true},
		{"uid 0 under another name", "toor", "toor:x:0:0::/root:/bin/sh", true},
		{"a system account", "roadmap-robot", "roadmap-robot:x:993:981::/srv/roadmap-robot:/usr/sbin/nologin", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, err := runOwnPlay(t, []map[string]any{task}, map[string]any{
				"service_darwin": false, "service_own_records": []any{map[string]any{"name": "rm", "user": c.user}},
				"service_own_getent": map[string]any{"results": []any{map[string]any{"item": c.user, "rc": 0, "stdout": c.entry}}},
			})
			if !c.refused {
				require.NoError(t, err, out)
				return
			}
			require.Error(t, err, out)
			assert.Contains(t, strings.Join(strings.Fields(out), " "), "service rm runs as "+c.user+", whose uid is 0", out)
		})
	}
}

// The start task of a record that runs as a login of its own acts on the system's systemd as root, whatever scope
// the play's other units use: its scope and become, rendered by ansible-core.
func TestFunctionalServicesPlayStartsAnOwnLoginUnitInTheSystemScope(t *testing.T) {
	t.Parallel()
	task := linuxStateTask(t, servicesPlays(t))
	systemd := task["ansible.builtin.systemd_service"].(map[string]any)
	show := map[string]any{
		"vars":                  map[string]any{"scope_v": systemd["scope"], "become_v": task["become"], "env_v": task["environment"]},
		"ansible.builtin.debug": map[string]any{"msg": "SCOPE={{ scope_v }} BECOME={{ become_v }} ENV={{ env_v | to_json }}"}}
	for _, c := range []struct {
		name, want string
	}{
		{"rm", `SCOPE=system BECOME=True ENV={}`},
		{"plain", `SCOPE=user BECOME=False ENV={\"XDG_RUNTIME_DIR\": \"/run/user/1000\"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out, err := runOwnPlay(t, []map[string]any{show}, map[string]any{
				"item": map[string]any{"name": c.name}, "service_own_names": []string{"rm"}, "service_scope": "user", "service_system": false,
				"service_runtime": map[string]string{"XDG_RUNTIME_DIR": "/run/user/1000"},
			})
			require.NoError(t, err, out)
			assert.Contains(t, out, `"msg": "`+c.want+`"`, out)
		})
	}
}

// The unit template on its own: a unit with a user logs to the journal even when handed a log file, since systemd
// would open that file as root.
func TestFunctionalServiceUnitWithAUserNeverAppendsToAFile(t *testing.T) {
	t.Parallel()
	src, err := filepath.Abs(filepath.Join("templates", "nova-service.service.j2"))
	require.NoError(t, err)
	dest := filepath.Join(t.TempDir(), "unit.service")
	out, err := runOwnPlay(t, []map[string]any{{"ansible.builtin.template": map[string]any{"src": src, "dest": dest}}}, map[string]any{
		"l": map[string]any{"name": "rm", "keepalive": true}, "service_user": "roadmap-robot", "service_home": "/srv/rr", "service_log": "/srv/rr/x.log",
		"service_system": false, "service_system_dir": "/etc/systemd/system", "service_dir": "/x", "nova_home": "/home/nova", "nova_service_memlock": "1G",
		"service_env": map[string]string{}, "service_exec": []string{"/usr/bin/true"},
	})
	require.NoError(t, err, out)
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Contains(t, string(b), "\nStandardOutput=journal\nStandardError=journal\n")
	assert.NotContains(t, string(b), "append:")
}

// A multi-line argv word (an sh -c script) is one line of ExecStart: each line break the C escape systemd unquotes, never
// a raw one, which ends the setting and leaves the unit unloadable ("Unbalanced quoting").
func TestFunctionalServiceUnitMultiLineArgv(t *testing.T) {
	t.Parallel()
	src, err := filepath.Abs(filepath.Join("templates", "nova-service.service.j2"))
	require.NoError(t, err)
	dest := filepath.Join(t.TempDir(), "unit.service")
	out, err := runOwnPlay(t, []map[string]any{{"ansible.builtin.template": map[string]any{"src": src, "dest": dest}}}, map[string]any{
		"l": map[string]any{"name": "job", "every": 3600, "keepalive": false}, "service_user": "", "service_home": "/home/nova", "service_log": "/home/nova/job.log",
		"service_system": false, "service_system_dir": "/etc/systemd/system", "service_dir": "/x", "nova_home": "/home/nova", "nova_service_memlock": "1G",
		"service_env": map[string]string{"NOTE": "a\nb"}, "service_exec": []string{"/bin/sh", "-c", "set -u\necho \"$HOME\"\nexit 0\n"},
	})
	require.NoError(t, err, out)
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Contains(t, string(b), `ExecStart="/bin/sh" "-c" "set -u\necho \"$$HOME\"\nexit 0\n"`+"\n")
	assert.Contains(t, string(b), `Environment="NOTE=a\nb"`+"\n")
}
