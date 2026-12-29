package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// gate_sync_play_test.go pins what gate-sync.yml promises: neither gate-sync service can fail for good on systemd's
// start limit (2026-12-19 19:12Z: a burst of pushes hit the default, 5 starts in 10 s, and gate-sync.path failed with
// its service until a hand reset); the drain waits so a burst is one drain; the reconcile heals the path unit before
// anything else; the watch's push token is this machine's own, derived apart from its security check's, and never shown.

const gateSyncRole = "roles/gate-sync"

func gateSyncFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(gateSyncRole + "/" + name)
	require.NoError(t, err)
	return string(b)
}

// section returns the lines of one [Section] of a unit file.
func unitSection(unit, name string) string {
	var out []string
	in := false
	for _, l := range strings.Split(unit, "\n") {
		if strings.HasPrefix(l, "[") {
			in = l == "["+name+"]"
			continue
		}
		if in && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestGateSyncServicesHaveNoStartLimit(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"gate-sync.service.j2", "gate-sync-reconcile.service.j2"} {
		unit := gateSyncFile(t, "templates/"+u)
		assert.Regexp(t, regexp.MustCompile(`(?m)^StartLimitIntervalSec=0$`), unitSection(unit, "Unit"),
			"%s: StartLimitIntervalSec=0 in [Unit] (in [Service] systemd ignores it)", u)
		assert.NotContains(t, unit, "StartLimitBurst", u)
	}
	drain := unitSection(gateSyncFile(t, "templates/gate-sync.service.j2"), "Service")
	pre := strings.Index(drain, "ExecStartPre=/bin/sleep {{ nova_gate_sync_coalesce_sec }}")
	start := strings.Index(drain, "ExecStart=/usr/local/lib/gate-sync/gate_sync.py drain")
	require.GreaterOrEqual(t, pre, 0, "the drain waits first, so a burst of pushes is one drain")
	assert.Less(t, pre, start)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(gateSyncFile(t, "defaults/main.yml")), &d))
	assert.Greater(t, d["nova_gate_sync_coalesce_sec"], 0, "a wait of 0 lets a crash before the spool empties loop at once")
	assert.Equal(t, 15, d["nova_gate_sync_watch_lag_min"], "three missed 5-minute reconciles")
}

func TestGateSyncReconcileHealsThePathUnitFirst(t *testing.T) {
	t.Parallel()
	svc := unitSection(gateSyncFile(t, "templates/gate-sync-reconcile.service.j2"), "Service")
	var pres []string
	for _, l := range strings.Split(svc, "\n") {
		if v, ok := strings.CutPrefix(l, "ExecStartPre="); ok {
			pres = append(pres, v)
		}
	}
	require.NotEmpty(t, pres)
	assert.Equal(t, "+/usr/local/lib/gate-sync/heal", pres[0], "heal runs as root, before prep can fail the run")
	heal := gateSyncFile(t, "files/heal")
	assert.Contains(t, heal, "systemctl reset-failed gate-sync.path gate-sync.service")
	assert.Contains(t, heal, "systemctl start gate-sync.path")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(heal), "exit 0"), "heal never fails the reconcile")
}

func TestGateSyncPushTokenIsTheMachinesOwnAndNeverShown(t *testing.T) {
	t.Parallel()
	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(gateSyncFile(t, "tasks/main.yml")), &tasks))
	var header map[string]any
	for _, task := range tasks {
		if c, ok := task["ansible.builtin.copy"].(map[string]any); ok && c["dest"] == "/etc/gate-sync-watch/push.header" {
			header = task
			content, _ := c["content"].(string)
			assert.Contains(t, content, "~ ':gate-sync:' ~ inventory_hostname) | hash('sha256')",
				"a token of its own per machine, never the security check's sha256(<key>:<machine>)")
			assert.Equal(t, "0600", c["mode"])
		}
	}
	require.NotNil(t, header, "the push header task")
	assert.Equal(t, true, header["no_log"])
	assert.Equal(t, false, header["diff"])
	play := gateSyncFile(t, "../../gate-sync.yml")
	assert.NotContains(t, play, "nova_gate_sync_push_url:", "the Gatus URL is given, never a default in the play")
}

// The watch's unit runs as root to read fjsync's 0700 state, and can do nothing else with it.
func TestGateSyncWatchUnitIsReadOnly(t *testing.T) {
	t.Parallel()
	svc := unitSection(gateSyncFile(t, "templates/gate-sync-watch.service.j2"), "Service")
	for _, want := range []string{"ProtectSystem=strict", "CapabilityBoundingSet=CAP_DAC_READ_SEARCH", "NoNewPrivileges=yes"} {
		assert.Contains(t, svc, want)
	}
	assert.NotContains(t, svc, "ReadWritePaths")
}

// TestGateSyncConfIsShellWords: prep and protect source /etc/gate-sync.conf in bash (set -e), so each assignment's
// value is one shell word or quoted. 2026-12-19 20:24Z the play wrote "RETRY_DELAYS=5 30": bash ran "30" as a command
// (exit 127) and every reconcile failed on git-mas and git-robot until 12-22.
func TestGateSyncConfIsShellWords(t *testing.T) {
	t.Parallel()
	expr := regexp.MustCompile(`\{\{[^}]*\}\}`)
	assign := regexp.MustCompile(`^[A-Z_][A-Z0-9_]*=`)
	for _, l := range strings.Split(gateSyncFile(t, "templates/gate-sync.conf.j2"), "\n") {
		if strings.HasPrefix(l, "#") || strings.HasPrefix(l, "{%") || strings.TrimSpace(l) == "" {
			continue
		}
		require.Regexp(t, assign, l, "only assignments in the site file")
		v := l[strings.Index(l, "=")+1:]
		if strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) {
			continue
		}
		for _, e := range expr.FindAllString(v, -1) {
			assert.NotRegexp(t, `join\(\s*['"][^'"]*\s[^'"]*['"]\s*\)`, e, "%q: a join with whitespace, unquoted", l)
		}
		assert.NotRegexp(t, `\s`, expr.ReplaceAllString(v, "X"), "%q: whitespace in an unquoted value", l)
	}
}

// A site without pr_main has the site file, units and programs it had without the setting: every task that installs
// something for it is conditional on the list, and the site file's lines are too.
func TestGateSyncPullRequestMainIsOnlyForTheReposNamed(t *testing.T) {
	t.Parallel()
	conf := gateSyncFile(t, "templates/gate-sync.conf.j2")
	_, tail, found := strings.Cut(conf, "{% if gate_sync.pr_main | default([]) | length > 0 %}\n")
	require.True(t, found)
	assert.Contains(t, tail, `FORGE_MAIN="{{ gate_sync.pr_main | join(' ') }}"`)
	assert.True(t, strings.HasSuffix(tail, "{% endif %}\n"))
	assert.Equal(t, 1, strings.Count(conf, "FORGE_MAIN="))

	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(gateSyncFile(t, "tasks/main.yml")), &tasks))
	index := func(name string) int {
		for i, task := range tasks {
			if n, _ := task["name"].(string); strings.HasPrefix(n, name) {
				return i
			}
		}
		require.Fail(t, "no task", name)
		return -1
	}
	for _, name := range []string{"the pull request repos' copy of main", "where forge-main says", "forge-main's units", "forge-main's timer"} {
		assert.Equal(t, "gate_sync_pr_main | length > 0", tasks[index(name)]["when"], name)
	}
	assert.Equal(t, "gate_sync_pr_main | length == 0", tasks[index("no pull request repo, no forge-main")]["when"])

	siteFile := index("the site file")
	assert.Less(t, index("a machine with pull request repos needs pr_main said"), siteFile, "a run without the setting stops before it writes")
	assert.Less(t, index("a repo that leaves pr_main brings its last merges"), siteFile, "the sync force-pushes main once the site file lets it")
	assert.Contains(t, unitSection(gateSyncFile(t, "templates/forge-main.conf.j2"), "Service"), "ExecStartPre=-+/usr/local/lib/gate-sync/forge-main",
		"as root, and a failure does not stop the sync of the other repos")
}
