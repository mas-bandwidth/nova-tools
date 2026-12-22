package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// /etc/tmpfiles.d/tmp.conf replaces systemd's tmp.conf of that name: /tmp ages out at 2 days, /var/tmp at 14
// (not by a directory's atime, which the hourly clean's walk refreshes), and these exactly, nothing more, are never
// aged (a line added here is a path that never leaves a tmpfs /tmp).
func TestHealthTmpAgeRuleIsExactlyTheseLines(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/health/files/tmp.conf")
	require.NoError(t, err)
	var rules []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rules = append(rules, l)
		}
	}
	assert.Equal(t, []string{
		"q /tmp 1777 root root 2d",
		"q /var/tmp 1777 root root abcmBM:14d",
		"x /tmp/systemd-private-*",
		"x /tmp/snap-private-tmp",
		"x /tmp/storage-run-*",
		"x /tmp/tmux-*",
		"x /tmp/.X11-unix",
		"x /tmp/.ICE-unix",
		"x /tmp/.XIM-unix",
		"x /tmp/.font-unix",
		"x /tmp/*.lock",
		"x /tmp/*.lck",
		"x /tmp/stella-runtime.*",
		"x /tmp/*-runtime.*",
		"x /var/tmp/nova-reserve",
	}, rules)

	tasks, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	s := string(tasks)
	for _, want := range []string{"src: tmp.conf", "dest: /etc/tmpfiles.d/tmp.conf", "tags: [tmp-age]"} {
		assert.Contains(t, s, want)
	}
	gate := strings.Index(s, "ansible.builtin.meta: end_host")
	require.Positive(t, gate)
	assert.Greater(t, strings.Index(s, "dest: /etc/tmpfiles.d/tmp.conf"), gate, "Linux only")
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\nnova_health_tmp_age: true\n")
}
