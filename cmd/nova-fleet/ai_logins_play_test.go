package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// ai_logins_play_test.go is the structural half of the ai-logins play: every refusal before the first write, a login
// with its own group only, a locked password, a 0700 home and ~/.ssh and its own key alone, sudo only through a drop-in
// visudo has read, the drop-in of a name without sudo removed, only sudo logins on WSL (interop is root), and a
// read-back that stops the run when a login may do more than the list says.

const aiLoginsRole = "roles/ai-logins"

// aiLoginsTasks is the role's tasks by name, and their names in order.
func aiLoginsTasks(t *testing.T) (map[string]map[string]any, []string) {
	t.Helper()
	b, err := os.ReadFile(aiLoginsRole + "/tasks/main.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	byName := map[string]map[string]any{}
	var order []string
	for _, task := range flattenTasks(t, mapsOf(t, raw)) {
		n := asText(task["name"])
		byName[n] = task
		order = append(order, n)
	}
	return byName, order
}

func TestAILoginsRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	all, order := aiLoginsTasks(t)
	refuse := indexOf(t, order, "every entry is a name of its own with its public key lines")
	assert.Less(t, refuse, indexOf(t, order, "the login (bash, its own group and the AIs', password locked)"))
	refused := asText(all[order[refuse]]["vars"].(map[string]any)["ai_logins_refused"])
	for _, want := range []string{"names no one", "named twice", "key is not one public key line, or a list of them", "key names no key", "one key given twice", "no enabled friend row",
		"['root', ansible_user | default(ansible_facts['user_id']), github_runner_user]"} {
		assert.Contains(t, refused, want)
	}
	assert.Equal(t, []any{}, aiLoginsDefaults(t)["nova_ai_logins"], "no one unless named")
}

func TestAILoginsAreTheirOwnAndOnlySudoWhereNamed(t *testing.T) {
	t.Parallel()
	all, order := aiLoginsTasks(t)
	user := all["the login (bash, its own group and the AIs', password locked)"]["ansible.builtin.user"].(map[string]any)
	assert.Equal(t, "{{ nova_ai_logins_group }}", user["groups"], "its own group and the AIs', no other")
	assert.Equal(t, false, user["append"])
	assert.Equal(t, true, user["password_lock"])
	assert.Equal(t, "/bin/bash", user["shell"])
	home := all["its home (0700)"]["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "0700", home["mode"])
	assert.Equal(t, false, home["follow"], "a linked home is never followed")
	// the whole file, its own keys alone, written as the AI (home-file.sh keys exact): never as root into its home
	key := asText(all["its own keys, and no other"]["ansible.builtin.script"].(map[string]any)["cmd"])
	assert.Contains(t, key, "authorized-keys/files/home-file.sh keys exact {{ item.name | quote }} -")
	assert.Contains(t, key, "{{ ai_logins_own_key_text | b64encode | quote }}")
	// a double-quoted var, so join's \n is a newline: in the folded cmd it would stay a backslash and an n
	assert.Equal(t, "{{ ([item.key] if item.key is string else item.key) | map('trim') | join('\n') }}",
		all["its own keys, and no other"]["vars"].(map[string]any)["ai_logins_own_key_text"])
	assert.Equal(t, false, all["its own keys, and no other"]["check_mode"], "check mode is the script's own (would-change)")
	for _, w := range []string{"its home (0700)", "its own keys, and no other", "its own git identity"} {
		assert.Less(t, indexOf(t, order, "an AI's home holds no link the plays would write through"), indexOf(t, order, w), "the links are read before %q", w)
	}
	links := asText(all["no link in the paths the plays write in an AI's home (lstat, as root)"]["ansible.builtin.script"].(map[string]any)["cmd"])
	for _, rel := range []string{".ssh ", ".ssh/authorized_keys", ".ssh/config ", ".ssh/config.d ", ".ssh/config.d/nova-fleet", ".ssh/nova-fleet.known_hosts", ".gitconfig"} {
		assert.Contains(t, links, rel)
	}

	sudo := all["a sudo login's drop-in, read by visudo before it is installed"]
	drop := sudo["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "/usr/sbin/visudo -cf %s", drop["validate"])
	assert.Equal(t, "0440", drop["mode"])
	assert.Contains(t, asText(drop["content"]), "{{ item.name }} ALL=(ALL:ALL) NOPASSWD: ALL")
	assert.Contains(t, asText(sudo["loop"]), "selectattr('sudo')")
	assert.Contains(t, asText(all["the drop-in of a name that has no sudo now, removed"]["loop"]), "reject('in'")

	here := asText(all["what this machine gets"]["ansible.builtin.set_fact"].(map[string]any)["ai_logins_here"])
	assert.Contains(t, here, "selectattr('sudo') | list) if 'microsoft' in (ansible_facts['kernel'] | lower) else nova_ai_logins")

	read := asText(all["what each login may do, and the logins this play made"]["ansible.builtin.shell"])
	assert.Contains(t, read, `sudo -n -l -U "$u"`)
	wrong := asText(all["no login without sudo is privileged, and every sudo login may run all"]["vars"].(map[string]any)["ai_logins_wrong"])
	assert.Contains(t, wrong, "select('in', nova_ssh_privileged_groups)")
	assert.Contains(t, wrong, "u in ai_logins_sudo and s != 'all'")
	assert.Contains(t, wrong, "u not in ai_logins_sudo and s != 'none'")
}

func aiLoginsDefaults(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(aiLoginsRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	return d
}

// A non-sudo AI is root through no other login: its key, or a line whose comment names it, is found in every other
// login's authorized_keys and removed by its exact key; a sudo AI's keys are not looked for.
func TestAILoginsRemoveAnAIKeyFromOtherLogins(t *testing.T) {
	t.Parallel()
	all, order := aiLoginsTasks(t)
	find := all["an AI's key in another login's authorized_keys"]
	script := asText(find["ansible.builtin.shell"])
	assert.Contains(t, script, `[ "$u" = "$n" ] && continue`, "each AI's own file is left")
	assert.Contains(t, script, `"$n"|"$n"[-@._]*`)
	assert.Contains(t, script, `*command=*) continue`, "a forced-command line gives no shell")
	ai := asText(find["environment"].(map[string]any)["AI"])
	assert.Contains(t, ai, "if not (e.sudo | default(false))", "a sudo AI may be root")
	assert.Contains(t, ai, "{% for k in ([e.key] if e.key is string else e.key) %}", "every key an AI holds is looked for")
	// by its exact key, written as the login: ansible.posix.authorized_key 2.2.2 refuses ssh-mldsa44-ed25519
	rm := asText(all["that line, removed by its exact key"]["ansible.builtin.script"].(map[string]any)["cmd"])
	assert.Contains(t, rm, "home-file.sh keys absent {{ item.split(' ')[1] | quote }} -")
	assert.Contains(t, rm, "{{ item.split(' ', 3)[3] | b64encode | quote }}")
	assert.Less(t, indexOf(t, order, "every entry is a name of its own"), indexOf(t, order, "that line, removed by its exact key"))
}

// An AI hops with its own key forwarded and lands only in its own login: sshd forwards an agent into a member of the
// AIs' group alone (a group that is no privileged one), and ssh-names gives each AI a fleet config that forwards to
// fleet machines with User the AI, then proves a ring of hops and one refusal per pair.
func TestAIHopsForwardOnlyIntoAnAILogin(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	group := asText(d["nova_ai_logins_group"])
	require.NotEmpty(t, group)
	assert.NotContains(t, anyList(d["nova_ssh_privileged_groups"]), group)

	keys := asText(sshdPlay(t)["vars"].(map[string]any)["sshd_keys_content"])
	assert.Contains(t, keys, "AllowAgentForwarding no\nMatch Group {{ nova_ai_logins_group }}\n  AllowAgentForwarding yes\n{% endif %}\n")
	assert.True(t, strings.HasSuffix(keys, "  AllowAgentForwarding yes\n{% endif %}\n"), "the Match block ends the drop-in (it ends with the file)")
	assert.Contains(t, asText(sshdPlay(t)["vars"].(map[string]any)["sshd_wrong"]), "ansible_facts['system'] == 'Linux' and r.allowagentforwarding | default('') != 'no'")

	tpl, err := os.ReadFile("templates/ssh-names.config.j2")
	require.NoError(t, err)
	assert.Contains(t, string(tpl), "  User {{ ssh_names_as | default(hostvars[h].ansible_user) }}\n{%   if ssh_names_as is defined %}\n  ForwardAgent yes\n")
	sn, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	text := string(sn)
	for _, want := range []string{
		`-o ForwardAgent=yes`, `-l "$ai" -p "$port" "$addr"`, `ssh-add -q -t 300 -`,
		`if i % (ssh_names_ai_all | length) == ssh_names_ai_index | int`,
		"select('match', '^(hop failed|deny OPEN) ')",
	} {
		assert.Contains(t, text, want)
	}
}

// Every other login's keys (root's included) are held to nova_authorized_keys: read after every write, the control
// node's key in the fleet login always kept, an unrecorded key named in a failing assert, or removed by its exact key
// with nova_authorized_keys_exclusive, but never from the fleet login while the control node's key is not in its file.
func TestAILoginsHoldEveryLoginsKeysToTheRecord(t *testing.T) {
	t.Parallel()
	all, order := aiLoginsTasks(t)
	scan := indexOf(t, order, "every key of every other login")
	assert.Greater(t, scan, indexOf(t, order, "that line, removed by its exact key"), "after the play's own writes")
	sh := asText(all[order[scan]]["ansible.builtin.shell"])
	assert.Contains(t, sh, "for n in authorized_keys authorized_keys2; do")
	assert.Contains(t, sh, "set -f")
	assert.Contains(t, sh, "getent passwd", "every login, root too")

	audit := asText(all["the keys on record, and those that are not"]["vars"].(map[string]any)["ai_logins_audit"])
	assert.Contains(t, audit, "([nova_admin_login] if nova_admin_login | default('') | length > 0 else [])", "the admin login is one the plays log in as")
	for _, kept := range []string{"u in ours and ctl and blob == ctl", "u == github_runner_user and comment is match('nova-localhost@') and 'from=\"127.0.0.1,::1\"' in opts", "'command=' in opts", "blob in rec", "u in own"} {
		assert.Contains(t, audit, kept)
	}
	prunable := asText(all["the unrecorded keys that may be removed"]["ansible.builtin.set_fact"].(map[string]any)["ai_logins_prunable"])
	assert.Contains(t, prunable, "selectattr('login', 'in', (nova_authorized_keys | default({})).keys() | list)", "never a login the record does not list")
	assert.Contains(t, prunable, "rejectattr('login', 'in', ai_logins_ours | reject('in', ai_logins_controlled) | list)", "never a login the plays use that lacks the control key")
	assert.Contains(t, prunable, "if nova_authorized_keys_exclusive | bool else []")
	prune := all["an unrecorded key, removed by its exact key (nova_authorized_keys_exclusive)"]
	assert.Equal(t, "{{ ai_logins_prunable }}", prune["loop"])
	pc := asText(prune["ansible.builtin.script"].(map[string]any)["cmd"])
	assert.Contains(t, pc, "home-file.sh keys absent {{ item.login | quote }} {{ item.path | quote }}", "from the file it was read in, authorized_keys2 too")
	assert.Contains(t, pc, "{{ (item.type ~ ' ' ~ item.key) | b64encode | quote }}")

	check := all["every key of every login is on record"]
	assert.Contains(t, asText(check["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "AI-LOGINS UNRECORDED")
	// a prune counts only when its own receipt says the key went (third cold review): one that removed nothing stays named
	left := asText(check["vars"].(map[string]any)["ai_logins_left"])
	assert.Contains(t, left, "for r in ai_logins_pruned.results | default([]) if r.item is defined")
	assert.Contains(t, left, "is search('^HOME-FILE [^ ]+ [^ ]+ (changed|would-change) added=0 removed=[1-9]', multiline=true)")
	assert.Contains(t, left, "(the prune did not remove it: ")
	d := aiLoginsDefaults(t)
	assert.Equal(t, map[string]any{}, d["nova_authorized_keys"])
	assert.Equal(t, false, d["nova_authorized_keys_exclusive"], "nothing is removed unless asked")
	b, err := os.ReadFile("ai-logins.yml")
	require.NoError(t, err)
	assert.Less(t, strings.Index(string(b), "name: controlkey"), strings.Index(string(b), "name: ai-logins }"))
}

// A machine of nova_ai_logins_never (hetzner-1, virtualgo and uptime by default) gets no AI login: nothing is made there (no login, no group,
// no drop-in, and no drop-in removed), whatever is there of an AI's is read before the first write and fails the run
// by name, and its keys are still held to the record, with a receipt line of its own.
func TestAILoginsNeverOnAMachineThatMayHaveNone(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []any{"hetzner-1", "virtualgo", "uptime"}, aiLoginsDefaults(t)["nova_ai_logins_never"])
	all, order := aiLoginsTasks(t)
	gets := all["what this machine gets"]["ansible.builtin.set_fact"].(map[string]any)
	assert.Equal(t, "{{ inventory_hostname in nova_ai_logins_never }}", gets["ai_logins_never"])
	assert.True(t, strings.HasPrefix(asText(gets["ai_logins_here"]), "{{ [] if inventory_hostname in nova_ai_logins_never else "), "no login is made there")

	read := all["a machine where no AI login may exist, what is there"]
	assert.Equal(t, "ai_logins_never | bool", read["when"])
	assert.Equal(t, false, read["check_mode"], "read in --check too")
	sh := asText(read["ansible.builtin.shell"])
	for _, want := range []string{`getent passwd "$u"`, `$5 == c { print "PRESENT login " $1 }`, `for f in "$DROPIN"*`} {
		assert.Contains(t, sh, want)
	}
	env := read["environment"].(map[string]any)
	assert.Equal(t, "{{ nova_ai_logins | map(attribute='name') | join(' ') }}", env["NAMES"])
	assert.Equal(t, "{{ nova_ai_logins_comment }}", env["COMMENT"])
	assert.Equal(t, "{{ nova_ai_logins_sudoers }}", env["DROPIN"])
	check := all["no AI login on a machine where none may exist"]
	assert.Contains(t, asText(check["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "AI-LOGINS NEVER {{ inventory_hostname }}: present")
	assert.Contains(t, asText(check["ansible.builtin.assert"].(map[string]any)["fail_msg"]), "nothing was removed")

	never := indexOf(t, order, "no AI login on a machine where none may exist")
	for _, write := range []string{"the AIs' group", "the login (bash", "a sudo login's drop-in", "the drop-in of a name that has no sudo now, removed", "that line, removed by its exact key", "an unrecorded key, removed"} {
		assert.Less(t, never, indexOf(t, order, write), "read before %q", write)
	}
	for _, w := range []string{"the AIs' group (sshd lets its members forward an agent, and gives it nothing else)", "the drop-in of a name that has no sudo now, removed", "the receipt"} {
		assert.Equal(t, "not (ai_logins_never | bool)", all[w]["when"], w)
	}
	for _, w := range []string{"every key of every other login (authorized_keys and authorized_keys2)", "the keys on record, and those that are not", "every key of every login is on record"} {
		assert.NotContains(t, asText(all[w]["when"]), "ai_logins_never", "%s runs there too", w)
	}
	receipt := all["the receipt of a machine where no AI login may exist"]
	assert.Equal(t, "ai_logins_never | bool", receipt["when"])
	msg := asText(receipt["ansible.builtin.debug"].(map[string]any)["msg"])
	assert.Contains(t, msg, "AI-LOGINS {{ inventory_hostname }} NEVER none present")
	assert.Contains(t, msg, "unrecorded={{ ai_logins_unrecorded | length }}")
}

// --check compares an AI login's keys and home where the login is there already, so a key the vars no longer name
// (a rotation) shows as a diff; a login --check would only make is skipped (nothing to compare, no owner yet).
func TestAILoginsCheckShowsTheKeysOfALoginThatIsThere(t *testing.T) {
	t.Parallel()
	all, order := aiLoginsTasks(t)
	read := all["the logins there are (a read)"]
	assert.Equal(t, "passwd", read["ansible.builtin.getent"].(map[string]any)["database"])
	assert.Equal(t, false, read["check_mode"], "read in --check too")
	for _, w := range []string{"its home (0700)", "its own keys, and no other"} {
		assert.Less(t, indexOf(t, order, "the logins there are (a read)"), indexOf(t, order, w))
		assert.Contains(t, asText(all[w]["when"]), "not ansible_check_mode or item.", w)
		assert.Contains(t, asText(all[w]["when"]), "in (ansible_facts.getent_passwd | default({}))", w)
	}
}

// A login the owner keeps by hand on a machine of nova_ai_logins_never (virtualgo: [stella]) fails nothing, is never
// made there, and its own keys are its own; every other login there is still named.
func TestAILoginsNeverKeepsOnlyTheNamedLogins(t *testing.T) {
	t.Parallel()
	assert.Equal(t, map[string]any{}, aiLoginsDefaults(t)["nova_ai_logins_never_kept"])
	all, order := aiLoginsTasks(t)
	gets := all["what this machine gets"]["ansible.builtin.set_fact"].(map[string]any)
	assert.Contains(t, asText(gets["ai_logins_kept"]), "if inventory_hostname in nova_ai_logins_never else []", "only on a never machine")
	assert.Less(t, indexOf(t, order, "the logins kept there by hand, as the read names them"), indexOf(t, order, "no AI login on a machine where none may exist"))
	present := asText(all["no AI login on a machine where none may exist"]["vars"].(map[string]any)["ai_logins_present"])
	assert.Contains(t, present, "reject('in', ai_logins_kept_here)")
	audit := asText(all["the keys on record, and those that are not"]["ansible.builtin.set_fact"].(map[string]any)["ai_logins_unrecorded"]) +
		asText(all["the keys on record, and those that are not"]["vars"].(map[string]any)["ai_logins_audit"])
	// a login kept by hand is never made or removed, but its keys are still held to the record (nova_authorized_keys):
	// the play does not write its file, so nothing else would ever read it (cold review, drift 2026-12-17)
	assert.NotContains(t, audit, "ai_logins_kept", "a kept login's keys stay audited")
	msg := asText(all["the receipt of a machine where no AI login may exist"]["ansible.builtin.debug"].(map[string]any)["msg"])
	assert.Contains(t, msg, "kept={{ ai_logins_kept | join(',') or '-' }}")
}
