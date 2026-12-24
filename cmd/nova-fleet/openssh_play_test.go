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

// openssh_play_test.go is the structural half of the openssh play: a verified OpenSSH build beside the distro's,
// proven on a second listener before port 22 is touched, port 22 switched only under a dead-man's switch and proven
// again before the switch is cancelled, the distro's sshd kept as the rollback. A run that could lock a machine out,
// or run an unverified build, is the failure these pin.

func opensshPlay(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	require.Len(t, plays, 1)
	return plays[0]
}

// opensshOrder is every task's name in run order, a block's tasks after it and its rescue's after those.
func opensshOrder(t *testing.T) (names []string, byName map[string]map[string]any, rescue map[string]map[string]any) {
	t.Helper()
	byName, rescue = map[string]map[string]any{}, map[string]map[string]any{}
	for _, raw := range opensshPlay(t)["tasks"].([]any) {
		task := raw.(map[string]any)
		n := asText(task["name"])
		names = append(names, n)
		byName[n] = task
		for _, b := range anyList(task["block"]) {
			bn := asText(b.(map[string]any)["name"])
			names = append(names, bn)
			byName[bn] = b.(map[string]any)
		}
		for _, r := range anyList(task["rescue"]) {
			rescue[asText(r.(map[string]any)["name"])] = r.(map[string]any)
		}
	}
	return names, byName, rescue
}

func indexOf(t *testing.T, names []string, prefix string) int {
	t.Helper()
	for i, n := range names {
		if strings.HasPrefix(n, prefix) {
			return i
		}
	}
	t.Fatalf("no task named %q", prefix)
	return -1
}

func opensshDefaults(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	return d
}

// The release is pinned: a version that takes the fleet's key type, the SHA256 from the release notes, the release
// key's full fingerprint, the official mirror, and a prefix of the fleet's own, never the distro's paths.
func TestOpenSSHReleaseIsPinned(t *testing.T) {
	t.Parallel()
	d := opensshDefaults(t)
	assert.Equal(t, "10.6p2", d["nova_openssh_version"], "10.6 names the key type ssh-mldsa44-ed25519, as the control node's macOS 27.3 OpenSSH does")
	assert.Equal(t, "9ae44872090cf2f06b3cf9ff147e7f16f309671340763ed2f99248398ae29d5b", d["nova_openssh_sha256"], "the 10.6p2 release notes' SHA256 (base64 muRIcgkM8vBrPPn/FH5/FvMJZxNAdj7S+ZJIOYrinVs=)")
	assert.Regexp(t, `^[0-9a-f]{64}$`, d["nova_openssh_sha256"])
	assert.Regexp(t, `^[0-9A-F]{40}$`, d["nova_openssh_release_key_fpr"])
	assert.True(t, strings.HasPrefix(asText(d["nova_openssh_url"]), "https://cdn.openbsd.org/pub/OpenBSD/OpenSSH/portable/"))
	assert.True(t, strings.HasPrefix(asText(d["nova_openssh_release_key_url"]), "https://cdn.openbsd.org/pub/OpenBSD/OpenSSH/"))
	assert.True(t, strings.HasPrefix(asText(d["nova_openssh_prefix"]), "/opt/nova/"), "never over the distro's files")
}

// The build is checked before it is built: the tarball's checksum at download, then a VALIDSIG by the pinned key.
func TestOpenSSHBuildIsVerifiedFirst(t *testing.T) {
	t.Parallel()
	names, byName, _ := opensshOrder(t)
	get := byName["the release tarball, its SHA256 the one in the release notes"]
	require.NotNil(t, get)
	assert.Equal(t, "sha256:{{ nova_openssh_sha256 }}", get["ansible.builtin.get_url"].(map[string]any)["checksum"])
	sig := byName["the signature is good and made by the pinned release key"]
	require.NotNil(t, sig)
	assert.Contains(t, asText(sig["ansible.builtin.shell"]), "VALIDSIG {{ nova_openssh_release_key_fpr }} ")
	assert.Less(t, indexOf(t, names, "the signature is good"), indexOf(t, names, "configure, build and stage"))
	build := asText(byName["configure, build and stage (distro hardening flags, PAM, systemd notify, privsep user sshd, /etc/ssh)"]["ansible.builtin.shell"])
	for _, want := range []string{"dpkg-buildflags --get CFLAGS", "--with-pam", "--sysconfdir=/etc/ssh", "--with-privsep-user=sshd", "SYSTEMD_NOTIFY 1", "install-nokeys"} {
		assert.Contains(t, build, want)
	}
}

// Port 22 is touched only after both logins worked on the second listener, and only with the dead-man's switch armed;
// the switch is cancelled only after both logins worked on port 22.
func TestOpenSSHSwitchOrder(t *testing.T) {
	t.Parallel()
	p := opensshPlay(t)
	assert.Equal(t, 1, p["serial"])
	assert.Equal(t, false, p["become"])
	names, _, rescue := opensshOrder(t)
	probe := indexOf(t, names, "both logins on the second listener")
	arm := indexOf(t, names, "the dead-man's switch (")
	sw := indexOf(t, names, "port 22 to the new sshd")
	proof := indexOf(t, names, "both logins on port 22")
	cancel := indexOf(t, names, "the dead-man's switch, cancelled")
	client := indexOf(t, names, "the client in /usr/local/bin")
	assert.True(t, indexOf(t, names, "a new connection to it with the login's key") < probe)
	assert.True(t, indexOf(t, names, "a new connection to it as root with only the post-quantum identity") < probe)
	assert.True(t, probe < arm && arm < sw && sw < proof && proof < cancel && cancel < client, "order: %v", names)
	require.Contains(t, rescue, "back to the distro's sshd, now")
	assert.Equal(t, "{{ openssh_revert }}", rescue["back to the distro's sshd, now"]["ansible.builtin.command"])
}

// The unit keeps open sessions (KillMode=process), never conflicts with the distro's units (a package upgrade's start
// job would stop it), and the distro's units are kept from starting by their own condition file, not removed.
func TestOpenSSHUnitAndRevert(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, "KillMode=process")
	assert.Contains(t, s, "WantedBy=multi-user.target")
	assert.NotRegexp(t, regexp.MustCompile(`(?m)^\s*Conflicts=`), s)
	assert.Contains(t, s, "touch /etc/ssh/sshd_not_to_be_run")
	assert.Contains(t, s, "rm -f /etc/ssh/sshd_not_to_be_run")
	assert.Contains(t, s, "systemctl start ssh.socket")
	assert.NotContains(t, s, "apt remove")
	assert.NotContains(t, s, "/usr/sbin/sshd ") // the distro's binary is never replaced or named for writing
	_, byName, _ := opensshOrder(t)
	conf := byName["the new sshd's config (the distro's, plus the post-quantum key type)"]["ansible.builtin.copy"].(map[string]any)
	assert.Contains(t, asText(conf["content"]), "PubkeyAcceptedAlgorithms +{{ nova_sshd_pubkey_add | join(',') }}")
	assert.Contains(t, asText(conf["content"]), "Include /etc/ssh/sshd_config")
	assert.Equal(t, "{{ openssh_sshd }} -t -f %s", conf["validate"])
	assert.Equal(t, "{{ openssh_conf_new }}", conf["dest"])
}

// An upgrade (nova-sshd running another fleet build) never touches what the running sshd or a reboot would read before
// the switch: the new config and unit are written beside them (.next), the second listener proves the new build with
// them, and only the switch, under the dead-man's switch, moves them into place and restarts nova-sshd. The revert
// keeps the distro units' state the first switch recorded, and takes away the client links of any fleet build.
func TestOpenSSHUpgradeSwitchesOnlyUnderTheDeadman(t *testing.T) {
	t.Parallel()
	names, byName, rescue := opensshOrder(t)
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "{{ openssh_conf ~ openssh_next }}", vars["openssh_conf_new"])
	assert.Equal(t, "{{ openssh_unit ~ openssh_next }}", vars["openssh_unit_new"])
	assert.Equal(t, "{{ '.next' if openssh_upgrade | default(false) | bool else '' }}", vars["openssh_next"])
	unit := byName["the unit"]["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ openssh_unit_new }}", unit["dest"])
	assert.Contains(t, asText(unit["content"]), "ExecStart={{ openssh_sshd }} -D -f {{ openssh_conf }}", "the unit names the config's final path")
	probe := listText(byName["the second listener (new sshd, same config, {{ openssh_addr }}:{{ nova_openssh_probe_port }})"]["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, probe, "{{ openssh_conf_new }}")
	sw := asText(byName["port 22 to the new sshd (distro units stopped and disabled, open sessions kept)"]["ansible.builtin.shell"])
	for _, want := range []string{"mv -f {{ openssh_conf_new }} {{ openssh_conf }}", "mv -f {{ openssh_unit_new }} {{ openssh_unit }}", "systemctl daemon-reload", "systemctl restart nova-sshd.service"} {
		assert.Contains(t, sw, want)
	}
	assert.Less(t, indexOf(t, names, "the dead-man's switch ("), indexOf(t, names, "port 22 to the new sshd"))
	facts := byName["the state read"]["ansible.builtin.set_fact"].(map[string]any)
	assert.Equal(t, "{{ openssh_active | bool and openssh_exe == openssh_sshd }}", facts["openssh_running"], "only the pinned build running is left as declared")
	state := asText(byName["the tailnet address and the distro units' state, as they are"]["ansible.builtin.shell"])
	assert.Contains(t, state, `readlink "/proc/$p/exe"`)
	assert.Contains(t, state, "recorded=")
	require.Contains(t, byName, "an upgrade knows the distro units' state the first switch recorded")
	require.Contains(t, rescue, "an upgrade's unswitched config and unit, removed")
	rev := asText(byName["the revert, recording the distro units as they are before the switch"]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, rev, "{{ openssh_prefix | dirname }}/openssh-*/bin/")
	assert.Contains(t, rev, "(ssh.socket {{ openssh_was_socket }}, ssh.service {{ openssh_was_service }})", "the line an upgrade reads the recorded state back from")
	assert.Equal(t, true, byName["the tailnet address and the distro units' state, as they are"]["become"], "root's sshd exe is readable only as root")
}

// Nothing on a machine changes before the control node has shown the proof identity loads as the post-quantum type
// (a 10.5 key does not load in 10.6), and a host key set aside by a run that then fails is put back.
func TestOpenSSHPreflightAndHostKeyRestore(t *testing.T) {
	t.Parallel()
	names, byName, rescue := opensshOrder(t)
	pre := indexOf(t, names, "the proof identity loads on the control node")
	gate := indexOf(t, names, "the proof identity is one the proofs can use")
	assert.Less(t, pre, gate)
	assert.Less(t, gate, indexOf(t, names, "the build the control node holds"))
	assert.Less(t, gate, indexOf(t, names, "the tailnet address and the distro units' state"))
	assert.Equal(t, "localhost", byName["the proof identity loads on the control node as the post-quantum type"]["delegate_to"])
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "{{ openssh_pq_cmd[:-4] + ['/bin/sh', '-c', openssh_pq_preflight_script, 'openssh-pq-preflight'] }}", vars["openssh_pq_preflight_cmd"])
	assert.Equal(t, "--", asText(anyList(vars["openssh_pq_cmd"])[len(anyList(vars["openssh_pq_cmd"]))-5]), "[:-4] ends at exec's --")
	put := rescue["the post-quantum host key set aside this run, put back"]
	require.NotNil(t, put)
	assert.Contains(t, asText(put["ansible.builtin.shell"]), `mv -f "{{ openssh_hostkey }}.unreadable" "{{ openssh_hostkey }}"`)
	assert.Equal(t, "openssh_hostkey_aside is defined and openssh_hostkey_aside is changed", put["when"])
	assert.Equal(t, "openssh_hostkey_aside", byName["a post-quantum host key the new build cannot read, set aside (.unreadable) to be made again"]["register"])
	d := opensshDefaults(t)
	assert.True(t, strings.HasSuffix(asText(d["nova_openssh_proof_store"]), "/.config/nova-secrets/store"), "the git store, not the stale ~/.local/share copy")
}

// The host key set aside is put back by the rescue whatever fails after it: the set-aside is the first task of the
// block that rescue guards, and the new key, the config sshd -t validates, the -T answer and the unit are all inside
// it. Before, they ran ahead of the block, and a failure there left a key the running older build cannot read at the
// live path, so a later restart dropped the post-quantum host key (Aurora's review of #6666).
func TestOpenSSHHostKeySetAsideIsUnderTheRescue(t *testing.T) {
	t.Parallel()
	var block []any
	var rescue []any
	for _, raw := range opensshPlay(t)["tasks"].([]any) {
		task := raw.(map[string]any)
		if asText(task["name"]) == "switch, proven, or put back" {
			block, rescue = anyList(task["block"]), anyList(task["rescue"])
		}
	}
	require.NotEmpty(t, block)
	var names []string
	for _, b := range block {
		names = append(names, asText(b.(map[string]any)["name"]))
	}
	assert.Equal(t, "a post-quantum host key the new build cannot read, set aside (.unreadable) to be made again", names[0])
	for _, want := range []string{
		"the post-quantum host key (made on the machine; the private half never leaves it)",
		"the new sshd's config (the distro's, plus the post-quantum key type)",
		"the new sshd's answer",
		"it takes the post-quantum key type and only the post-quantum kex",
		"the unit",
		"the revert, recording the distro units as they are before the switch",
		"the dead-man's switch (the revert in {{ nova_openssh_deadman }} s unless cancelled)",
	} {
		assert.Contains(t, names, want)
	}
	var rescued []string
	for _, r := range rescue {
		rescued = append(rescued, asText(r.(map[string]any)["name"]))
	}
	assert.Contains(t, rescued, "the post-quantum host key set aside this run, put back")
}

// The post-quantum proof offers that one identity only and never writes the private key anywhere: it goes from the
// environment into a throwaway agent on stdin, and the variable is unset before ssh runs.
func TestOpenSSHProofOffersOnlyThePQIdentity(t *testing.T) {
	t.Parallel()
	vars := opensshPlay(t)["vars"].(map[string]any)
	script := asText(vars["openssh_pq_script"])
	for _, want := range []string{"-F none", "IdentitiesOnly=yes", "ssh-add -q -", "unset {{ nova_openssh_proof_secret }}", "StrictHostKeyChecking=yes", "ssh-agent -k"} {
		assert.Contains(t, script, want)
	}
	assert.NotRegexp(t, regexp.MustCompile(`>\s*"?\$d/id"?\s*$`), script, "no private key file")
	assert.NotContains(t, script, "echo \"${{")
}

// The sshd play keeps its drop-in readable by the distro's sshd on Linux (the rollback), and reloads nova-sshd too,
// but only where openssh.yml made it: systemctl fails a reload naming a unit that does not exist (hulk, 2026-12-03,
// before its openssh run), so a machine without nova-sshd reloads ssh.service alone.
func TestSSHDDropInStaysDistroReadable(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, "'/usr/bin/ssh' if ansible_facts['system'] == 'Linux' else 'ssh' }} -Q key")
	assert.NotContains(t, s, "systemctl try-reload-or-restart ssh.service nova-sshd.service")
	assert.Equal(t, 1, strings.Count(s, `ansible.builtin.command: { argv: "{{ sshd_reload }}" }`))
	assert.Contains(t, s, "{{ (sshd_reload | map('quote') | join(' ')) if ansible_facts['system'] == 'Linux' else ':' }}", "the revert reloads the same units")
	vars := sshdPlay(t)["vars"].(map[string]any)
	assert.Equal(t, `{{ ['systemctl', 'try-reload-or-restart', 'ssh.service'] + (['nova-sshd.service'] if (sshd_nova_unit.stat | default({})).exists | default(false) else []) }}`, vars["sshd_reload"])
	var stat map[string]any
	for _, raw := range sshdPlay(t)["tasks"].([]any) {
		task := raw.(map[string]any)
		if task["register"] == "sshd_nova_unit" {
			stat = task
		}
	}
	require.NotNil(t, stat, "the nova-sshd unit is looked for")
	assert.Equal(t, map[string]any{"path": "/etc/systemd/system/nova-sshd.service"}, stat["ansible.builtin.stat"])
	o, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	assert.Contains(t, string(o), "openssh_unit: /etc/systemd/system/nova-sshd.service", "the unit openssh.yml makes")
}

// The post-quantum host key is made on the machine (never copied in), offered first by nova-sshd, and the
// post-quantum proof trusts that key alone and offers only its type; the classical host keys are not touched.
func TestOpenSSHPostQuantumHostKey(t *testing.T) {
	t.Parallel()
	d := opensshDefaults(t)
	assert.Equal(t, []any{"ssh-mldsa44-ed25519"}, d["nova_sshd_hostkey_add"])
	assert.Equal(t, "mldsa44-ed25519", d["nova_openssh_hostkey_type"])
	names, byName, _ := opensshOrder(t)
	gen := byName["the post-quantum host key (made on the machine; the private half never leaves it)"]
	require.NotNil(t, gen)
	cmd := gen["ansible.builtin.command"].(map[string]any)
	assert.Equal(t, "{{ openssh_hostkey }}", cmd["creates"], "an existing key is never replaced")
	assert.Contains(t, listText(cmd["argv"]), "-q")
	assert.Less(t, indexOf(t, names, "the post-quantum host key (made"), indexOf(t, names, "the new sshd's config"))
	// a key an older build made under the old type name is set aside, never deleted, before the new one is made
	aside := asText(byName["a post-quantum host key the new build cannot read, set aside (.unreadable) to be made again"]["ansible.builtin.shell"])
	assert.Contains(t, aside, `mv -f "{{ openssh_hostkey }}" "{{ openssh_hostkey }}.unreadable"`)
	assert.Less(t, indexOf(t, names, "whether the new build reads it"), indexOf(t, names, "a post-quantum host key the new build cannot read"))
	assert.Less(t, indexOf(t, names, "a post-quantum host key the new build cannot read"), indexOf(t, names, "the post-quantum host key (made"))
	conf := asText(byName["the new sshd's config (the distro's, plus the post-quantum key type)"]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, conf, "HostKeyAlgorithms ^{{ nova_sshd_hostkey_add | join(',') }}")
	assert.NotContains(t, conf, "HostKey /", "no HostKey line: sshd's default list keeps every classical host key")
	script := asText(opensshPlay(t)["vars"].(map[string]any)["openssh_pq_script"])
	assert.Contains(t, script, `UserKnownHostsFile="$4"`)
	assert.Contains(t, script, `HostKeyAlgorithms="$5"`)
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "slurp: { src: \"{{ openssh_hostkey }}\" }", "the private half is never read")
}

// On a Mac the sshd play makes the host key and offers it first, and keeps the session only if a new connection that
// takes nothing but that host key type verifies it; on Linux (the distro's OpenSSH) the drop-in gains nothing.
func TestSSHDPostQuantumHostKeyWhereKnown(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, `sshd_hostkey_add: "{{ [] if sshd_pubkey_only | bool else (nova_sshd_hostkey_spellings | select('in', sshd_q_key.stdout_lines) | list) }}"`)
	assert.Contains(t, s, "HostKeyAlgorithms ^{{ sshd_hostkey_add | join(',') }}")
	assert.Contains(t, s, "{% if sshd_hostkey_add | length > 0 %}")
	assert.Contains(t, s, "not (sshd_hostkey_provable | bool) or sshd_pq_hostkey.rc == 0")
	assert.Contains(t, s, `sshd_hostkey_provable: "{{ sshd_hostkey_add | length > 0 and sshd_hostkey_add | difference(sshd_control_q_key.stdout_lines) | length == 0 }}"`)
	assert.Contains(t, s, `mv -f "{{ sshd_hostkey }}" "{{ sshd_hostkey }}.unreadable"`, "a key this OpenSSH cannot read is set aside, never deleted")
	assert.Contains(t, s, "creates: \"{{ sshd_hostkey }}\"")
}

// ansible's copy compares its checksum argument as SHA-1: the control node's stat must give SHA-1, or every copy
// fails (the canary's first run, 2026-12-03).
func TestOpenSSHCopyChecksumIsSHA1(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "checksum_algorithm: sha256")
	assert.Equal(t, 2, strings.Count(string(b), "checksum_algorithm: sha1"))
}

// A task skipped with its block still writes its register: the stat the copy reads runs outside the build block, so
// a run that finds the build cached keeps the stat it made (the canary's second run, 2026-12-03).
func TestOpenSSHStatReadByTheCopyIsNeverSkipped(t *testing.T) {
	t.Parallel()
	names, byName, _ := opensshOrder(t)
	top := map[string]bool{}
	for _, raw := range opensshPlay(t)["tasks"].([]any) {
		top[asText(raw.(map[string]any)["name"])] = true
	}
	n := 0
	for name, task := range byName {
		if task["register"] == "openssh_art" {
			n++
			if !top[name] {
				t.Errorf("%q registers openssh_art inside a block", name)
			}
		}
	}
	assert.Equal(t, 2, n)
	assert.Less(t, indexOf(t, names, "the build the control node holds now"), indexOf(t, names, "the build on this machine"))
}

// sshd -T of 10.5 prints its keywords in their config case (HostKey), 10.2's in lower case: every check of its answer
// ignores case (the canary's third run, 2026-12-03).
func TestOpenSSHReadsSSHDTInAnyCase(t *testing.T) {
	t.Parallel()
	_, byName, _ := opensshOrder(t)
	that := listText(byName["it takes the post-quantum key type and only the post-quantum kex"]["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, that, "in (openssh_t.stdout_lines | map('lower') | list)")
	assert.NotContains(t, that, "in openssh_t.stdout_lines")
}

// The proof's script reaches sh as written (expand_argument_vars off: ansible's expansion put the control login's own
// $SSH_AUTH_SOCK into it, the canary's fourth and fifth runs, 2026-12-03), the login's own agent is never inherited,
// and the proof stops if the throwaway agent did not start.
func TestOpenSSHProofAgentIsItsOwn(t *testing.T) {
	t.Parallel()
	script := asText(opensshPlay(t)["vars"].(map[string]any)["openssh_pq_script"])
	assert.Contains(t, script, "unset SSH_AUTH_SOCK SSH_AGENT_PID")
	assert.Contains(t, script, "mktemp -d /tmp/nova-pq.XXXXXX")
	assert.Contains(t, script, `[ "${SSH_AUTH_SOCK:-}" = "$d/agent" ] && [ -n "${SSH_AGENT_PID:-}" ] || exit 97`)
	assert.Less(t, strings.Index(script, "unset SSH_AUTH_SOCK"), strings.Index(script, "ssh-add"))
	assert.Less(t, strings.Index(script, `[ "${SSH_AUTH_SOCK:-}" = "$d/agent" ]`), strings.Index(script, "ssh-add -q -"))
	_, byName, _ := opensshOrder(t)
	for _, n := range []string{"a new connection to it as root with only the post-quantum identity", "a new connection on port 22 as root with only the post-quantum identity"} {
		cmd := byName[n]["ansible.builtin.command"].(map[string]any)
		assert.Equal(t, false, cmd["expand_argument_vars"], n)
	}
}

// sshd announces portable's SSH_VERSION without the pN suffix (10.5p1 says OpenSSH_10.5): the banner check compares
// the whole announced word with that, so the distro's OpenSSH_10.2p1 never passes (the canary's sixth run, 2026-12-03).
func TestOpenSSHBannerIsTheVersionWithoutPortableSuffix(t *testing.T) {
	t.Parallel()
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "OpenSSH_{{ nova_openssh_version | regex_replace('p[0-9]+$', '') }}", vars["openssh_banner"])
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "('remote software version OpenSSH_' ~ nova_openssh_version)")
	assert.Equal(t, 2, strings.Count(string(b), "_banner == openssh_banner"))
}

// The reversed witness leaves the dead-man's switch armed and checks that it put the distro's sshd back with logins
// working, and a plain run never skips the cancel.
func TestOpenSSHDeadmanWitness(t *testing.T) {
	t.Parallel()
	names, byName, _ := opensshOrder(t)
	assert.Equal(t, "not openssh_running | bool and not openssh_witness | bool", byName["the dead-man's switch, cancelled"]["when"])
	fired := asText(byName["the dead-man's switch fires (witness)"]["ansible.builtin.shell"])
	for _, want := range []string{"systemctl is-active -q nova-sshd.service || break", "sshd_not_to_be_run", "OPENSSH REVERTED"} {
		assert.Contains(t, fired, want)
	}
	that := listText(byName["the distro's sshd answers again, nothing of the switch left (witness)"]["ansible.builtin.assert"].(map[string]any)["that"])
	for _, want := range []string{"nova=inactive", "socket=active", "timer=inactive", "condition=none", "openssh_after.rc == 0", "openssh_after_banner != openssh_banner"} {
		assert.Contains(t, that, want)
	}
	assert.Less(t, indexOf(t, names, "the dead-man's switch fires (witness)"), indexOf(t, names, "the receipt"))
	assert.Less(t, indexOf(t, names, "the witness ends here"), indexOf(t, names, "the receipt"))
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "{{ nova_openssh_witness_deadman | default(false) | bool }}", vars["openssh_witness"])
}

// Only the first contact lets off a machine that does not answer; a later unreachable task (a loaded machine whose
// sudo outlasts the timeout, seen on hetzner1 2026-12-03) stops the run for it, so no guard of sshd (the checks, the
// dead-man's switch) is ever passed over as ignored and followed by the switch.
func TestSSHDPlaysStopOnAnUnreachableTaskAfterFirstContact(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"openssh.yml", "sshd.yml"} {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		var plays []map[string]any
		require.NoError(t, yaml.Unmarshal(b, &plays), f)
		require.Len(t, plays, 1, f)
		p := plays[0]
		_, set := p["ignore_unreachable"]
		assert.False(t, set, "%s: ignore_unreachable at play level", f)
		assert.Equal(t, false, p["gather_facts"], f)
		tasks, _ := p["tasks"].([]any)
		require.NotEmpty(t, tasks, f)
		first, _ := tasks[0].(map[string]any)
		_, setup := first["ansible.builtin.setup"]
		assert.True(t, setup, "%s: first task gathers facts", f)
		assert.Equal(t, true, first["ignore_unreachable"], f)
		assert.Equal(t, 1, strings.Count(string(b), "ignore_unreachable:"), "%s: ignore_unreachable only on the first contact", f)
	}
}

// sshd runs as root from the installed tree, so the play makes it root's alone and stops before the new sshd runs if
// any path under it, or above it, is writable by another user (vision 2026-12-03: the tree was the CI login's).
func TestOpenSSHTreeIsRootsAlone(t *testing.T) {
	t.Parallel()
	names, byName, _ := opensshOrder(t)
	unpack := indexOf(t, names, "unpacked under {{ openssh_prefix }}")
	fix := indexOf(t, names, "the tree owned by root, written by no one else")
	check := indexOf(t, names, "any path of the tree a user other than root could write")
	above := indexOf(t, names, "the directories above the tree, the same")
	gate := indexOf(t, names, "the tree is root's alone")
	firstRun := indexOf(t, names, "the new sshd's version")
	assert.True(t, unpack < fix && fix < check && check < above && above < gate && gate < firstRun, "order")

	u := byName["unpacked under {{ openssh_prefix }}"]["ansible.builtin.unarchive"].(map[string]any)
	assert.Equal(t, "root", u["owner"])
	assert.Equal(t, "root", u["group"])
	assert.Contains(t, anyList(u["extra_opts"]), "--no-same-owner")
	f := byName["the tree owned by root, written by no one else"]
	ff := f["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, true, ff["recurse"])
	assert.Equal(t, false, ff["follow"])
	assert.Equal(t, "root", ff["owner"])
	assert.Equal(t, "root", ff["group"])
	assert.Equal(t, "go-w", ff["mode"])
	assert.Equal(t, true, f["become"])
	for _, n := range []string{"the tree owned by root, written by no one else", "any path of the tree a user other than root could write", "the directories above the tree, the same"} {
		_, skip := byName[n]["when"]
		assert.False(t, skip, "%s runs on every run", n)
	}
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "tar --owner=0 --group=0 --numeric-owner -C stage")
}

// A build links its release's own libc and libcrypto, so the control node keeps one per distribution release and
// architecture (mail, Ubuntu 24.04, joined a fleet built on 26.04); the compile runs at the lowest priority so the
// machine it builds on keeps serving (a build host may be the machine itself).
func TestOpenSSHBuildIsPerDistributionRelease(t *testing.T) {
	t.Parallel()
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "openssh-{{ nova_openssh_version }}-{{ ansible_facts['distribution'] | lower }}-{{ ansible_facts['distribution_version'] }}-{{ ansible_facts['architecture'] }}.tar.gz", vars["openssh_artifact_name"])
	b, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), `nice -n 19 make -j"$(nproc)"`)
}

// The drop-in names only the key exchanges the distro's OpenSSH knows (Ubuntu 24.04's 9.6 has sntrup761x25519 but no
// mlkem768x25519), since the distro's sshd reads it too; a machine with no post-quantum kex at all is refused; and
// nova-sshd sets the fleet's whole list itself, ahead of the distro's config, and must read exactly that list.
func TestKexIsWhatEachSSHDKnows(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, `ansible.builtin.command: "{{ '/usr/bin/ssh' if ansible_facts['system'] == 'Linux' else 'ssh' }} -Q kex"`)
	assert.Contains(t, s, `that: nova_sshd_kex | select('in', sshd_q_kex.stdout_lines) | list | length > 0`)
	assert.Contains(t, s, `sshd_kex: "{{ nova_sshd_kex | select('in', sshd_q_kex.stdout_lines) | list }}"`)
	o, err := os.ReadFile("openssh.yml")
	require.NoError(t, err)
	conf := string(o)
	_, byName, _ := opensshOrder(t)
	newConf := asText(byName["the new sshd's config (the distro's, plus the post-quantum key type)"]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.Contains(t, newConf, "KexAlgorithms {{ nova_sshd_kex | join(',') }}\n"+
		"PubkeyAcceptedAlgorithms +{{ nova_sshd_pubkey_add | join(',') }}\n"+
		"HostKeyAlgorithms ^{{ nova_sshd_hostkey_add | join(',') }}\n"+
		"Include /etc/ssh/sshd_config\n", "nova-sshd's list before the distro's config")
	assert.Contains(t, conf, "| split(' ') | last | split(',')) == nova_sshd_kex")
}

// openssh.yml switches a machine on its own ansible_port (22 by default, or a WSL guest distro's port such as 2022 when
// -e nova_openssh_wsl=true), checks that nova-sshd's resolved config listens on that port without colliding with the
// probe or second listener, avoids starting ssh.socket in the revert when ssh.socket was not enabled (its hardcoded
// port 22 belongs to the WSL host distro in their shared network), and keeps a non-22 guest's login proofs under its
// own inventory name and [host]:port known-hosts alias so the host distro's port-22 ssh_config block cannot poison it.
func TestOpenSSHParameterizedOnAnsiblePortForHostAndWSLGuest(t *testing.T) {
	t.Parallel()
	vars := opensshPlay(t)["vars"].(map[string]any)
	assert.Equal(t, "{{ ansible_port | default(22) | int }}", vars["openssh_port"])
	assert.Equal(t, "{{ openssh_target if (openssh_port | int) == 22 else '[' ~ openssh_target ~ ']:' ~ (openssh_port | string) }}", vars["openssh_hostkey_alias"])
	assert.Equal(t, "{{ ['-o', 'HostName=' ~ openssh_target, inventory_hostname] if (openssh_port | int) != 22 else [openssh_target] }}", vars["openssh_login_dest"])

	_, byName, _ := opensshOrder(t)
	left := asText(byName["why this machine is left"]["ansible.builtin.set_fact"].(map[string]any)["openssh_left"])
	assert.NotContains(t, left, "WSL guest of ", "WSL guests take 10.6p2 on their own ansible_port under nova_openssh_wsl=true")
	assert.Contains(t, left, "(nova_wsl_host is defined or 'microsoft' in (ansible_facts['kernel'] | lower)) and not (nova_openssh_wsl | default(false) | bool)")

	secondGate := listText(byName["the second-listener mode runs only on machines named with -l, never with the witness"]["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, secondGate, "openssh_port | int")

	tGate := listText(byName["it takes the post-quantum key type and only the post-quantum kex"]["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, tGate, "(nova_openssh_probe_port | int) != (openssh_port | int)")
	assert.Contains(t, tGate, "'port ' ~ (openssh_port | string)")

	rev := asText(byName["the revert, recording the distro units as they are before the switch"]["ansible.builtin.copy"].(map[string]any)["content"])
	assert.NotContains(t, rev, "\nsystemctl start ssh.socket\n", "a guest with ssh.socket disabled must not start ssh.socket on the host distro's port 22")
	assert.Contains(t, rev, "{{ 'systemctl start ssh.socket' if openssh_was_socket == 'enabled' else ")

	probeLogin := asText(byName["a new connection to it with the login's key"]["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, probeLogin, "'HostKeyAlias=' ~ openssh_hostkey_alias")
	assert.Contains(t, probeLogin, "openssh_login_dest")

	p22Login := asText(byName["a new connection on port 22 with the login's key"]["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, p22Login, "'-p', openssh_port | string")
	assert.Contains(t, p22Login, "openssh_login_dest")

	p22PQ := asText(byName["a new connection on port 22 as root with only the post-quantum identity"]["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, p22PQ, "openssh_pq_cmd + [openssh_port | string,")
	assert.NotContains(t, p22PQ, "['22'")

	witLogin := asText(byName["a new connection on port 22 after it fired (witness)"]["ansible.builtin.command"].(map[string]any)["argv"])
	assert.Contains(t, witLogin, "'-p', openssh_port | string")
	assert.Contains(t, witLogin, "openssh_login_dest")
}

// amd-3 and every runner machine, 2026-12-17: once the client moved to 10.6p2, each AI login's fleet ssh config, written
// by ssh-names under 10.5 (ssh-mldsa44-ed25519@openssh.com), stopped all its ssh. The run now names such logins after
// the client is linked, outside the switch's block (its rescue would revert a good sshd over a client config), as a
// read under --check too, and sends them to ssh-names. The file is an AI's own and the task is root's, so it is read
// as text and never given to ssh: ssh -G would run a Match exec as root (openssh_names_functional_test.go proves it).
func TestOpenSSHNamesTheLoginsWhoseFleetConfigTheNewClientCannotRead(t *testing.T) {
	t.Parallel()
	const readName = "each login whose fleet ssh config names an algorithm the client in /usr/local/bin does not know"
	names, byName, rescue := opensshOrder(t)
	client := indexOf(t, names, "the client in /usr/local/bin")
	read := indexOf(t, names, readName)
	stop := indexOf(t, names, "every login's fleet ssh config reads under this client")
	receipt := indexOf(t, names, "the receipt")
	assert.True(t, client < read && read < stop && stop < receipt, "order: %v", names)
	assert.NotContains(t, rescue, readName)
	for _, raw := range opensshPlay(t)["tasks"].([]any) {
		task := raw.(map[string]any)
		for _, b := range anyList(task["block"]) {
			assert.NotEqual(t, readName, asText(b.(map[string]any)["name"]), "outside the switch's block")
		}
	}
	r := byName[readName]
	assert.Equal(t, false, r["check_mode"])
	assert.Equal(t, false, r["changed_when"])
	sh := asText(r["ansible.builtin.shell"])
	assert.NotContains(t, sh, " -G", "an AI's file is never given to ssh as root")
	assert.NotContains(t, sh, " -F ", "an AI's file is never given to ssh as root")
	assert.Contains(t, sh, `"$c" -Q "$q"`, "the names the client knows come from the client alone")
	assert.Contains(t, sh, `for p in "$h/.ssh" "$h/.ssh/config.d" "$f"; do`, "no part of the path is followed when a link")
	assert.Contains(t, sh, `[ -L "$p" ] && { echo "$u: $p is a link`, "a link is named, a stop")
	assert.Contains(t, sh, `$h/.ssh/config.d/nova-fleet`)
	a := byName["every login's fleet ssh config reads under this client"]["ansible.builtin.assert"].(map[string]any)
	assert.Equal(t, "openssh_names_unread.stdout_lines | length == 0", asText(a["that"]))
	assert.Contains(t, asText(a["fail_msg"]), "OPENSSH SSH-NAMES OWED")
	assert.Contains(t, asText(a["fail_msg"]), "run: nova-fleet ssh-names")
}
