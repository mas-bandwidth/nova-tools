package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// /etc/tmpfiles.d/tmp.conf replaces systemd's tmp.conf of that name: /tmp and /var/tmp are made with their modes and aged
// by nothing there (the disk guard ages them, whole entries, keeping a .keep and an open file), except /tmp on a machine
// whose 2-day line is held, which keeps the stock 10 days; and these exactly, nothing more, are never aged (a line added
// here is a path that never leaves a tmpfs /tmp).
func TestHealthTmpAgeRuleIsExactlyTheseLines(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/health/templates/tmp.conf.j2")
	require.NoError(t, err)
	var rules []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rules = append(rules, l)
		}
	}
	assert.Equal(t, []string{
		"{% if inventory_hostname in nova_health_tmp_hold_hosts %}",
		"q /tmp 1777 root root 10d",
		"{% else %}",
		"q /tmp 1777 root root -",
		"{% endif %}",
		"q /var/tmp 1777 root root -",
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
	for _, want := range []string{"src: tmp.conf.j2", "dest: /etc/tmpfiles.d/tmp.conf", "tags: [tmp-age, disk-guard]",
		"when: nova_health_tmp_age | bool and nova_health_disk_guard | bool"} {
		assert.Contains(t, s, want)
	}
	gate := strings.Index(s, "ansible.builtin.meta: end_host")
	require.Positive(t, gate)
	assert.Greater(t, strings.Index(s, "dest: /etc/tmpfiles.d/tmp.conf"), gate, "Linux only")
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\nnova_health_tmp_age: true\n")
}

// The disk guard's wiring: the held machines never get the 2-day /tmp sweep (nor tmp.conf's 2-day line), /var/tmp ages
// at 14 days everywhere, the guard and tmp.conf are applied together (both tmp-age), and the hold, the journal caps and the
// managed play are where the defaults say.
func TestHealthDiskGuardWiring(t *testing.T) {
	t.Parallel()
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	ds := string(d)
	for _, want := range []string{
		"\nnova_health_disk_guard: true\n",
		"\nnova_health_tmp_hold_hosts: [amd-1, amd-2, amd-3, intel]\n",
		"\nnova_health_disk_guard_tmp_age_min: 2880 ",
		"\nnova_health_disk_guard_var_tmp_age_min: 20160 ",
		"\nnova_health_disk_guard_warn_pct: 85\n",
		"\nnova_health_disk_guard_hold_pct: 90\n",
		"\nnova_health_disk_hold_labels: [nexus-pr, nexus-pr-large]\n",
		"\nnova_health_disk_hold_in_check: false\n",
		"\nnova_health_disk_guard_never_owners: [glenn]\n",
		"\nnova_health_journal_max_use_hosts: {hetzner-2: 2G, hetzner-3: 2G}\n",
		"\nnova_health_managed_journal_max_use: 2G\n",
		"+ nova_health_disk_clean_work_never }}",
	} {
		assert.Contains(t, ds, want)
	}
	m, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	ms := string(m)
	assert.Contains(t, ms, `([] if inventory_hostname in nova_health_tmp_hold_hosts else ['/tmp=' ~ nova_health_disk_guard_tmp_age_min])`)
	assert.Contains(t, ms, `['/var/tmp=' ~ nova_health_disk_guard_var_tmp_age_min]`)
	block := ms[strings.Index(ms, "# ---- the disk guard:"):strings.Index(ms, "- name: the changes, applied now")]
	assert.Equal(t, strings.Count(block, "\n- name: "), strings.Count(block, "tags: [tmp-age, disk-guard]"), "every guard task goes with tmp.conf (tmp-age)")
	assert.Contains(t, ms, "nova_health_journal_max_use_hosts[inventory_hostname] | default(nova_health_journal_max_use)")
	assert.Contains(t, ms, "include_tasks: { file: disk_hold.yml, apply: { tags: [disk-guard] } }")
	h, err := os.ReadFile("roles/health/tasks/disk_hold.yml")
	require.NoError(t, err)
	hs := string(h)
	assert.Contains(t, hs, "lookup('env', 'GH_TOKEN') | length > 0", "GitHub only with a token, never a keychain login")
	assert.Contains(t, hs, "and (not ansible_check_mode or nova_health_disk_hold_in_check | default(false) | bool)", "--check acts only when asked")
	assert.Equal(t, 3, strings.Count(hs, "  when: health_hold_act | bool and health_hold_"), "the record dir and both GitHub writes need the token and the check rule")
	assert.Less(t, strings.Index(hs, "kept on the machine first"), strings.Index(hs, "the hold labels, off on GitHub"), "the record before the labels go")
	p, err := os.ReadFile("health.yml")
	require.NoError(t, err)
	assert.Contains(t, string(p), "  hosts: managed\n")
	assert.Contains(t, string(p), "tasks_from: managed\n")
	s, err := os.ReadFile("roles/health/files/nova-sites-keep")
	require.NoError(t, err)
	for _, cmd := range []string{"rm ", "rmdir", "unlink", "-delete", "mv "} {
		assert.NotContains(t, string(s), cmd, "nova-sites-keep removes nothing")
	}
}

// The /dev/null guard (tasks/devnull.yml) is on every Linux machine of the health play and of the managed group, and a
// /dev/null that is not the null device fails the run by name.
func TestHealthDevnullGuardWiring(t *testing.T) {
	t.Parallel()
	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "\nnova_health_devnull_guard: true\n")
	m, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	ms := string(m)
	gate := strings.Index(ms, "ansible.builtin.meta: end_host")
	require.Positive(t, gate)
	assert.Greater(t, strings.Index(ms, "include_tasks: { file: devnull.yml"), gate, "Linux only")
	assert.Contains(t, ms, "+ (health_devnull_wrong | default([]))\n")
	g, err := os.ReadFile("roles/health/tasks/managed.yml")
	require.NoError(t, err)
	assert.Contains(t, string(g), "include_tasks: devnull.yml")
	assert.Contains(t, string(g), "fail_msg: \"HEALTH FAIL {{ inventory_hostname }}: {{ health_devnull_wrong | join('; ') }}\"")
	u, err := os.ReadFile("roles/health/tasks/devnull.yml")
	require.NoError(t, err)
	for _, want := range []string{"OnUnitActiveSec=60s", "ExecStart=/usr/local/sbin/nova-devnull-guard /dev/null", "DEVNULL_DRY: \"1\"",
		"StandardInput=data", "LogLevelMax=notice", "'/dev/null is not the null device: '", "'/dev/null was put back: '", "-mmin -{{ nova_health_devnull_window_min | int }}"} {
		assert.Contains(t, string(u), want)
	}
}
