package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// On a Mac the health role does one thing: the Go build cache's trim, from the cache `go env GOCACHE` names for the
// login, hourly from a LaunchDaemon run as the login. None of the Linux tasks run there.
func TestHealthOnDarwinTrimsOnlyTheGoCache(t *testing.T) {
	t.Parallel()
	main, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	m := string(main)
	inc := strings.Index(m, "include_tasks: darwin.yml")
	end := strings.Index(m, "ansible.builtin.meta: end_host")
	require.True(t, inc > 0 && end > inc, "darwin.yml is included before the Linux-only end_host")
	d, err := os.ReadFile("roles/health/tasks/darwin.yml")
	require.NoError(t, err)
	for _, want := range []string{"go env GOCACHE", "/Library/LaunchDaemons/com.nova.go-cache-clean.plist", "<key>UserName</key>",
		"<key>StartInterval</key>", "launchctl bootstrap system", "nova-go-cache-clean",
		"launchctl bootout \"$l\" || { echo \"bootout $l failed\" >&2; exit 1; }", "when: not health_gocache_on | bool", "health_gocache_dir is not match('/Volumes/')"} {
		assert.Contains(t, string(d), want)
	}
	for _, linux := range []string{"systemd", "/tmp", "DISK_CLEAN_DIRS"} {
		assert.NotContains(t, string(d), linux, "no temp-dir or Linux cleanup on a Mac")
	}
}

// The reserve capacity is set on Linux and on a Mac, only for a machine nova_reserve_slots names, only while nothing is
// held, and never as root: a held slot is a reported skip, not a failure.
func TestHealthSetsTheNamedReserveCapacity(t *testing.T) {
	t.Parallel()
	main, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	m := string(main)
	inc := strings.Index(m, "include_tasks: reserve.yml")
	end := strings.Index(m, "ansible.builtin.meta: end_host")
	require.True(t, inc > 0 && end > inc, "reserve.yml is included before the Linux-only end_host")
	assert.Contains(t, m[:end], "when: inventory_hostname in nova_reserve_slots", "a machine not named keeps its capacity")
	r, err := os.ReadFile("roles/health/tasks/reserve.yml")
	require.NoError(t, err)
	for _, want := range []string{"status, --dir", "set, --slots", "select('match', '^(slot[0-9]+|gate|all) held')",
		"when: health_reserve_change | bool and health_reserve_held | length == 0", "RESERVE-CAPACITY SKIP",
		"'capacity in use' not in health_reserve_set.stderr", "'is not a reservation directory' not in health_reserve_status.stderr"} {
		assert.Contains(t, string(r), want)
	}
	assert.NotContains(t, string(r), "become", "the capacity is the login's to set")
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\nnova_reserve_slots: {}\n", "no machine is named by default")
}

// A machine without nova-reserve keeps the rest of the health play: the capacity is skipped with a named line before
// any nova-reserve command runs.
func TestHealthReserveSkipsAMachineWithoutNovaReserve(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/health/tasks/reserve.yml")
	require.NoError(t, err)
	r := string(b)
	stat := strings.Index(r, `ansible.builtin.stat: { path: "{{ nova_bin_dir }}/nova-reserve"`)
	skip := strings.Index(r, "no {{ nova_bin_dir }}/nova-reserve;")
	block := strings.Index(r, "when: health_reserve_bin.stat.exists\n  block:")
	status := strings.Index(r, `"{{ nova_bin_dir }}/nova-reserve", status`)
	require.True(t, stat > 0 && skip > stat && block > skip && status > block, "stat, then the skip line, then every nova-reserve command inside the block")
}
