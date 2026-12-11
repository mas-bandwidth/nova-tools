package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A record that runs as a login of its own is refused on darwin, with keys, or for a login the machine lacks, each
// before the play writes anything: every refusal comes before the first task that installs or writes.
func TestServicesPlayRefusesAnOwnLoginRecordBeforeWriting(t *testing.T) {
	t.Parallel()
	tasks := flattenTasks(t, tasksOf(t, servicesPlays(t)[0]))
	first := taskIndex(tasks, "pam_systemd, which the login's own systemd needs")
	require.GreaterOrEqual(t, first, 0)
	for _, w := range []string{"the unit directory", "the directory of each record's log", "one unit per record"} {
		i := taskIndex(tasks, w)
		require.GreaterOrEqual(t, i, 0, w)
		first = min(first, i)
	}
	for _, name := range []string{
		"no record runs as a login of its own on darwin",
		"no record that runs as a login of its own names keys",
		"every login a record runs as is on this machine (linux)",
	} {
		i := taskIndex(tasks, name)
		require.GreaterOrEqual(t, i, 0, name)
		assert.Less(t, i, first, "%q runs before anything is written", name)
		a, ok := tasks[i]["ansible.builtin.assert"].(map[string]any)
		require.True(t, ok, name)
		assert.Contains(t, asText(a["fail_msg"]), "nothing was written", name)
	}
}
