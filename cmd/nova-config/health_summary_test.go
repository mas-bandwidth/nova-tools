package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The health play's summary for the fleet page (cmd/nova-fleet/roles/health/tasks/summary.yml) reads as the page
// expects: its golden, which the play's functional test compares the written file with, parsed here line by line.
func TestTheHealthPlaysSummaryParses(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "nova-fleet", "testdata", "health", "summary.txt"))
	require.NoError(t, err)
	at := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	h := parseHealth("# nova-fleet health summary: one block per machine of this run, written by the health play\n"+string(b), at)
	for _, c := range []struct {
		host, state, why, disk, clean string
	}{
		{"bench-1", "ok", "", "root=45% home=81% swap=0%", "last run at 2026-02-28 18:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-02-28 18:00:09 UTC"},
		{"bench-2", "fail", "DISK-WARN bench-2 root=96% swap=0% over 85%: root; journal not persistent", "root=96% swap=0%", "none"},
		{"bench-3", "unreachable", "the health run could not reach it", "", ""},
		{"bench-4", "fail", "another reason (read the health run)", "", ""},
		{"bench-5", "fail", "another reason (read the health run); another reason (read the health run)", "root=1%", "last run at 2026-02-28 18:00:00 UTC (timer): removed 1 (1.0 GiB)"},
		{"mac-1", "fail", "sshd -t refuses the live config", "", "last run at 2026-02-28 19:00:00 UTC (timer): removed 0 (0 B), ended 2026-02-28 19:00:01 UTC"},
		{"mac-2", "ok", "", "", "unrecognised (read the health run)"},
	} {
		t.Run(c.host, func(t *testing.T) {
			got, ok := h.Hosts[c.host]
			require.True(t, ok)
			assert.Equal(t, c.state, got.State)
			assert.Equal(t, c.why, got.Why)
			assert.Equal(t, c.disk, got.Disk)
			assert.Equal(t, c.clean, got.Clean)
		})
	}
	assert.Len(t, h.Hosts, 7)
}
