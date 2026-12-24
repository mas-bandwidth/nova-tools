package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// security_check_play_test.go is the structural half of the security-check play: the role writes only its own files
// (never an authorized_keys file, an sshd config, a login or a firewall rule), every refusal comes before its first
// write, the timer is hourly with a random delay, and the push token is never logged. The check itself runs against
// fixture machines in security_check_functional_test.go.

const securityCheckRole = "roles/security-check"

func securityCheckTasks(t *testing.T) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(securityCheckRole + "/tasks/main.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	return flattenTasks(t, mapsOf(t, raw))
}

func TestSecurityCheckWritesOnlyItsOwnFiles(t *testing.T) {
	t.Parallel()
	own := []string{"/usr/local/sbin/nova-security-check", "/etc/nova-security", "/var/lib/nova-security",
		"/etc/nova-security/expected.conf", "/etc/nova-security/push.conf", "/etc/nova-security/push.header",
		"/etc/systemd/system/nova-security-check.service", "/etc/systemd/system/nova-security-check.timer"}
	allowed := []string{"ansible.builtin.copy", "ansible.builtin.template", "ansible.builtin.file", "ansible.builtin.systemd_service",
		"ansible.builtin.command", "ansible.builtin.debug", "ansible.builtin.assert", "ansible.builtin.fail",
		"ansible.builtin.set_fact", "ansible.builtin.meta"}
	for _, task := range securityCheckTasks(t) {
		name := asText(task["name"])
		var mod string
		for k := range task {
			if strings.HasPrefix(k, "ansible.") {
				mod = k
			}
		}
		require.Contains(t, allowed, mod, "task %q uses %s, which the read-only role has no use for", name, mod)
		args, _ := task[mod].(map[string]any)
		switch mod {
		case "ansible.builtin.copy", "ansible.builtin.template", "ansible.builtin.file":
			p := asText(args["dest"]) + asText(args["path"])
			paths := []string{p}
			if p == "{{ item }}" {
				paths = asList(task["loop"])
			}
			for _, p := range paths {
				assert.Contains(t, own, p, "task %q writes %s, which is not the check's own", name, p)
			}
		case "ansible.builtin.command":
			cmd := asText(task[mod])
			assert.True(t, cmd == "systemctl start nova-security-check.service" || cmd == "cat /var/lib/nova-security/status.json",
				"task %q runs %q", name, cmd)
		case "ansible.builtin.systemd_service":
			if n := asText(args["name"]); n != "" {
				assert.Equal(t, "nova-security-check.timer", n, "task %q acts on another unit", name)
			}
		}
	}
}

func TestSecurityCheckRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	lastRefusal, firstWrite := -1, -1
	for i, task := range securityCheckTasks(t) {
		if task["ansible.builtin.assert"] != nil && strings.Contains(asText(task["name"]), "push token was written") {
			continue // reads the token's own write
		}
		if task["ansible.builtin.assert"] != nil {
			lastRefusal = i
		}
		if firstWrite < 0 && (task["ansible.builtin.copy"] != nil || task["ansible.builtin.template"] != nil || task["ansible.builtin.file"] != nil) {
			firstWrite = i
		}
	}
	require.GreaterOrEqual(t, firstWrite, 0)
	assert.Less(t, lastRefusal, firstWrite, "a refusal comes after a write")
}

func TestSecurityCheckTimerIsHourlyAndTheTokenUnlogged(t *testing.T) {
	t.Parallel()
	var timer, header map[string]any
	for _, task := range securityCheckTasks(t) {
		if c, ok := task["ansible.builtin.copy"].(map[string]any); ok {
			switch asText(c["dest"]) {
			case "/etc/systemd/system/nova-security-check.timer":
				timer = task
			case "/etc/nova-security/push.header":
				header = task
			}
		}
	}
	require.NotNil(t, timer)
	content := asText(timer["ansible.builtin.copy"].(map[string]any)["content"])
	for _, l := range []string{"OnCalendar=hourly\n", "RandomizedDelaySec={{ nova_security_check_delay }}\n", "Persistent=true\n", "WantedBy=timers.target\n"} {
		assert.Contains(t, content, l)
	}
	require.NotNil(t, header)
	assert.Equal(t, true, header["no_log"])
	assert.Equal(t, false, header["diff"])
	assert.Equal(t, "0600", asText(header["ansible.builtin.copy"].(map[string]any)["mode"]))
	assert.Contains(t, asText(header["ansible.builtin.copy"].(map[string]any)["content"]), "~ ':' ~ inventory_hostname) | hash('sha256')",
		"each machine's token is its own")
}

func TestSecurityCheckDefaultsAcceptBothPQSpellings(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(securityCheckRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, "{{ nova_sshd_pubkey_spellings }}", d["nova_security_check_pq_types"])
	assert.Equal(t, "{{ nova_sshd_pubkey_add }}", d["nova_security_check_sshd_accepts"])
	assert.Equal(t, map[string]any{}, d["nova_security_check_expect"], "no machine is expected by default: each run names its own")
	assert.True(t, slices.Contains(asList(d["nova_security_check_key_files"]), "/etc/ssh/recovery_authorized_keys"))
}

// The machines' pushes reach the uptime monitor on Gatus's port alone: the one grant into tag:uptime.
func TestSecurityCheckPushReachesOnlyGatus(t *testing.T) {
	t.Parallel()
	var into []string
	for _, r := range fleetPolicy()["grants"].([]any) {
		g := r.(map[string]any)
		if slices.Contains(g["dst"].([]any), any("tag:uptime")) {
			into = append(into, canon(g["src"])+" "+canon(g["dst"])+" "+canon(g["ip"]))
		}
	}
	assert.Equal(t, []string{`["tag:runner","tag:git","tag:infra"] ["tag:uptime"] ["tcp:8080"]`}, into)
}

// A run whose unit exited non-zero fails the play even when an earlier run left a green status file.
func TestSecurityCheckFailedRunFailsThePlay(t *testing.T) {
	t.Parallel()
	found := false
	for _, task := range securityCheckTasks(t) {
		if task["ansible.builtin.fail"] != nil && strings.Contains(asText(task["when"]), "security_check_run.rc | default(0)) != 0") {
			found = true
		}
	}
	assert.True(t, found, "no fail task reads the unit's exit status")
}

// A WSL entry is validated before anything is written: firewall wsl is a kind, public_judged_by names a machine, and
// windows: needs its count and a SHA-256; the template writes the Windows lines only for an entry with windows:.
func TestSecurityCheckWSLEntry(t *testing.T) {
	t.Parallel()
	var assertTask string
	for _, task := range securityCheckTasks(t) {
		if a, ok := task["ansible.builtin.assert"].(map[string]any); ok && strings.Contains(asText(task["name"]), "has an entry") {
			assertTask = strings.Join(asList(a["that"]), "\n")
		}
	}
	require.NotEmpty(t, assertTask)
	for _, want := range []string{"['ufw', 'nft', 'wsl', 'none']", "public_judged_by", "hyperv_allow_sha256 | default('') | string is match('^[0-9a-f]{64}$')",
		"hyperv_allow_count | default('') | string is match('^[0-9]+$')",
		"nova_security_check_expect[security_check_entry.public_judged_by].public_judged_by is not defined"} {
		assert.Contains(t, assertTask, want)
	}
	b, err := os.ReadFile(securityCheckRole + "/templates/expected.conf.j2")
	require.NoError(t, err)
	tpl := string(b)
	i := strings.Index(tpl, "{% if security_check_entry.windows is defined %}")
	require.GreaterOrEqual(t, i, 0, "the Windows lines are not conditional on windows:")
	for _, l := range []string{"windows_powershell", "windows_vmcreator", "windows_tailnet", "windows_hyperv_allow"} {
		assert.Greater(t, strings.Index(tpl, l), i, "%s is written outside the windows: block", l)
	}
	check, err := os.ReadFile(securityCheckRole + "/files/nova-security-check")
	require.NoError(t, err)
	assert.Contains(t, string(check), "-EncodedCommand", "the Windows script is passed encoded, so no quoting reaches Windows")
}

// A run with no push URL (a nexus_fleet run cannot hand over the key) never removes a machine's push files: the one
// task that removes them is gated on the explicit opt-out nova_security_check_push_remove, which defaults to false.
// security_check_push_play_functional_test.go runs those tasks through ansible-playbook.
func TestSecurityCheckPushlessRunKeepsPushFiles(t *testing.T) {
	t.Parallel()
	removers := 0
	for _, task := range securityCheckTasks(t) {
		args, ok := task["ansible.builtin.file"].(map[string]any)
		if !ok || asText(args["state"]) != "absent" {
			continue
		}
		paths := append([]string{asText(args["path"])}, asList(task["loop"])...)
		if !slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, "/etc/nova-security/push.") }) {
			continue
		}
		removers++
		assert.Contains(t, asText(task["when"]), "nova_security_check_push_remove | bool",
			"task %q removes the push files without the explicit opt-out", asText(task["name"]))
	}
	assert.Equal(t, 1, removers)
	b, err := os.ReadFile(securityCheckRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "\nnova_security_check_push_remove: false\n")
}
