package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// postgres_guard_play_test.go is the structural half of the stale-lock guard on macOS
// (roles/postgres/tasks/darwin-guard.yml): Homebrew's plist is looked for and never written, a cluster it does not run
// gets no guard, and check mode loads nothing. postgres_guard_functional_test.go runs the script.

const pgGuardFile = "roles/postgres/tasks/darwin-guard.yml"

func TestPostgresGuardNeverWritesHomebrewsPlist(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(pgGuardFile)
	require.NoError(t, err)
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "nova_pg_brew_label") && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			assert.NotContains(t, l, "dest:", l)
		}
	}
	tmpl, err := os.ReadFile("roles/postgres/templates/com.nova.postgres-guard.plist.j2")
	require.NoError(t, err)
	assert.Contains(t, string(tmpl), "<string>gui/{{ pgg_hba.stat.uid }}/{{ nova_pg_brew_label }}</string>")
	assert.Contains(t, string(tmpl), "<key>RunAtLoad</key><true/>")
	assert.NotContains(t, string(tmpl), "KeepAlive", "a run with nothing to do ends")
}

func TestPostgresGuardIsInstalledOnlyForAClusterHomebrewRuns(t *testing.T) {
	t.Parallel()
	block := mapsOf(t, roleTask(t, pgGuardFile, "the stale-lock guard, as the cluster's owner")["block"])
	seen := false
	for _, task := range block {
		if seen {
			assert.Contains(t, asText(task["when"]), "pgg_brew.stat.exists", "%v", task["name"])
		}
		seen = seen || task["name"] == "Homebrew's launchd job for the cluster"
	}
	require.True(t, seen)
	load := block[len(block)-1]
	assert.Contains(t, asText(load["when"]), "not ansible_check_mode")
	assert.NotContains(t, asText(load["ansible.builtin.shell"]), "nova_pg_brew_label", "the guard's own job alone is loaded")
}
