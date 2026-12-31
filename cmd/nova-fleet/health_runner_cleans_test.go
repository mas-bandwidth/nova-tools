package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every runner login gets a disk clean of its own (nova-disk-clean-<login>), its Go build cache with it. The play finds the
// logins from the runner units. A runner's home is 0750, so a look without root sees nothing in it: read as the fleet
// login, or asked for a directory a newer runner never makes, the lookup named no login and the clean was left out in
// silence (hetzner-1, 2026-12-30: 49 GB of Go cache; the other machines kept the units of 2026-12-02).
func TestHealthRunnerCleansLookupIsRootsAndNeedsNoDirectory(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	_, task, found := strings.Cut(string(b), "- name: the runners' logins and TMPDIRs\n")
	require.True(t, found)
	task, _, found = strings.Cut(task, "\n- name: ")
	require.True(t, found)
	task, _, _ = strings.Cut(task, "\n\n")
	assert.Contains(t, task, "\n  become: true", "a runner's home is closed to the fleet login")
	assert.Contains(t, task, `echo "$u $h $t"`)
	assert.Contains(t, task, `[ -n "$h" ] || continue`, "a unit naming a login that is gone would clean /.cache")
	assert.NotContains(t, task, `[ -d "$t" ]`, "a login is cleaned whether or not its TMPDIR is there: nova-disk-clean skips a missing one")
}
