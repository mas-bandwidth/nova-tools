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
// on (TCP) or has bound (UDP), at every address of the machine (a table it writes, <nova_runner_self>: macOS's pf fills
// (self) from no interface, so a rule naming it matched nothing, the MacBook, 2026-12-22), lets it open its own servers'
// ports there and refuses every other, but those proven to authenticate, and fails closed; the run proves the wall as
// the login with controls, on loopback, and fails when pf is off or the anchor is not loaded; and the stock macOS places
// every login may write, and the stock unix sockets it may connect to, are named one by one for the proof. The guard's
// port pipeline, its rules (parsed by pfctl -n on a Mac) and the proof's filters run on fixtures in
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
		// the machine's addresses: a table of the guard's, loopback whole, never (self)
		`echo "table <nova_runner_self> const { 127.0.0.0/8 ::1 $addrs}"`,
		`addrs=$(/sbin/ifconfig -a 2>/dev/null | self_addrs) || addrs=''`,
		`all) echo "block return out quick proto { tcp, udp } from any to <nova_runner_self> user $u" ;;`,
		`*) echo "block return out quick proto { tcp, udp } from any to <nova_runner_self> $block user $u" ;;`,
		// then the login's own ports pass, and every other port of the machine is refused
		`[ -z "$selfok" ] || echo "pass out quick proto tcp from any to <nova_runner_self> port { $selfok } user $u keep state"`,
		`echo "pass out quick proto { tcp, udp } from any to <nova_runner_self> port $own user $u keep state"`,
		`echo "block return out quick proto { tcp, udp } from any to <nova_runner_self> user $u"`,
		"own={{ github_runner_macos_own_ports | quote }}",
		"selfok={{ github_runner_macos_self_tcp_ok | join(' ') | quote }}",
		"block=all",
		`grep -c -E 'to (100\.64\.0\.0/10|fd7a:115c:a1e0::/48) port (= )?(22|ssh)( |$)'`,
		`grep -c -E 'to (<nova_runner_self>|127\.0\.0\.0/8) user ')" -lt 2 ]`,
		`if ! cmp -s "$gen.new" "$gen" ||`,
		// R1: never an empty anchor and never an open loopback, and a failure that is seen
		`{ cat "$static"; echo "block return out quick proto { tcp, udp } from any to { 127.0.0.0/8, ::1 } user $u"; } | /sbin/pfctl -o none -a "$a" -f -` + "\n",
		"exit 1",
		// R2: a port another login listened on since boot is closed to the clients of the login's socket that takes it
		"seen=/var/run/nova-runner-login.ports",
		`[ -z "$squat" ] || echo "block return in quick proto tcp from any to <nova_runner_self> port { $squat} user $u"`,
		// an empty command name keeps its field
		`if (c == "") c = "-"`,
	} {
		assert.Contains(t, guard, want)
	}
	assert.NotContains(t, guard, " to self ", "the machine's addresses as the guard reads them at each run, not pfctl's at load")
	assert.NotContains(t, guard, "to (self)", "macOS's pf fills (self) from no interface: a rule naming it matches nothing")
	b, e := strings.Index(guard, "# BEGIN guard_rules"), strings.Index(guard, "# END guard_rules")
	require.True(t, b >= 0 && e > b, "the guard's rules are one piece")
	gr := guard[b:e]
	order := []string{
		"table <nova_runner_self>",
		"for r in $resolvers; do",
		`cat "$static"`,
		`from any to <nova_runner_self> $block user $u`,
		`port { $selfok } user $u keep state`,
		`port $own user $u keep state`,
		`echo "block return out quick proto { tcp, udp } from any to <nova_runner_self> user $u"`,
	}
	for i := 1; i < len(order); i++ {
		// the last is the refusal of every port, which the lsof-failed case also writes before any pass
		at := strings.Index
		if i == len(order)-1 {
			at = strings.LastIndex
		}
		assert.Less(t, strings.Index(gr, order[i-1]), at(gr, order[i]), "%s before %s (quick: the first match wins)", order[i-1], order[i])
	}
	for _, task := range []string{"pf and the socket, as they are now (a read)", "the guard is loaded and has run"} {
		sh := asText(runnerTask(t, tasks, task)["ansible.builtin.shell"])
		assert.Contains(t, sh, `grep -c -E 'to (100\.64\.0\.0/10|fd7a:115c:a1e0::/48) port (= )?(22|ssh)( |$)'`, "%s: the two tailnet ssh rules, port 22 exactly", task)
		assert.Contains(t, sh, `grep -c -E 'to (<nova_runner_self>|127\.0\.0\.0/8) user ')`, "%s: the loopback refusal is loaded", task)
	}
	assert.Contains(t, asText(runnerTask(t, tasks, "the guard is loaded and has run")["when"]), "'^LOOPBACK ([2-9]|[1-9][0-9]+)$'", "an anchor without its loopback refusal runs the guard")
	fallback := strings.Index(guard, `| /sbin/pfctl -o none -a "$a" -f -`+"\n")
	assert.Less(t, strings.Index(guard, `if /sbin/pfctl -o none -a "$a" -f "$gen.new"; then`), fallback, "the play's rules and a closed loopback only when the generated ones fail")
	assert.Less(t, fallback, strings.LastIndex(guard, "exit 1"))

	walled := runnerTask(t, tasks, "the runner login reaches no other login's listener (as that login)")
	ws := asText(walled["ansible.builtin.shell"])
	for _, want := range []string{
		`case $h in '*' | 0.0.0.0 | '[::]') hs='127.0.0.1 ::1' ;;`,
		`if ! /usr/bin/nc -z -G 2 "$h" "$p" >/dev/null 2>&1; then echo "UNTESTED $l $c $h:$p"; continue; fi`,
		`if sudo -n -u "$u" /usr/bin/nc -z -G 2 "$h" "$p" >/dev/null 2>&1; then echo "LOGIN-REACHES $l $c $h:$p"; else echo "WALLED $l $c $h:$p"; fi`,
		// fails closed: pf off, no anchor in the main rules, or no loopback refusal in it
		`/sbin/pfctl -s info 2>/dev/null | grep -q '^Status: Enabled' || echo PF-DISABLED`,
		`grep -q '^anchor "com.apple/\*"' || echo PF-NO-MAIN-ANCHOR`,
		`|| echo PF-NO-LOOPBACK-WALL`,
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
	for _, want := range []string{
		"select('match', '^PF-') | list | length == 0",
		`select('match', '^OWN-REACHES (tcp|udp) (127\\.0\\.0\\.1|::1):') | list | length == 4`,
		`select('match', '^PROBE-WALLED (tcp|udp) (127\\.0\\.0\\.1|::1):') | list | length == 4`,
		"select('match', '^(PROBE-(REACHES|UNTESTED)|OWN-REFUSED) ') | list | length == 0",
		"'GUARD-FAILED' not in", "'^LOGIN-REACHES ') | list | length == 0",
	} {
		assert.Contains(t, must, want, "not vacuous: pf on with the anchor, the login's own listener taking its own connection on each of the four (the control), root's four refused to it, the guard run, and no reach")
	}
	lines := asText(runnerTask(t, tasks, "the runner login reaches no other login's listener")["vars"].(map[string]any)["github_runner_macos_wall_lines"])
	assert.Contains(t, lines, "github_runner_macos_walled.stdout_lines | default([]) + github_runner_macos_probe.stdout_lines | default([])", "the listeners' tries and the probe's, judged together")
	assert.Less(t, strings.Index(ws, "' || echo GUARD-FAILED'"), strings.Index(ws, "echo PF-DISABLED"), "pf read after the guard ran")
	assert.Less(t, taskIndex(tasks, "the runner login reaches no other login's listener (as that login)"), taskIndex(tasks, "the runner login reaches no loopback port but its own, with controls (as that login)"), "the probe after the guard ran")

	// the probe: root's four below the ephemeral range, the login's own four as the control, and the race measured
	probe := runnerTask(t, tasks, "the runner login reaches no loopback port but its own, with controls (as that login)")
	assert.Equal(t, false, probe["check_mode"])
	assert.Equal(t, true, probe["become"])
	ps := probe["ansible.builtin.script"].(map[string]any)
	assert.Equal(t, "macos-runner-wall-probe.py {{ github_runner_user | quote }} /var/run/nova-runner-login.ports", asText(ps["cmd"]))
	assert.Equal(t, "/usr/bin/python3", asText(ps["executable"]))
	py := readRoleFile(t, "files/macos-runner-wall-probe.py")
	assert.NotContains(t, py, `"/usr/bin/python3"`, "never the stub as the login")
	for _, want := range []string{
		`as_login = ["/usr/bin/sudo", "-n", "-u", login]`,
		`subprocess.run(as_login + [py, "-I", "-c", OWN, SEND]`,
		// the login runs the interpreter root resolved, never Apple's stub, whose xcrun cache is the login's own
		`r = subprocess.run(["/usr/bin/xcrun", "-f", "python3"]`,
		`if st.st_uid != 0 or st.st_mode & 0o002 or (st.st_mode & 0o020 and st.st_gid not in (0, 80)):`,
		`[sys.executable, "-I", "-c", send, str(int(fam)), host, str(p)]`,
		`for fam, host in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1")):`,
		`range(40100, 40200)`,
		`return "REACHES" if ok(as_login + nc) else "WALLED"`,
		`ok(as_login + [py] + args)`,
		`bound(socket.AF_INET, socket.SOCK_STREAM, "127.0.0.1", [0])`,
		`print("RACE %s tcp 127.0.0.1:%d"`,
		`forget(seen, p, before)`,
	} {
		assert.Contains(t, py, want)
	}
	race := asText(runnerTask(t, tasks, "the window between two runs of the guard (a receipt)")["ansible.builtin.debug"].(map[string]any)["msg"])
	for _, want := range []string{"RUNNER-LOGIN-RACE", "up to {{ github_runner_macos_guard_interval }} s later", "outlives the", "pfctl -f flushes no state"} {
		assert.Contains(t, race, want, "the receipt says the window plainly")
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
	assert.Contains(t, guard, "from any to <nova_runner_self> $block user $u", "every other listener's port is blocked at every address, loopback included")
}

// The ports of the machine the login may open: its own servers' (the ephemeral range) and sshd's 22 ("ssh localhost"),
// nothing else; and the unix sockets it may connect to are macOS's own, each named with its owner, never another
// login's (pf walls no unix socket: Homebrew's postgres in /tmp was open to every login on the MacBook, 2026-12-22).
func TestMacRunnerLoginLoopbackPortsAndUnixSockets(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	assert.Equal(t, "49152:65535", d["github_runner_macos_own_ports"], "macOS's ephemeral range, net.inet.ip.portrange.first:last")
	assert.Equal(t, []any{22}, d["github_runner_macos_self_tcp_ok"], "sshd alone: ssh localhost")
	assert.Equal(t, false, d["github_runner_macos_usbmuxd_open"], "usbmuxd hands any client a pair record: open only per host, for device runners")
	assert.Equal(t, false, d["github_runner_macos_cupsd_off"], "cupsd left as macOS has it unless a host turns it off")
	ok, isList := d["github_runner_macos_unix_ok"].([]any)
	require.True(t, isList)
	require.NotEmpty(t, ok)
	seen := map[string]bool{}
	for _, v := range ok {
		owner, p, cut := strings.Cut(asText(v), ":")
		require.True(t, cut, "%q: <owner>:<path>", asText(v))
		assert.Equal(t, "root", owner, "%q: a socket of macOS's own daemons", asText(v))
		assert.True(t, strings.HasPrefix(p, "/private/var/run/"), "%q: launchd's sockets of the system's own daemons", p)
		assert.False(t, strings.ContainsAny(p, "*?["), "%q: exact, no glob", p)
		for _, never := range []string{"PGSQL", "redis", "tailscaled", "docker", "ovpn", "usbmuxd"} {
			assert.NotContains(t, p, never, "%q: another program's socket is closed, never named", p)
		}
		assert.False(t, seen[p], "%q: named once", p)
		seen[p] = true
	}
	tasks := roleTaskFile(t, "macos-login.yml")
	env := runnerTask(t, tasks, "what the runner login can read and write, as that login")["environment"].(map[string]any)
	assert.Equal(t, "{{ (github_runner_macos_unix_ok + (['root:/private/var/run/usbmuxd'] if github_runner_macos_usbmuxd_open | bool else [])) | join('\n') }}", asText(env["PROOF_UNIX_OK"]))
	receipt := asText(runnerTask(t, tasks, "the stock unix sockets the runner login may connect to (a receipt)")["ansible.builtin.debug"].(map[string]any)["msg"])
	assert.Contains(t, receipt, "RUNNER-LOGIN-UNIX-SOCKETS")
	assert.Contains(t, receipt, "cupsd is a deputy", "the rss notifier PUTs anywhere as cupsd's user")
	assert.Contains(t, receipt, "github_runner_macos_cupsd_off: true")

	// usbmuxd closed by the guard unless the host opens it; opened, a pair record on the Mac fails the run
	guard := asText(runnerTask(t, tasks, "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, guard, `closed) [ "$(stat -f '%Su:%Sg %Lp' "$x")" = "root:$g 660" ] || { chown "root:$g" "$x" && chmod 0660 "$x"; } ;;`)
	assert.Contains(t, guard, "ux={{ 'open' if github_runner_macos_usbmuxd_open | bool else 'closed' }}\nif [ -S \"$x\" ] && [ ! -L \"$x\" ]; then\n  case $ux in")
	assert.Contains(t, asText(runnerTask(t, tasks, "the guard is loaded and has run")["when"]), "'^USBMUXD '", "a usbmuxd socket not as the guard keeps it runs the guard")
	paired := runnerTask(t, tasks, "the pair records on a Mac whose usbmuxd is open to the runner login (a read)")
	assert.Equal(t, "github_runner_macos_usbmuxd_open | bool", asText(paired["when"]))
	assert.Contains(t, asText(paired["ansible.builtin.shell"]), `for f in /var/db/lockdown/*.plist; do`)
	assert.Contains(t, asText(runnerTask(t, tasks, "no device is paired with a Mac whose usbmuxd is open to the runner login")["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "RUNNER-LOGIN-PAIRED")
	cups := runnerTask(t, tasks, "cupsd is off (a runner Mac that does not print)")
	assert.Contains(t, asText(cups["when"]), "github_runner_macos_cupsd_off | bool")
	assert.Contains(t, asText(cups["ansible.builtin.shell"]), `launchctl disable "$l"`)
	assert.Contains(t, asText(cups["ansible.builtin.shell"]), `launchctl bootout "$l"`)
	assert.Less(t, taskIndex(tasks, "cupsd is off (a runner Mac that does not print)"), taskIndex(tasks, "what the runner login can read and write, as that login"))
	assert.Less(t, taskIndex(tasks, "the stock unix sockets the runner login may connect to (a receipt)"), taskIndex(tasks, "anything of another login's it reaches, or anything outside its home it may write, fails the run"))
	shape := runnerTask(t, tasks, "the login's own ports on this machine are of the play's shape")
	assert.Contains(t, asText(shape["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "RUNNER-LOGIN-PORTS")
	assert.Less(t, taskIndex(tasks, "the login's own ports on this machine are of the play's shape"), taskIndex(tasks, "the guard, root's"))
}
