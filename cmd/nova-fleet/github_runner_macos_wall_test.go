package main

import (
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// github_runner_macos_wall_test.go: the runner login's pf anchor lets it ask its resolvers and reach nothing on the
// LAN, link-local, the tailnet or IPv6 but its own loopback; the guard blocks it from every port another login listens
// on (TCP) or has bound (UDP), at every address of the machine ((self)), but those proven to authenticate, and fails
// closed; the run proves the wall as the login with controls; and the stock macOS places every login may write are named
// one by one for the proof (mini-m5, 2026-12-12). The guard's port pipeline and the proof's filter run on fixtures in
// github_runner_macos_guard_functional_test.go.

func TestMacRunnerLoginWall(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	assert.Equal(t, []any{}, d["github_runner_macos_listen_walled"], "a host_vars list: each walled listener named by hand")
	assert.Equal(t, []any{"100.100.100.100", "fd7a:115c:a1e0::53"}, d["github_runner_macos_dns"])
	assert.Equal(t, []any{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "fc00::/7", "fe80::/10"}, d["github_runner_macos_blocked_nets"])

	tasks := roleTaskFile(t, "macos-login.yml")
	rules := asText(runnerTask(t, tasks, "the packet filter's rules for the runner login")["ansible.builtin.copy"].(map[string]any)["content"])
	dns := strings.Index(rules, "port 53 user {{ github_runner_user }} keep state")
	block := strings.Index(rules, "block return out quick {{ 'inet6' if ':' in n else 'inet' }} proto { tcp, udp } from any to {{ n }} user {{ github_runner_user }}")
	v6 := strings.Index(rules, "block return out quick inet6 proto { tcp, udp } from any to ! ::1 user {{ github_runner_user }}")
	require.GreaterOrEqual(t, dns, 0, "a pass for each resolver")
	require.GreaterOrEqual(t, block, 0, "a block of each LAN, link-local and tailnet range")
	require.GreaterOrEqual(t, v6, 0, "no IPv6 but loopback: a LAN host's global address is not told from the Internet's")
	assert.Less(t, dns, block, "the resolvers' pass comes first (quick)")
	assert.Less(t, dns, v6)

	guard := asText(runnerTask(t, tasks, "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	for _, want := range []string{
		`ok={{ github_runner_macos_listen_ok | join('\n') | quote }}`,
		`tcp=$(/usr/sbin/lsof +c 0 -nP -iTCP -sTCP:LISTEN -F Lcn 2>/dev/null) || tcp=''`,
		`udp=$(/usr/sbin/lsof +c 0 -nP -iUDP -F Lcn 2>/dev/null) || udp=''`,
		`[ "$l" = "$u" ] && continue`,
		`awk '$1 == "nameserver" { print $2 }' /etc/resolv.conf`,
		`all) echo "block return out quick proto { tcp, udp } from any to (self) user $u" ;;`,
		`*) echo "block return out quick proto { tcp, udp } from any to (self) $block user $u" ;;`,
		"block=all",
		`grep -c -E 'to (100\.64\.0\.0/10|fd7a:115c:a1e0::/48) port (= )?(22|ssh)( |$)'`,
		`if ! cmp -s "$gen.new" "$gen" ||`,
		// R1: never an empty anchor, and a failure that is seen
		"/sbin/pfctl -a \"$a\" -f /etc/pf.anchors/nova-runner-login\n",
		"exit 1",
		// R2: a port another login listened on since boot is closed to the clients of the login's socket that takes it
		"seen=/var/run/nova-runner-login.ports",
		`[ -z "$squat" ] || echo "block return in quick proto tcp from any to (self) port { $squat} user $u"`,
		// an empty command name keeps its field
		`if (c == "") c = "-"`,
	} {
		assert.Contains(t, guard, want)
	}
	assert.NotContains(t, guard, " to self ", "(self): the machine's addresses as they are at each packet, not at load")
	assert.Less(t, strings.Index(guard, "/etc/resolv.conf"), strings.Index(guard, "cat /etc/pf.anchors/nova-runner-login"), "the resolvers' pass before the play's blocks")
	for _, task := range []string{"pf and the socket, as they are now (a read)", "the guard is loaded and has run"} {
		sh := asText(runnerTask(t, tasks, task)["ansible.builtin.shell"])
		assert.Contains(t, sh, `grep -c -E 'to (100\.64\.0\.0/10|fd7a:115c:a1e0::/48) port (= )?(22|ssh)( |$)'`, "%s: the two tailnet ssh rules, port 22 exactly", task)
	}
	fallback := strings.Index(guard, "/sbin/pfctl -a \"$a\" -f /etc/pf.anchors/nova-runner-login\n")
	assert.Less(t, strings.Index(guard, `if /sbin/pfctl -a "$a" -f "$gen.new"; then`), fallback, "the play's rules alone only when the generated ones fail")
	assert.Less(t, fallback, strings.LastIndex(guard, "exit 1"))

	walled := runnerTask(t, tasks, "the runner login reaches no other login's listener (as that login)")
	ws := asText(walled["ansible.builtin.shell"])
	for _, want := range []string{
		`case $h in '*' | 0.0.0.0 | '[::]') hs='127.0.0.1 ::1' ;;`,
		`if ! /usr/bin/nc -z -G 2 "$h" "$p" >/dev/null 2>&1; then echo "UNTESTED $l $c $h:$p"; continue; fi`,
		`if sudo -n -u "$u" /usr/bin/nc -z -G 2 "$h" "$p" >/dev/null 2>&1; then echo "LOGIN-REACHES $l $c $h:$p"; else echo "WALLED $l $c $h:$p"; fi`,
		`print("OWN-REACHES" if r.returncode == 0 else "OWN-REFUSED")`,
		// R4: the guard runs first (not under --check), so the rules tried are the rules as of now
		`{{ '' if ansible_check_mode else '/bin/sh ' ~ ((nova_shared_dir ~ '/libexec/nova-runner-login-guard.sh') | quote) ~ ' || echo GUARD-FAILED' }}`,
	} {
		assert.Contains(t, ws, want)
	}
	assert.Equal(t, false, walled["check_mode"], "a read, under --check too")
	var thats []string
	for _, v := range runnerTask(t, tasks, "the runner login reaches no other login's listener")["ansible.builtin.assert"].(map[string]any)["that"].([]any) {
		thats = append(thats, asText(v))
	}
	must := strings.Join(thats, "\n")
	for _, want := range []string{`'^WALLED \\S+ \\S+ (127\\.0\\.0\\.1|::1):'`, "'OWN-REACHES' in", "'GUARD-FAILED' not in", "'^LOGIN-REACHES ') | list | length == 0"} {
		assert.Contains(t, must, want, "not vacuous: a loopback listener root reaches and the login does not, the login's own server, the guard run, and no reach")
	}
	assert.Less(t, taskIndex(tasks, "the guard is loaded and has run"), taskIndex(tasks, "the runner login reaches no other login's listener (as that login)"), "after the guard has loaded the rules")
}

func TestMacRunnerLoginWritableAllowlistIsExactPaths(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	ok, isList := d["github_runner_macos_writable_ok"].([]any)
	require.True(t, isList)
	require.NotEmpty(t, ok)
	seen := map[string]bool{}
	for _, v := range ok {
		owner, p, cut := strings.Cut(asText(v), ":")
		require.True(t, cut, "%q: <owner>:<path>", asText(v))
		assert.Regexp(t, `^[a-z_][a-z0-9_-]*$`, owner, "%q: the owner it was judged with", asText(v))
		assert.True(t, strings.HasPrefix(p, "/"), "%q: an absolute path", p)
		assert.False(t, strings.ContainsAny(p, "*?["), "%q: exact, no glob", p)
		assert.False(t, strings.HasPrefix(p, "/Users/"), "%q: nothing in a home", p)
		assert.NotContains(t, p, "GarageBand", "an app's directory left 0777 is closed, not named")
		assert.NotContains(t, p, "16EA8236-245E-4DF8-9349-0F2CF4DA5F42", "%q: the runner login's own analytics come from its GeneratedUID at each run, not a host's GUID", p)
		assert.False(t, seen[p], "%q: named once", p)
		seen[p] = true
	}
	tasks := roleTaskFile(t, "macos-login.yml")
	proof := runnerTask(t, tasks, "what the runner login can read and write, as that login")
	env := proof["environment"].(map[string]any)
	assert.Equal(t, "{{ (github_runner_macos_writable_ok + github_runner_macos_own_analytics) | join('\n') }}", asText(env["PROOF_WRITABLE_OK"]))
	assert.Equal(t, "{{ (github_runner_macos_listen_ok + github_runner_macos_listen_walled) | join('\n') }}", asText(env["PROOF_LISTEN_OK"]))
	own := asText(proof["vars"].(map[string]any)["github_runner_macos_own_analytics"])
	assert.Contains(t, own, "github_runner_macos_guid_value is match('^[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}$')")
	assert.Contains(t, own, "github_runner_user ~ ':' ~ github_runner_macos_sfanalytics_dir", "the login's own analytics, owned by the login")
	assert.Less(t, taskIndex(tasks, "the runner login's GeneratedUID (a read)"), taskIndex(tasks, "what the runner login can read and write, as that login"))
	assert.Equal(t, "/private/var/protected/sfanalytics", asText(d["github_runner_macos_sfanalytics_dir"]))
}

// The worker's key proxy (nova-sprint worker, 127.0.0.1:<port>) spent the provider keys for any local caller until
// nova-sprint #879; until that is deployed everywhere, the guard's per-port block is its only wall. listen_ok exempts a
// listener from the block, so no entry of it may ever match the worker.
func TestMacRunnerLoginKeyProxyIsNeverExempt(t *testing.T) {
	t.Parallel()
	ok, isList := runnerDefaults(t)["github_runner_macos_listen_ok"].([]any)
	require.True(t, isList)
	for _, v := range ok {
		f := strings.Fields(asText(v))
		require.Len(t, f, 3, "%q: <login> <command> <port>", asText(v))
		matched, err := path.Match(f[1], "nova-sprint")
		require.NoError(t, err)
		assert.False(t, matched, "%q exempts the nova-sprint worker's key proxy from the runner login's wall", asText(v))
	}
	guard := asText(runnerTask(t, roleTaskFile(t, "macos-login.yml"), "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, guard, `[ "$l" = "$u" ] && continue`, "only the runner login's own listeners are left open")
	assert.Contains(t, guard, "from any to (self) $block user $u", "every other listener's port is blocked at every address, loopback included")
}
