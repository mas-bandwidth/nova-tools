package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestHealthSwapWarnPctReachesTheReport: the swap's threshold defaults to the disk's, and both runs of the disk report
// (the hourly unit and the receipt the health watch reads under --check) are handed it, so a machine's registry
// swap_warn_pct (the inventory's nova_health_swap_warn_pct) quiets its swap in both.
func TestHealthSwapWarnPctReachesTheReport(t *testing.T) {
	t.Parallel()
	assert.Contains(t, fileText(t, "roles/health/defaults/main.yml"), "\nnova_health_swap_warn_pct: \"{{ nova_health_disk_warn_pct }}\"\n")
	tasks := fileText(t, "roles/health/tasks/main.yml")
	assert.Contains(t, tasks, "Environment=DISK_SWAP_WARN_PCT={{ nova_health_swap_warn_pct | int }}\n", "the hourly unit")
	assert.Contains(t, tasks, "DISK_NO_LOG=1 DISK_WARN_PCT={{ nova_health_disk_warn_pct }} DISK_SWAP_WARN_PCT={{ nova_health_swap_warn_pct | int }} ", "the receipt")
	report := fileText(t, "roles/health/files/nova-disk-report")
	assert.Contains(t, report, "SWAP_WARN=${DISK_SWAP_WARN_PCT:-$WARN}\n")
	assert.Contains(t, report, `[ "$swap_pct" -gt "$SWAP_WARN" ] && over="$over swap"`)
	assert.False(t, strings.Contains(report, `"$swap_pct" -gt "$WARN"`), "swap is judged by its own threshold only")
}
