//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// github_runner_macos_guard_functional_test.go runs pieces of the macOS runner login's shell under /bin/sh on
// fixtures: the guard's lsof-to-ports pipeline (guard_ports, macos-login.yml), its addresses from ifconfig (self_addrs)
// and its rules (guard_rules, parsed by pfctl -n where pfctl is, which needs no root and changes nothing), and the
// proof's exact-path WRITABLE and UNIXSOCK filters (writable_ok, unix_ok, files/macos-runner-login-proof.sh).

func between(t *testing.T, text, begin, end string) string {
	t.Helper()
	a := strings.Index(text, begin)
	b := strings.Index(text, end)
	require.True(t, a >= 0 && b > a, "markers %q .. %q", begin, end)
	body := text[a:b]
	require.NotContains(t, body, "{{", "no template left in the piece")
	return body
}

func TestFunctionalMacGuardPortsFromLsof(t *testing.T) {
	t.Parallel()
	guard := asText(runnerTask(t, roleTaskFile(t, "macos-login.yml"), "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	fn := between(t, guard, "# BEGIN guard_ports", "# END guard_ports")
	// lsof -F Lcn: a process (p), its command (c) and login (L), then each socket's name (n)
	fixture := strings.Join([]string{
		"p1", "claunchd", "Lroot", "n*:22", "n*:3031",
		"p2", "cControlCenter", "Lglenn", "n*:5000", "n*:7000",
		"p3", "cnova-sprint", "Lglenn", "n127.0.0.1:61180",
		"p4", "cpython3", "Lghrunner", "n127.0.0.1:47000",
		"p5", "cmDNSResponder", "L_mdnsresponder", "n*:5353", "n192.168.1.21:50000->140.82.112.3:443",
		"p6", "cAirPlay XPC Helper", "Lglenn", "n[::1]:9000",
		"p7", "ctailscaled", "Lroot", "n[fd7a:115c:a1e0::373b:5961]:58544",
		"p8", "c", "Lglenn", "n127.0.0.1:41000",
	}, "\n") + "\n"
	sh := "u=ghrunner\nok='root launchd 22'\n" + fn + "\nguard_ports"
	cmd := exec.Command("/bin/sh", "-c", sh)
	cmd.Stdin = strings.NewReader(fixture)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, "3031 5000 5353 7000 9000 41000 58544 61180 ", string(out),
		"every other login's port (IPv4, IPv6 and wildcard), once each, sorted; not sshd (listen_ok), not the login's own, not a connected socket's")

	empty := exec.Command("/bin/sh", "-c", sh)
	empty.Stdin = strings.NewReader("")
	out, err = empty.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, "", strings.TrimSpace(string(out)), "nothing listed, no port (the guard then blocks every port: closed)")
	assert.Contains(t, guard, "block=all", "lsof failing or listing nothing blocks every port of the machine")
}

func TestFunctionalMacProofWritableFilterIsExact(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/files/macos-runner-login-proof.sh")
	require.NoError(t, err)
	piece := between(t, string(b), "# BEGIN writable_ok", "# END writable_ok")
	dir := t.TempDir()
	for _, name := range []string{"caches", "caches/x", "a b", "cache"} {
		if strings.HasSuffix(name, "s") {
			require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
		} else {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o644))
		}
	}
	me, err := exec.Command("id", "-un").Output()
	require.NoError(t, err)
	u := strings.TrimSpace(string(me))
	found := filepath.Join(t.TempDir(), "found")
	require.NoError(t, os.WriteFile(found, []byte(strings.Join([]string{
		"RC 0",
		"/nonexistent-data" + dir + "/caches",
		"/nonexistent-data" + dir + "/caches/x",
		"/nonexistent-data" + dir + "/a b",
		"/nonexistent-data" + dir + "/cache",
	}, "\n")+"\n"), 0o600))
	sh := "data=/nonexistent-data\nnl='\n'\nfound=" + found + "\n" + piece
	cmd := exec.Command("/bin/sh", "-c", sh)
	cmd.Env = append(os.Environ(), "PROOF_WRITABLE_OK="+u+":"+dir+"/caches\n"+u+":"+dir+"/a b\nsomeone-else:"+dir+"/cache")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, []string{
		"WRITABLE " + dir + "/caches/x",
		"WRITABLE " + dir + "/cache",
	}, strings.Split(strings.TrimSpace(string(out)), "\n"),
		"exact paths only (no prefix, no partial name; a space matches whole), and only while the owner it was judged with owns it")
}

// The guard as launchd runs it: the script, with the play's variables put in, is valid sh.
func TestFunctionalMacGuardIsValidSh(t *testing.T) {
	t.Parallel()
	guard := asText(runnerTask(t, roleTaskFile(t, "macos-login.yml"), "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	for k, v := range map[string]string{
		"{{ github_runner_macos_tailscaled_socket | quote }}":                   "/var/run/tailscaled.socket",
		"{{ github_runner_macos_tailscaled_group | quote }}":                    "admin",
		"{{ github_runner_macos_tailscaled_group }}":                            "admin",
		"{{ github_runner_macos_pf_anchor | quote }}":                           "com.apple/900.nova-runner-login",
		"{{ github_runner_user | quote }}":                                      "ghrunner",
		"{{ github_runner_macos_listen_ok | join('\\n') | quote }}":             "'root launchd 22'",
		"{{ github_runner_macos_guard_interval }}":                              "60",
		"{{ github_runner_macos_own_ports | quote }}":                           "49152:65535",
		"{{ github_runner_macos_self_tcp_ok | join(' ') | quote }}":             "22",
		"{{ 'open' if github_runner_macos_usbmuxd_open | bool else 'closed' }}": "closed",
	} {
		guard = strings.ReplaceAll(guard, k, v)
	}
	require.NotContains(t, guard, "{{", "every variable of the guard is given")
	out, err := exec.Command("/bin/sh", "-n", "-c", guard).CombinedOutput()
	require.NoError(t, err, "sh -n: %s", out)
}

func guardText(t *testing.T) string {
	t.Helper()
	return asText(runnerTask(t, roleTaskFile(t, "macos-login.yml"), "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
}

func TestFunctionalMacGuardSelfAddrsFromIfconfig(t *testing.T) {
	t.Parallel()
	fn := between(t, guardText(t), "# BEGIN self_addrs", "# END self_addrs")
	fixture := strings.Join([]string{
		"lo0: flags=8049<UP,LOOPBACK,RUNNING,MULTICAST> mtu 16384",
		"\tinet 127.0.0.1 netmask 0xff000000",
		"\tinet6 ::1 prefixlen 128",
		"\tinet6 fe80::1%lo0 prefixlen 64 scopeid 0x1",
		"en0: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500",
		"\tinet6 fe80::1c2a:5bff:fe00:1%en0 prefixlen 64 secured scopeid 0xb",
		"\tinet 192.168.1.21 netmask 0xffffff00 broadcast 192.168.1.255",
		"\tinet 203.0.113.7 netmask 0xffffff00 broadcast 203.0.113.255",
		"utun4: flags=8051<UP,POINTOPOINT,RUNNING,MULTICAST> mtu 1280",
		"\tinet 100.117.59.68 --> 100.117.59.68 netmask 0xffffffff",
		"\tinet 192.168.1.21 netmask 0xffffff00",
		"\tinet not-an-address",
	}, "\n") + "\n"
	cmd := exec.Command("/bin/sh", "-c", fn+"\nself_addrs")
	cmd.Stdin = strings.NewReader(fixture)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, "100.117.59.68 192.168.1.21 203.0.113.7 ", string(out), "each IPv4 address once, not loopback (the table names 127.0.0.0/8 whole), nothing but a dotted quad")
}

// macGuardRules runs guard_rules with the given findings; static is the play's anchor file as the template writes it for
// a Mac with the defaults (its resolvers, the tailnet ssh rules, the blocked ranges, IPv6 to ::1 alone).
func macGuardRules(t *testing.T, u, block, squat string) string {
	t.Helper()
	fn := between(t, guardText(t), "# BEGIN guard_rules", "# END guard_rules")
	static := filepath.Join(t.TempDir(), "nova-runner-login")
	lines := []string{
		"pass out quick inet proto { tcp, udp } from any to 100.100.100.100 port 53 user " + u + " keep state",
		"pass out quick inet6 proto { tcp, udp } from any to fd7a:115c:a1e0::53 port 53 user " + u + " keep state",
		"block return out quick proto tcp from any to 100.64.0.0/10 port 22 user " + u,
		"block return out quick inet6 proto tcp from any to fd7a:115c:a1e0::/48 port 22 user " + u,
	}
	for _, n := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "fc00::/7", "fe80::/10"} {
		af := "inet"
		if strings.Contains(n, ":") {
			af = "inet6"
		}
		lines = append(lines, "block return out quick "+af+" proto { tcp, udp } from any to "+n+" user "+u)
	}
	lines = append(lines, "block return out quick inet6 proto { tcp, udp } from any to ! ::1 user "+u)
	require.NoError(t, os.WriteFile(static, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	sh := strings.Join([]string{
		"u=" + u, "static=" + static, "own=49152:65535", "selfok=22", "addrs='192.168.1.21 203.0.113.7 '",
		"resolvers='100.100.100.100 '", "block='" + block + "'", "squat='" + squat + "'", fn, "guard_rules",
	}, "\n")
	out, err := exec.Command("/bin/sh", "-c", sh).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return string(out)
}

// pfctl -n parses the rules as the guard loads them (-o none: as written), as this login: it opens /dev/pf read-only
// or not at all, loads nothing and changes nothing. The order it prints is the order pf evaluates (quick: the first
// match wins), and the tailnet ssh rules the play counts are there.
func TestFunctionalMacGuardRulesParseWithPfctl(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/sbin/pfctl"); err != nil {
		t.Skip("no pfctl here (not a Mac)")
	}
	me, err := exec.Command("id", "-u").Output()
	require.NoError(t, err)
	uid := strings.TrimSpace(string(me))
	parse := func(rules string) []string {
		cmd := exec.Command("/sbin/pfctl", "-o", "none", "-a", "com.apple/900.nova-runner-login", "-nvf", "-")
		cmd.Stdin = strings.NewReader(rules)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "pfctl -n: %s\n%s", out, rules)
		var got []string
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "table ") || strings.HasPrefix(l, "pass ") || strings.HasPrefix(l, "block ") {
				got = append(got, l)
			}
		}
		return got
	}
	index := func(got []string, want string) int {
		for i, l := range got {
			if l == want {
				return i
			}
		}
		assert.Fail(t, "pfctl -n printed no such rule", "%s\nin:\n%s", want, strings.Join(got, "\n"))
		return -1
	}

	got := parse(macGuardRules(t, uid, "port { 5432 6379 50674 }", "5432 6379 "))
	self := "table <nova_runner_self> const { 127.0.0.0/8 ::1 192.168.1.21 203.0.113.7 }"
	pass22 := "pass out quick proto tcp from any to <nova_runner_self> port = 22 user = " + uid + " flags S/SA keep state"
	ownTCP := "pass out quick proto tcp from any to <nova_runner_self> port 49152:65535 user = " + uid + " flags S/SA keep state"
	ownUDP := "pass out quick proto udp from any to <nova_runner_self> port 49152:65535 user = " + uid + " keep state"
	order := []string{
		self,
		"pass out quick inet proto tcp from any to 100.100.100.100 port = 53 user = " + uid + " flags S/SA keep state",
		// the play's file: the tailnet's ssh (this machine's tailnet address is in the table) and the LAN, before any pass
		"block return out quick inet proto tcp from any to 100.64.0.0/10 port = 22 user = " + uid,
		"block return out quick inet6 proto tcp from any to fd7a:115c:a1e0::/48 port = 22 user = " + uid,
		"block return out quick inet proto tcp from any to 192.168.0.0/16 user = " + uid,
		"block return out quick inet6 proto udp from any to ! ::1 user = " + uid,
		// another login's port, in the ephemeral range too, before the login's own ports pass
		"block return out quick proto tcp from any to <nova_runner_self> port = 5432 user = " + uid,
		"block return out quick proto udp from any to <nova_runner_self> port = 50674 user = " + uid,
		pass22, ownTCP, ownUDP,
		// then every other port of the machine is refused
		"block return out quick proto tcp from any to <nova_runner_self> user = " + uid,
		"block return out quick proto udp from any to <nova_runner_self> user = " + uid,
		"block return in quick proto tcp from any to <nova_runner_self> port = 6379 user = " + uid,
	}
	for i := 1; i < len(order); i++ {
		assert.Less(t, index(got, order[i-1]), index(got, order[i]), "%s\nbefore\n%s", order[i-1], order[i])
	}
	// the play's count of the tailnet ssh rules (RULES 2), as it greps pfctl -s rules
	ssh := 0
	for _, l := range got {
		if regexp.MustCompile(`to (100\.64\.0\.0/10|fd7a:115c:a1e0::/48) port (= )?(22|ssh)( |$)`).MatchString(l) {
			ssh++
		}
	}
	assert.Equal(t, 2, ssh, "the two tailnet ssh rules are loaded, so the guard does not load again at every run")
	for _, l := range got {
		assert.NotContains(t, l, "(self)", "never (self): macOS's pf fills it from no interface")
		assert.False(t, strings.HasPrefix(l, "pass ") && strings.Contains(l, "<nova_runner_self>") && !strings.Contains(l, "port"),
			"no pass to the machine without a port: %s", l)
	}
	// the guard's own count of the loopback refusal (macos-login.yml greps pfctl -s rules the same way)
	n := 0
	for _, l := range got {
		if regexp.MustCompile(`to (<nova_runner_self>|127\.0\.0\.0/8) user `).MatchString(l) {
			n++
		}
	}
	assert.Equal(t, 2, n, "the loopback refusal, TCP and UDP, as the guard counts it")

	// lsof failed or listed nothing: every port of the machine refused, before any pass
	closed := parse(macGuardRules(t, uid, "all", ""))
	all := index(closed, "block return out quick proto tcp from any to <nova_runner_self> user = "+uid)
	assert.Less(t, all, index(closed, "pass out quick proto tcp from any to <nova_runner_self> port = 22 user = "+uid+" flags S/SA keep state"), "closed, not open")

	// the guard's fallback when the generated rules fail: the play's file and loopback closed, IPv4 and IPv6
	guard := guardText(t)
	i := strings.Index(guard, `echo "block return out quick proto { tcp, udp } from any to { 127.0.0.0/8, ::1 } user $u"`)
	require.GreaterOrEqual(t, i, 0)
	fb := parse("block return out quick proto { tcp, udp } from any to { 127.0.0.0/8, ::1 } user " + uid + "\n")
	for _, want := range []string{
		"block return out quick inet proto tcp from any to 127.0.0.0/8 user = " + uid,
		"block return out quick inet proto udp from any to 127.0.0.0/8 user = " + uid,
		"block return out quick inet6 proto tcp from any to ::1 user = " + uid,
		"block return out quick inet6 proto udp from any to ::1 user = " + uid,
	} {
		index(fb, want)
	}
}

func TestFunctionalMacProofUnixSocketFilterIsExact(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/files/macos-runner-login-proof.sh")
	require.NoError(t, err)
	piece := between(t, string(b), "# BEGIN unix_ok", "# END unix_ok")
	dir := t.TempDir()
	for _, name := range []string{"mDNSResponder", "syslog", ".s.PGSQL.5432"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o644))
	}
	me, err := exec.Command("id", "-un").Output()
	require.NoError(t, err)
	u := strings.TrimSpace(string(me))
	found := filepath.Join(t.TempDir(), "found")
	require.NoError(t, os.WriteFile(found, []byte(strings.Join([]string{
		"RC 0",
		"/nonexistent-data" + dir + "/somefile",
		"SOCK /nonexistent-data" + dir + "/mDNSResponder",
		"SOCK /nonexistent-data" + dir + "/syslog",
		"SOCK " + dir + "/.s.PGSQL.5432",
		"SOCK /nonexistent-data" + dir + "/.s.PGSQL.5432",
		"RC 1",
	}, "\n")+"\n"), 0o600))
	sh := "data=/nonexistent-data\nnl='\n'\nfound=" + found + "\n" + piece
	cmd := exec.Command("/bin/sh", "-c", sh)
	cmd.Env = append(os.Environ(), "PROOF_UNIX_OK="+u+":"+dir+"/mDNSResponder\nsomeone-else:"+dir+"/syslog")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	sort.Strings(got)
	want := []string{
		"UNIXSOCK " + u + " " + dir + "/.s.PGSQL.5432",
		"UNIXSOCK " + u + " " + dir + "/syslog",
		"UNIXSOCK-STOCK " + u + " " + dir + "/mDNSResponder",
	}
	sort.Strings(want)
	assert.Equal(t, want, got, "each socket once (the scratch places and the data volume name it the same), stock only while the owner it was judged with owns it, never a file")
}

// The wall probe's own logic, on a machine with no wall and as the caller (--as-self): the controls take their own
// connections and every probe reaches, so a Mac without the wall fails the run; and the race listener is measured.
// A login sudo refuses prints no control at all, so its probes, which then read as walled, cannot pass the run.
func TestFunctionalMacWallProbeLogic(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/usr/bin/nc"); err != nil || runtime.GOOS != "darwin" {
		t.Skip("the probe runs macOS's nc and python3")
	}
	seen := filepath.Join(t.TempDir(), "seen")
	require.NoError(t, os.WriteFile(seen, []byte("5432\n"), 0o644))
	probe := "roles/github-runner/files/macos-runner-wall-probe.py"
	out, err := exec.Command("/usr/bin/python3", "-I", probe, "nobody", seen, "--as-self").CombinedOutput()
	require.NoError(t, err, "%s", out)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	count := func(re string) int {
		n := 0
		for _, l := range lines {
			if regexp.MustCompile(re).MatchString(l) {
				n++
			}
		}
		return n
	}
	if count(`^PROBE-UNTESTED `) > 0 {
		t.Skipf("this machine walls its own login below the ephemeral range (a runner login of its own): %s", out)
	}
	assert.Equal(t, 4, count(`^OWN-REACHES (tcp|udp) (127\.0\.0\.1|::1):[0-9]+$`), "%s", out)
	assert.Equal(t, 4, count(`^PROBE-REACHES (tcp|udp) (127\.0\.0\.1|::1):401[0-9][0-9]$`), "no wall: each of root's four reached (the run fails)\n%s", out)
	assert.Equal(t, 1, count(`^RACE OPEN tcp 127\.0\.0\.1:(49[0-9]{3}|5[0-9]{4}|6[0-5][0-9]{3})$`), "the race listener is in the ephemeral range\n%s", out)
	b, err := os.ReadFile(seen)
	require.NoError(t, err)
	assert.Equal(t, "5432\n", string(b), "the guard's list of ports is as it was")

	// a login sudo refuses, without sudo (never run here): no control, so the run fails whatever the probes read
	out, err = exec.Command("/usr/bin/python3", "-I", probe, "nobody", seen, "--as-refused").CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.NotContains(t, string(out), "OWN-REACHES", "%s", out)
	assert.Contains(t, string(out), "PROBE-WALLED tcp 127.0.0.1:", "the probes read walled: only the control tells")
}

// The reader's tag approach to the ephemeral-range window, parsed by pfctl -n only (never loaded): the login's
// outbound packets to the machine are tagged, and on lo0 an inbound one so tagged is refused at a listener not the
// login's. Unproven until a live Mac run: that the tag survives the loopback from out to in on macOS, and that the
// inbound lookup names the listener's owner.
func TestFunctionalMacTagApproachParses(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/sbin/pfctl"); err != nil {
		t.Skip("no pfctl here (not a Mac)")
	}
	me, err := exec.Command("id", "-u").Output()
	require.NoError(t, err)
	uid := strings.TrimSpace(string(me))
	rules := "table <nova_runner_self> const { 127.0.0.0/8 ::1 }\n" +
		"pass out quick proto { tcp, udp } from any to <nova_runner_self> port 49152:65535 user " + uid + " tag NOVA_RUNNER keep state\n" +
		"block return in quick on lo0 proto { tcp, udp } from any to <nova_runner_self> port 49152:65535 tagged NOVA_RUNNER user != " + uid + "\n"
	cmd := exec.Command("/sbin/pfctl", "-o", "none", "-a", "com.apple/900.nova-runner-login", "-nvf", "-")
	cmd.Stdin = strings.NewReader(rules)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	for _, want := range []string{
		"pass out quick proto tcp from any to <nova_runner_self> port 49152:65535 user = " + uid + " flags S/SA keep state tag NOVA_RUNNER",
		"block return in quick on lo0 proto tcp from any to <nova_runner_self> port 49152:65535 user != " + uid + " tagged NOVA_RUNNER",
	} {
		assert.Contains(t, string(out), want)
	}
}
