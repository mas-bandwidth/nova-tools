package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// github_runner_macos_login_test.go pins a Mac's runner login (roles/github-runner/tasks/macos-login.yml;
// cmd/nova-fleet/README.md, "The runner login"): a hidden standard account of its own, ghrunner, so a CI job on a Mac has
// no root. Its runners are LaunchDaemons with UserName naming it, their directories in its home; sshd takes it from
// loopback only with a key of root's; pf refuses its ssh to the tailnet and tailscaled's socket is closed to it; it
// reads nothing of the fleet login's; and a runner moves to it with its registration. The scripts run dscl, sudo, pf
// and simctl, so they are exercised by the play on a Mac (its receipts), never by a unit test.

func readRoleFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("roles/github-runner/" + path)
	require.NoError(t, err)
	return string(b)
}

// The id is below 500 (off the login window as IsHidden is), clear of the AI users' ids and their group's
// (ai-users-macos), and its only group beyond its own is _developer.
func TestMacRunnerLoginIdAndGroups(t *testing.T) {
	t.Parallel()
	d := runnerDefaults(t)
	uid, ok := d["github_runner_macos_uid"].(int)
	require.True(t, ok)
	assert.Greater(t, uid, 400)
	assert.Less(t, uid, 500)
	assert.NotEqual(t, 441, uid, "_oahd's (Rosetta) uid on every Apple-silicon Mac")
	b, err := os.ReadFile(aiUsersMacosRole + "/defaults/main.yml")
	require.NoError(t, err)
	var ai struct {
		Users []struct {
			UID int `yaml:"uid"`
		} `yaml:"ai_users_macos_users"`
		GID int `yaml:"ai_users_macos_gid"`
	}
	require.NoError(t, yaml.Unmarshal(b, &ai))
	require.NotEmpty(t, ai.Users)
	assert.NotEqual(t, ai.GID, uid)
	for _, u := range ai.Users {
		assert.NotEqual(t, u.UID, uid, "an AI user's id")
	}
	assert.Equal(t, []any{"_developer"}, d["github_runner_macos_groups"])
	assert.Equal(t, []any{}, d["github_runner_macos_volumes_open"], "no volume is open to it unless a host names one")
}

// Every refusal comes before the first write, and the read changes nothing.
func TestMacRunnerLoginRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "macos-login.yml")
	order := []string{
		"a runner login of its own is a plain name and an id of the play's shape (macOS)",
		"who holds the name and id, and the fleet login's home (a read)",
		"the read, parsed",
		"the name and id are free or the runner login's",
		"the runner login, its group, its home and DevToolsSecurity",
	}
	for i := 1; i < len(order); i++ {
		assert.Less(t, taskIndex(tasks, order[i-1]), taskIndex(tasks, order[i]), order[i])
	}
	read := runnerTask(t, tasks, "who holds the name and id, and the fleet login's home (a read)")
	assert.NotContains(t, read, "become", "read as the fleet login")
	assert.Contains(t, asText(read["ansible.builtin.script"].(map[string]any)["cmd"]), "macos-runner-login.sh read ")
	parsed := asText(runnerTask(t, tasks, "the read, parsed")["ansible.builtin.set_fact"].(map[string]any)["github_runner_existing"])
	assert.Contains(t, parsed, "'ABSENT'", "main.yml stops a --check before planning files of a login not yet made")
	shape := asText(runnerTask(t, tasks, "a runner login of its own is a plain name and an id of the play's shape (macOS)")["ansible.builtin.assert"].(map[string]any)["fail_msg"])
	assert.Contains(t, shape, "RUNNER-LOGIN-SHAPE")
	apply := runnerTask(t, tasks, "the runner login, its group, its home and DevToolsSecurity")
	assert.Equal(t, true, apply["become"])
	assert.Contains(t, asText(apply["ansible.builtin.script"].(map[string]any)["cmd"]), "'plan' if ansible_check_mode else 'apply'")
}

// The account: hidden, no password and no AuthenticationAuthority (no login of any kind, no keychain), its own group,
// home 0700; never admin; a group it is in beyond those named is a refusal, never changed; DevToolsSecurity on; the
// fleet login's home no looser than 0750.
func TestMacRunnerLoginScriptMakesAHiddenStandardAccount(t *testing.T) {
	t.Parallel()
	sh := readRoleFile(t, "files/macos-runner-login.sh")
	for _, want := range []string{
		`set_attr "/Users/$user" IsHidden 1`,
		`set_attr "/Users/$user" Password '*'`,
		`set_attr "/Groups/$user" Password '*'`,
		`set_attr "/Users/$user" PrimaryGroupID "$uid"`,
		`dscl . -delete "/Users/$user" AuthenticationAuthority`,
		`change "$home made" mkdir -m 0700 "$home"`,
		`chown "$1:$1" "$2" && chmod 0700 "$2"`,
		`echo "CLASH user $user is a member of group $g"`,
		`echo "CLASH uid $uid is held by user $h, want $user"`,
		`echo "CLASH gid $uid is held by group $h, want $user"`,
		`change "DevToolsSecurity enabled" DevToolsSecurity -enable`,
		`chmod g-w,o-rwx "$lh"`,
	} {
		assert.Contains(t, sh, want)
	}
	assert.NotContains(t, sh, "dseditgroup -o edit -d", "a group it should not be in is refused, never edited")
	for _, g := range []string{"admin", "staff", "wheel"} {
		assert.NotContains(t, sh, "-t user "+g, "never "+g)
	}
	assert.NotContains(t, sh, "sysadminctl", "no secure token, no password")
}

// sshd: the runner login's keys are a file of root's (a job writes no key that sshd reads), it forwards nothing, and the
// Match leaks to no other login; sshd's own answer for both logins is the check.
func TestMacRunnerLoginSSHTakesOnlyRootsLoopbackKey(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "macos-login.yml")
	drop := runnerTask(t, tasks, "sshd takes the runner login with root's keys only, forwarding nothing")["ansible.builtin.copy"].(map[string]any)
	for _, want := range []string{
		"Match User {{ github_runner_user }}",
		"AuthorizedKeysFile /etc/ssh/nova-runner-login/%u.keys",
		"AuthenticationMethods publickey",
		"AllowAgentForwarding no",
		"AllowTcpForwarding no",
		"AllowStreamLocalForwarding no",
		"PermitUserRC no",
	} {
		assert.Contains(t, asText(drop["content"]), want)
	}
	assert.Equal(t, "/usr/sbin/sshd -t -f %s", asText(drop["validate"]))
	assert.Equal(t, "root", asText(drop["owner"]))
	check := runnerTask(t, tasks, "sshd reads the runner login's keys from root's file alone")["ansible.builtin.assert"].(map[string]any)
	that, _ := check["that"].([]any)
	joined := ""
	for _, c := range that {
		joined += asText(c) + "\n"
	}
	assert.Contains(t, joined, "'authorizedkeysfile /etc/ssh/nova-runner-login/%u.keys'")
	assert.Contains(t, joined, "github_runner_sshd_t.results[1]", "the fleet login's own setting is read too: the Match leaks to no one")

	local := roleTaskFile(t, "ssh-localhost.yml")
	root := runnerTask(t, local, "the loopback key, authorized from loopback only in root's file (ssh localhost, a runner login of its own)")
	cp := root["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "/etc/ssh/nova-runner-login/{{ github_runner_user }}.keys", asText(cp["dest"]))
	assert.Contains(t, asText(cp["content"]), `from="127.0.0.1,::1" `)
	assert.Equal(t, "root", asText(cp["owner"]))
	assert.Equal(t, true, root["become"])
	assert.Contains(t, asText(root["when"]), "github_runner_ssh_localhost_other | bool")
	own := runnerTask(t, local, "the loopback key, authorized from loopback only (ssh localhost)")
	assert.Contains(t, asText(own["when"]), "not github_runner_ssh_localhost_other | bool", "never the runner login's own authorized_keys")
	// what is in its home is read and written as it, never as root (root would follow a link a job left there)
	for _, name := range []string{
		"the runner login's ~/.ssh (ssh localhost)",
		"the loopback key (ssh localhost)",
		"the loopback key's public half and the machine's host key (ssh localhost)",
		"the machine's own host key, for localhost (ssh localhost)",
		"localhost offers the loopback key (ssh localhost)",
		"ssh localhost as the runner login",
	} {
		task := runnerTask(t, local, name)
		assert.Equal(t, "{{ github_runner_ssh_localhost_other }}", asText(task["become"]), name)
		assert.Equal(t, "{{ github_runner_user }}", asText(task["become_user"]), name)
	}
	other := asText(runnerTask(t, local, "whose ssh localhost this is")["ansible.builtin.set_fact"].(map[string]any)["github_runner_ssh_localhost_other"])
	assert.Equal(t, "{{ github_runner_user != ansible_facts['user_id'] }}", other, "the Linux bench's include names the fleet login: no become there")
}

// pf refuses its ssh to every tailnet address (Tailscale SSH takes a connection on the machine's tag), loaded at boot
// with pf enabled, in an anchor macOS's own pf.conf reads; tailscaled's socket, which dials for any process that opens
// it, is closed to it at every start; and the run proves both as the login, with root's connection as the control.
func TestMacRunnerLoginReachesNoTailnetSSH(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "macos-login.yml")
	rules := asText(runnerTask(t, tasks, "the packet filter's rules for the runner login")["ansible.builtin.copy"].(map[string]any)["content"])
	for _, want := range []string{
		"block return out quick proto tcp from any to 100.64.0.0/10 port 22 user {{ github_runner_user }}",
		"block return out quick inet6 proto tcp from any to fd7a:115c:a1e0::/48 port 22 user {{ github_runner_user }}",
	} {
		assert.Contains(t, rules, want)
	}
	assert.True(t, strings.HasPrefix(asText(runnerDefaults(t)["github_runner_macos_pf_anchor"]), "com.apple/"), "macOS's /etc/pf.conf evaluates anchor \"com.apple/*\"; the file is not edited")
	main := asText(runnerTask(t, tasks, "pf evaluates the anchor (macOS's own /etc/pf.conf)")["ansible.builtin.assert"].(map[string]any)["fail_msg"])
	assert.Contains(t, main, "RUNNER-LOGIN-PF")

	// one guard, root's, run by launchd at boot and whenever tailscaled makes its socket again
	guard := runnerTask(t, tasks, "the guard, root's")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "root", asText(guard["owner"]))
	gs := asText(guard["content"])
	for _, want := range []string{
		`if [ -S "$s" ] && [ ! -L "$s" ] && [ "$(stat -f '%Su:%Sg %Lp' "$s")" != "root:$g 660" ]; then`,
		`chown "root:$g" "$s" && chmod 0660 "$s"`,
		`/sbin/pfctl -s info 2>/dev/null | grep -q '^Status: Enabled' || /sbin/pfctl -E`,
		// loaded as written: the optimizer would drop the tailnet ssh rules the play counts (subsets of the blocked ranges)
		`if /sbin/pfctl -o none -a "$a" -f "$gen.new"; then`,
		`static=/etc/pf.anchors/nova-runner-login`,
		`cat "$static"`,
	} {
		assert.Contains(t, gs, want)
	}
	daemon := asText(runnerTask(t, tasks, "launchd runs the guard at boot and at each start of tailscaled")["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, daemon, "<key>StartInterval</key>\n  <integer>{{ github_runner_macos_guard_interval }}</integer>", "pf turned off by hand is put right")
	assert.Contains(t, daemon, "<key>WatchPaths</key>\n  <array>\n    <string>{{ github_runner_macos_tailscaled_socket }}</string>\n    <string>/var/run/usbmuxd</string>\n  </array>", "usbmuxd's socket made again at 0666 is closed at once")
	assert.Contains(t, daemon, "<key>RunAtLoad</key>")
	assert.Less(t, taskIndex(tasks, "pf evaluates the anchor"), taskIndex(tasks, "the guard is loaded and has run"))
	assert.Equal(t, "admin", runnerDefaults(t)["github_runner_macos_tailscaled_group"], "the fleet login, an admin, keeps its CLI")

	net := asText(runnerTask(t, tasks, "the runner login reaches no ssh on the tailnet and not tailscaled (as that login)")["ansible.builtin.shell"])
	assert.Contains(t, net, `if /usr/bin/nc -z -G 3 "$ip" 22 >/dev/null 2>&1; then echo ROOT-REACHES; fi`)
	assert.Contains(t, net, `sudo -n -u {{ github_runner_user | quote }} /usr/bin/nc -z -G 3 "$ip" 22`)
	assert.Contains(t, net, `sudo -n -u {{ github_runner_user | quote }} test -w "$s"`)
	must := runnerTask(t, tasks, "pf and tailscaled refuse the runner login")["ansible.builtin.assert"].(map[string]any)
	assert.Contains(t, asText(must["fail_msg"]), "RUNNER-LOGIN-NET")

	sudo := runnerTask(t, tasks, "sudo grants the runner login nothing")
	assert.Equal(t, "'is not allowed to run sudo' not in github_runner_sudo.stdout", asText(sudo["failed_when"]))
}

// The proof, as the login: the fleet login's home, ~/.ssh, its seat keys and ~/.nexus, every other home and every data
// volume are closed to it; a writable volume that ignores ownership, a home not its own at 0700 and anything it may
// write outside its home and the shared scratch places fail the run; a scan that did not finish fails it too.
func TestMacRunnerLoginReadsNothingOfTheFleetLogins(t *testing.T) {
	t.Parallel()
	sh := readRoleFile(t, "files/macos-runner-login-proof.sh")
	for _, want := range []string{
		`as() { sudo -n -u "$user" -- "$@"; }`,
		`for p in "$lh" "$lh/.ssh" "$lh/.config" "$lh/.config/nova-secrets" "$lh/.nexus"; do`,
		`if as test -r "$p" || as test -x "$p"; then echo "OPEN $p"; fi`,
		`if as test -r "$h" || as test -x "$h"; then echo "OPEN $h"; fi`,
		`o=$(stat -f '%u %g %Lp' "$v") || continue`,
		`if [ -n "$open" ]; then echo "OPEN $v"; fi`,
		`print "NOOWNERS " $0`,
		`echo "HOMEMODE`,
		`-o -perm -0002`,
		`-user "$user"`,
		`if [ "$r" -le 1 ]; then echo SCAN-DONE; fi`,
		// ACLs: a volume root's entries, and access(2) as the login for any path with one
		`acl=$(ls -led "$v" | sed -n 's/^ *[0-9][0-9]*: //p')`,
		`-o \( -acl -exec test -w {} \; \)`,
		// every writable volume is scanned too, and an accepted volume's tree for keys and tokens it can read
		`mount | grep -F " on $v (" | grep -q read-only && continue`,
		`-exec test -r {} \; -print`,
		// every TCP listener of another login, but those proven to authenticate
		`lsof +c 0 -nP -iTCP -sTCP:LISTEN -F cLn`,
		`[ -n "$ok" ] || echo "LISTEN $l $c $a"`,
		// every unix socket of another login's it may connect to, as the login, the scratch places included: pf walls none
		`\( -type s ! -user "$user" -exec test -w {} \; -exec printf 'SOCK %s\n' {} + \) -o ! -type l ! -type s`,
		`as /usr/bin/timeout 600 find "$data$sp" -xdev -type s ! -user "$user" -exec test -w {} \; -exec printf 'SOCK %s\n' {} +`,
		`printf 'UNIXSOCK %s %s\n' "${o:--}" "$p"`,
	} {
		assert.Contains(t, sh, want)
	}
	assert.NotContains(t, sh, "chmod", "the proof changes nothing")
	assert.NotContains(t, sh, "chown", "the proof changes nothing")

	tasks := roleTaskFile(t, "macos-login.yml")
	proof := runnerTask(t, tasks, "what the runner login can read and write, as that login")
	assert.Equal(t, true, proof["become"])
	assert.Contains(t, asText(proof["ansible.builtin.script"].(map[string]any)["cmd"]), "macos-runner-login-proof.sh ")
	reach := runnerTask(t, tasks, "anything of another login's it reaches, or anything outside its home it may write, fails the run")
	assert.Contains(t, asText(reach["ansible.builtin.fail"].(map[string]any)["msg"]), "RUNNER-LOGIN-REACHES")
	assert.Contains(t, asText(reach["vars"].(map[string]any)["github_runner_macos_found"]), "'^(OPEN|SECRET|NOOWNERS|HOMEMODE|WRITABLE|LISTEN|UNIXSOCK) '")
	env := proof["environment"].(map[string]any)
	assert.Contains(t, asText(env["PROOF_LISTEN_OK"]), "github_runner_macos_listen_ok")
	assert.Contains(t, asText(env["PROOF_VOLUMES_OPEN"]), "github_runner_macos_volumes_open")
	assert.Equal(t, []any{"root launchd 22"}, runnerDefaults(t)["github_runner_macos_listen_ok"], "sshd alone: every other listener is judged by hand")
	scan := runnerTask(t, tasks, "a scan that did not run to its end fails the run")
	assert.Contains(t, asText(scan["when"]), "'SCAN-DONE' not in")
	// the proof comes before any runner of the record is made or moved: macos-login.yml is included first
	main := roleTaskFile(t, "main.yml")
	assert.Less(t, taskIndex(main, "the runner login of its own (macOS)"), taskIndex(main, "one url"))
}

// The daemon runs as the runner login with its home, and a runner login of its own gets each runner's own rustup and
// cargo homes, whatever the record names.
func TestMacRunnerDaemonRunsAsTheRunnerLogin(t *testing.T) {
	t.Parallel()
	plist := readRoleFile(t, "templates/runner.plist.j2")
	assert.Contains(t, plist, "<key>UserName</key>\n  <string>{{ github_runner_user }}</string>")
	assert.Contains(t, plist, "<key>HOME</key>\n    <string>{{ github_runner_home }}</string>")
	assert.NotContains(t, plist, "ansible_facts['user_dir']", "never the fleet login's home")
	assert.Contains(t, plist, "<key>RUSTUP_HOME</key>\n    <string>{{ github_runner_rustup_home }}</string>")
	assert.Contains(t, plist, "k in ['RUSTUP_HOME', 'CARGO_HOME', 'HOME']")
	runner := roleTaskFile(t, "unix-runner.yml")
	rust := runnerTask(t, runner, "this runner's own rustup and cargo homes (a runner login of its own)")
	assert.NotContains(t, asText(rust["when"]), "Linux", "a Mac's runner login of its own too")
	assert.Equal(t, "{{ github_runner_bin_dir }}:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		asText(runnerDefaults(t)["github_runner_default_path_darwin"]), "root's copies of the tools first, never the fleet login's ~/.local/bin")
}

// What is in its home is written as it on a Mac too: the release download, the unpack, the Spotlight marker and the log
// directory.
func TestMacRunnerHomeIsWrittenAsTheRunnerLogin(t *testing.T) {
	t.Parallel()
	runner := roleTaskFile(t, "unix-runner.yml")
	for _, name := range []string{
		"Spotlight leaves the runner's directory alone (macOS)",
		"unpack the runner where config.sh is missing (macOS)",
		"the log directory (macOS)",
	} {
		task := runnerTask(t, runner, name)
		assert.Equal(t, "{{ github_runner_other }}", asText(task["become"]), name)
		assert.Equal(t, "{{ github_runner_user }}", asText(task["become_user"]), name)
	}
	fetch := runnerTask(t, roleTaskFile(t, "unix.yml"), "the pinned runner release, checked against its digest (macOS)")
	assert.Equal(t, "{{ github_runner_user }}", asText(fetch["become_user"]))
}

// A Mac's runner moves to the runner login as a Linux one does: its daemon file names where it runs, its job ends, its
// daemon is booted out, its registration comes with it, the daemon file is rewritten for the new directory and loaded,
// and only then is the old directory deleted. A failed move loads the old daemon file again.
func TestMacRunnerMovesWithItsRegistration(t *testing.T) {
	t.Parallel()
	runner := flattenTasks(t, roleTaskFile(t, "unix-runner.yml"))
	order := []string{
		"the directory its daemon runs it from (macOS)",
		"the directory it runs from",
		"where it moves from",
		"the moving runner's job ends first",
		"the moving runner is stopped where it runs (macOS)",
		"the moving runner's registration comes with it",
		"the daemon file (macOS)",
		"load the daemon, or reload it where its file changed (macOS)",
		"the moved runner's old directory is deleted (macOS)",
	}
	for i := 1; i < len(order); i++ {
		assert.Less(t, taskIndex(runner, order[i-1]), taskIndex(runner, order[i]), order[i])
	}
	from := runnerTask(t, runner, "the directory its daemon runs it from (macOS)")["ansible.builtin.command"].(map[string]any)
	assert.Equal(t, []any{"plutil", "-extract", "WorkingDirectory", "raw", "-o", "-", "/Library/LaunchDaemons/{{ github_runner_label_id }}.plist"}, from["argv"])
	stop := asText(runnerTask(t, runner, "the moving runner is stopped where it runs (macOS)")["ansible.builtin.shell"])
	assert.Contains(t, stop, `launchctl bootout "$l"`)
	carry := runnerTask(t, runner, "the moving runner's registration comes with it")
	assert.NotContains(t, asText(carry["when"]), "Linux")
	assert.Contains(t, asText(carry["ansible.builtin.shell"]), `sum() { as "$1" shasum -a 256 "$2" 2>/dev/null || as "$1" sha256sum "$2"; }`)
	linuxDelete := runnerTask(t, runner, "the moved runner's old directory is deleted (Linux)")
	assert.Contains(t, asText(linuxDelete["when"]), "ansible_facts['system'] == 'Linux'", "on a Mac the old directory goes only once the new daemon runs")

	unix := roleTaskFile(t, "unix.yml")
	carried := runnerTask(t, unix, "the runners moving here with their registration")
	assert.Contains(t, asText(carried["ansible.builtin.shell"]), `plutil -extract WorkingDirectory raw -o - "/Library/LaunchDaemons/github-runner.{{ github_runner_slug }}-$i.plist"`)
	assert.Equal(t, "github_runner_other | bool and github_runner_unregistered | length > 0", asText(carried["when"]))

	retire := roleTaskFile(t, "unix-retire.yml")
	assert.Less(t, taskIndex(retire, "the directory its daemon runs it from (macOS)"), taskIndex(retire, "the job it is running ends first"))
}

// On a Mac whose runners carry the simulator label, a simulator is made, booted, run in and deleted as the runner login
// from a system-domain launchd job (as its runners run) before any runner moves; a failure fails the run.
func TestMacRunnerLoginRunsTheSimulatorBeforeAnyRunnerMoves(t *testing.T) {
	t.Parallel()
	tasks := roleTaskFile(t, "macos-login.yml")
	probe := runnerTask(t, tasks, "the simulator works for the runner login (macOS, a simulator runner)")
	assert.Contains(t, asText(probe["when"]), "github_runner_macos_simulator_label in (nova_runner_scopes")
	assert.Contains(t, asText(probe["when"]), "not ansible_check_mode")
	block := mapsOf(t, probe["block"])
	cp := runnerTask(t, block, "the probe, root's")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "macos-simulator-probe.sh", asText(cp["src"]))
	assert.Equal(t, "root", asText(cp["owner"]), "root's copy: the runner login cannot change what launchd runs")
	sh := asText(runnerTask(t, block, "the probe, run by launchd as the runner login (the system domain, as its runners run)")["ansible.builtin.shell"])
	for _, want := range []string{
		"<key>UserName</key><string>{{ github_runner_user }}</string>",
		`launchctl bootstrap system "$d/probe.plist"`,
		"launchctl bootout system/com.nova.runner-login-sim-probe",
		`[ "$code" = 0 ]`,
	} {
		assert.Contains(t, sh, want)
	}
	assert.NotContains(t, sh, `grep -q '^SIM-DONE'`, "the verdict is launchd's exit status, never the log the runner login wrote")
	cleanup := mapsOf(t, probe["always"])
	require.Len(t, cleanup, 1)
	assert.Equal(t, "absent", asText(cleanup[0]["ansible.builtin.file"].(map[string]any)["state"]))
	assert.Equal(t, "simulator", runnerDefaults(t)["github_runner_macos_simulator_label"])
	must := runnerTask(t, tasks, "a simulator runner's login runs the simulator")["ansible.builtin.assert"].(map[string]any)
	assert.Contains(t, asText(must["fail_msg"]), "RUNNER-LOGIN-SIMULATOR-FAILED")

	script := readRoleFile(t, "files/macos-simulator-probe.sh")
	for _, want := range []string{
		`sim() { xcrun simctl --set "$set_dir" "$@" 2>&1; }`,
		`bootstatus "$u" -b`,
		`sim spawn "$u" /bin/echo nova-runner-probe`,
		`out=$(sim delete "$u") || fail delete "$out"`,
		"echo SIM-DONE",
	} {
		assert.Contains(t, script, want)
	}
}

// Root never gives the runner login what its CI state directory holds: a hard link it made there to a file of root's
// would be handed over by a recursive chown (macOS has no protected_hardlinks).
func TestCIRulesChownsOnlyTheStateDirectory(t *testing.T) {
	t.Parallel()
	sh := readRoleFile(t, "files/ci-rules/nova-ci-rules.sh")
	assert.NotContains(t, sh, `chown -R "$who" state`)
	assert.Contains(t, sh, `[ -d state ] && [ ! -L state ] && chown -h "$who" state`)
}

// The daemon's output is a file of the runner login's in root's directory, made before the daemon names it: in the
// runner's own directory a job could leave a link there that launchd would open.
func TestMacRunnerDaemonLogsOutsideTheRunnersDirectory(t *testing.T) {
	t.Parallel()
	plist := readRoleFile(t, "templates/runner.plist.j2")
	assert.NotContains(t, plist, "_diag/daemon.log")
	assert.Equal(t, 2, strings.Count(plist, "<string>{{ github_runner_macos_log_dir }}/{{ github_runner_label_id }}.log</string>"))
	assert.Equal(t, "/Library/Logs/nova-runner", runnerDefaults(t)["github_runner_macos_log_dir"])
	runner := roleTaskFile(t, "unix-runner.yml")
	dir := runnerTask(t, runner, "the daemons' log directory, root's (macOS)")["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "root", asText(dir["owner"]))
	log := asText(runnerTask(t, runner, "this daemon's log (macOS)")["ansible.builtin.shell"])
	assert.Contains(t, log, `if [ -L "$f" ] || { [ -e "$f" ] && [ ! -f "$f" ]; }; then rm -f -- "$f"; fi`)
	assert.Less(t, taskIndex(runner, "this daemon's log (macOS)"), taskIndex(runner, "the daemon file (macOS)"))
}

// Making a runner idle and putting its labels back reads and writes nothing in its directory (a job writes there and
// root would follow its links): the runner is found on GitHub by the play's name under the record's scope, and its
// labels are kept in root's own directory.
func TestIdleRunnersAreFoundByNameNeverByTheirDirectory(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"wait-idle.yml", "idle-restore.yml"} {
		b, err := os.ReadFile("roles/github-runner/tasks/" + f)
		require.NoError(t, err)
		text := string(b)
		for _, never := range []string{"/.runner", "/.labels", ".nova-labels-off", "gitHubUrl", "agentId"} {
			assert.NotContains(t, text, never, f)
		}
		assert.Contains(t, text, "?name={{ ", f)
		assert.Contains(t, text, "github_runner_state_dir", f)
	}
	assert.Equal(t, "{{ '/var/db/nova-runner' if ansible_facts['system'] == 'Darwin' else '/var/lib/nova-fleet/runner' }}", asText(runnerDefaults(t)["github_runner_state_dir"]))
	shape := asText(runnerTask(t, roleTaskFile(t, "wait-idle.yml"), "the name and scope are of the play's shape")["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, shape, "github_runner_path is match('^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)?$')")
	// a record stray's url only when exact, under an owner the record names; its name only when it is this machine's
	trust := runnerTask(t, roleTaskFile(t, "record-retire.yml"), "a stray's url is trusted for a token")["ansible.builtin.set_fact"].(map[string]any)
	assert.Contains(t, asText(trust["github_runner_stray_trusted"]), `github_runner_stray_url is match('^https://github\.com/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)?/?$')`)
	assert.Contains(t, asText(trust["github_runner_stray_gh_name"]), "inventory_hostname | regex_escape")
}

// As root, nova-ci-rules restarts a runner from the system's daemons only, never reading a login's LaunchAgents.
func TestCIRulesRestartReadsNoLoginsAgentsAsRoot(t *testing.T) {
	t.Parallel()
	sh := readRoleFile(t, "files/ci-rules/nova-ci-rules.sh")
	assert.Contains(t, sh, `[ "$(id -u)" = 0 ] || agents="$(eval echo "~$(owner "$d")")/Library/LaunchAgents"`)
	assert.Contains(t, sh, `for plist in /Library/LaunchDaemons/*.plist ${agents:+"$agents"/*.plist}; do`)
}

// Ansible splits a shell task's text on its quotes before the shell sees it: an apostrophe in a comment breaks the task.
func TestMacRunnerLoginShellTasksHaveBalancedQuotes(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"macos-login.yml", "ssh-localhost.yml", "wait-idle.yml", "idle-restore.yml", "unix-runner.yml", "unix-retire.yml"} {
		for _, task := range flattenTasks(t, roleTaskFile(t, f)) {
			sh := asText(task["ansible.builtin.shell"])
			for _, line := range strings.Split(sh, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "#") {
					assert.NotContains(t, line, "'", "%s: %q: a comment's apostrophe", f, task["name"])
				}
			}
		}
	}
}
