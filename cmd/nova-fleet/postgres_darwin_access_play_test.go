package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// postgres_darwin_access_play_test.go is the structural half of the postgres role on macOS (roles/postgres/tasks/darwin.yml):
// it owns a Homebrew cluster's pg_hba.conf, pg_ident.conf and stale-lock guard only and ends there; no local connection is trusted, loopback
// takes a password but for nova_pg_loopback_trust's roles on the one database, the files are parsed by the server
// before the reload and proven after it, and a failure puts them back.

const pgDarwinFile = "roles/postgres/tasks/darwin.yml"

func TestPostgresOnMacOSManagesOnlyTheAccessFilesAndTheGuard(t *testing.T) {
	t.Parallel()
	tasks := roleFileTasks(t, "roles/postgres/tasks/main.yml")
	inc := taskIndex(tasks, "a Homebrew cluster on macOS, its access files only")
	end := taskIndex(tasks, "nothing else of the role applies on macOS")
	deb := taskIndex(tasks, "a Debian-family machine")
	require.GreaterOrEqual(t, inc, 0)
	assert.Equal(t, inc+1, taskIndex(tasks, "the guard against a lock file left by a power cut, on macOS"))
	assert.Equal(t, inc+2, end)
	assert.Less(t, end, deb)
	assert.Equal(t, "end_host", tasks[end]["ansible.builtin.meta"])
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", asText(tasks[end]["when"]))
}

func TestPostgresOnMacOSTrustsNoLocalConnection(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/postgres/templates/nova-pg-hba-darwin.conf.j2")
	require.NoError(t, err)
	hba := string(b)
	var rules []string
	for _, l := range strings.Split(hba, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "{%") {
			rules = append(rules, strings.Join(strings.Fields(l), " "))
		}
	}
	assert.Contains(t, rules, "local all all peer map=nova")
	assert.Contains(t, rules, "host all all 127.0.0.1/32 scram-sha-256")
	assert.Contains(t, rules, "host all all ::1/128 scram-sha-256")
	assert.Contains(t, hba, "[nova_pg_allow_cidr] + ([nova_pg_allow_cidr6]", "the tailnet's IPv6 range beside its IPv4 one")
	for _, r := range rules {
		if strings.HasSuffix(r, " trust") {
			assert.Contains(t, r, "{{ r }}", "the only trust is a role nova_pg_loopback_trust names: %s", r)
			assert.Contains(t, r, "{{ nova_pg_db }}", "on the one database: %s", r)
		}
	}
	trust := strings.Index(hba, "{% for r in nova_pg_loopback_trust %}")
	require.Positive(t, trust)
	assert.Less(t, trust, strings.Index(hba, "127.0.0.1/32            scram-sha-256"), "pg_hba takes the first line that matches")
	assert.Equal(t, "reject", rules[len(rules)-1][len(rules[len(rules)-1])-6:])

	ident, err := os.ReadFile("roles/postgres/templates/nova-pg-ident-darwin.conf.j2")
	require.NoError(t, err)
	assert.Contains(t, string(ident), `nova            /^(.*)$                 \1`, "every login is its own role")

	b, err = os.ReadFile("roles/postgres/defaults/main.yml")
	require.NoError(t, err)
	d := map[string]any{}
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, []any{"nova_read"}, d["nova_pg_loopback_trust"])
	assert.Equal(t, "fd7a:115c:a1e0::/48", d["nova_pg_allow_cidr6"])
}

func TestPostgresOnMacOSParsesBeforeReloadAndPutsBackOnFailure(t *testing.T) {
	t.Parallel()
	tasks := roleFileTasks(t, pgDarwinFile)
	parse := taskIndex(tasks, "the server reads the new files without an error")
	reload := taskIndex(tasks, "reloaded")
	proof := taskIndex(tasks, "the owner over the socket (peer)")
	require.GreaterOrEqual(t, parse, 0)
	assert.Less(t, parse, reload)
	assert.Less(t, reload, proof)
	assert.Contains(t, asText(tasks[parse]["ansible.builtin.shell"]), "from pg_hba_file_rules where error is not null")
	assert.Contains(t, asText(tasks[parse]["ansible.builtin.shell"]), "from pg_ident_file_mappings where error is not null")
	p := asText(tasks[proof]["ansible.builtin.shell"])
	assert.Contains(t, p, "-w -h 127.0.0.1")
	assert.Contains(t, p, `*"no password supplied"*`)
	rescue := mapsOf(t, roleTask(t, pgDarwinFile, "the change, applied and proven, or put back")["rescue"])
	require.Len(t, rescue, 3)
	assert.Contains(t, asText(rescue[0]["loop"]), "backup_file", "the files the templates replaced")
	assert.Contains(t, asText(rescue[1]["ansible.builtin.command"]), "reload")
	assert.Contains(t, asText(rescue[2]["ansible.builtin.fail"].(map[string]any)["msg"]), "PG ROLLED-BACK")

	pw := roleTask(t, pgDarwinFile, "each role of nova_pg_loopback_proof logs in on loopback with its password")
	assert.Contains(t, asText(pw["environment"].(map[string]any)["PGPASSWORD"]), "lookup('ansible.builtin.env', item.value)", "the password in the environment")
	assert.NotContains(t, asText(pw["ansible.builtin.command"]), "PGPASSWORD", "never an argument")
	stop := taskIndex(tasks, "every password the proof needs is in the control node's environment")
	assert.Less(t, stop, taskIndex(tasks, "pg_hba.conf (peer locally"), "a missing password stops the run before anything is written")
	for _, n := range []string{"pg_ident.conf (the map nova)", "pg_hba.conf (peer locally"} {
		assert.Equal(t, true, roleTask(t, pgDarwinFile, n)["ansible.builtin.template"].(map[string]any)["backup"])
	}
}
