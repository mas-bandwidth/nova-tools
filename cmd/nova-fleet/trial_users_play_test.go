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

// trial_users_play_test.go is the structural half of the trial-users play: the sudoers text grants the login one
// root-owned program, with the wall's flags pinned first, as the trial users and nothing else; every refusal comes
// before the first write; the accounts are locked system users in their own group only; no directory is written by
// both a trial user and the login; the play needs -l, an opt-in and a fleet login; removal is behind its flag.
// trial_users_functional_test.go renders the sudoers text through ansible-core and visudo, and
// trial_users_scripts_functional_test.go runs the role's scripts.

const trialUsersRole = "roles/trial-users"

func trialUsersTasks(t *testing.T, file string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(trialUsersRole + "/tasks/" + file)
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	return flattenTasks(t, mapsOf(t, raw))
}

func trialUsersTask(t *testing.T, tasks []map[string]any, name string) map[string]any {
	t.Helper()
	for _, task := range tasks {
		if task["name"] == name {
			return task
		}
	}
	t.Fatalf("no task %q", name)
	return nil
}

func trialUsersIndex(tasks []map[string]any, name string) int {
	for i, task := range tasks {
		if task["name"] == name {
			return i
		}
	}
	return -1
}

func TestTrialUsersSudoersGrantsOnlyThePinnedWall(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(trialUsersRole + "/templates/sudoers.j2")
	require.NoError(t, err)
	text := string(b)
	var rules []string
	for _, l := range strings.Split(text, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "{%") {
			rules = append(rules, l)
		}
	}
	assert.Equal(t, []string{
		"Runas_Alias NOVA_TRIAL_USERS = {{ trial_users_names | join(', ') }}",
		// sudo-rs: the listed arguments must come first, exactly; the trailing * allows any after them
		"Cmnd_Alias NOVA_TRIAL_SANDBOX = {{ trial_users_sandbox }} --system-roots minimal --net-deny *",
		// no arguments listed: any; nova-trial-reset itself refuses all but [--kill] trial<K>
		"Cmnd_Alias NOVA_TRIAL_RESET = {{ trial_users_reset }}",
		"Defaults>NOVA_TRIAL_USERS env_reset, !setenv",
		`Defaults>NOVA_TRIAL_USERS env_keep = "{{ trial_users_env_keep | join(' ') }}"`,
		"Defaults>NOVA_TRIAL_USERS !env_keep",
		"{{ trial_users_login }} ALL = (NOVA_TRIAL_USERS) NOPASSWD:NOSETENV: NOVA_TRIAL_SANDBOX",
		"{{ trial_users_login }} ALL = (root) NOPASSWD:NOSETENV: NOVA_TRIAL_RESET",
	}, rules)
	for _, never := range []string{" SETENV", ":SETENV", "(ALL", ":ALL", "NOPASSWD: ALL"} {
		assert.NotContains(t, strings.Join(rules, "\n"), never)
	}
	assert.Equal(t, 1, strings.Count(text, "*"), "the one wildcard is the trailing argument")
	for _, r := range rules {
		assert.False(t, strings.HasPrefix(r, "%"), "no group is granted anything: %s", r)
	}
}

// sudo skips a file of /etc/sudoers.d whose name holds a dot or ends in ~; the rule names root's own copy, never
// <nova_shared_dir>/bin, which shared.yml refreshes from the login's files.
func TestTrialUsersDefaults(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(trialUsersRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Regexp(t, regexp.MustCompile(`^/etc/sudoers\.d/[A-Za-z0-9_-]+$`), d["trial_users_sudoers"])
	assert.Equal(t, "/opt/nova/trial/bin", d["trial_users_bin"])
	assert.Equal(t, "{{ trial_users_bin }}/nova-sandbox", d["trial_users_sandbox"])
	assert.Equal(t, "/var/lib/nova-trial", d["trial_users_root"])
	assert.Equal(t, false, d["trial_users_remove"])
	assert.Equal(t, "/usr/sbin/nologin", d["trial_users_shell"])
	assert.Equal(t, []any{}, d["trial_users_env_keep"])
	assert.Equal(t, []any{}, d["trial_users_logins"], "no login is assumed to be the fleet's")
	assert.Equal(t, "", d["trial_users_hosts"], "no machine is assumed")
	assert.Equal(t, map[string]any{}, d["nova_reserve_slots"], "no machine's slots are assumed")
	assert.Contains(t, d["trial_users_private"], "{{ nova_home }}")
	m, err := os.ReadFile(trialUsersRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(m), "nova-tools-install/tasks/shared.yml")
	assert.NotContains(t, string(m), "/nova-reserve", "the slots come from the inventory, never nova-reserve's world-writable state")
}

func TestTrialUsersRefusesBeforeItWrites(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	firstWrite := -1
	for i, task := range tasks {
		for _, m := range []string{"ansible.builtin.group", "ansible.builtin.user", "ansible.builtin.file", "ansible.builtin.template", "ansible.builtin.copy"} {
			if task[m] != nil && task["check_mode"] != false && firstWrite < 0 {
				firstWrite = i
			}
		}
	}
	require.GreaterOrEqual(t, firstWrite, 0)
	for _, name := range []string{"the login is a fleet login the run was told of", "the paths and names the run writes are its own",
		"the machine's slots are named, 1 to 1024", "the release nova-sandbox comes from is named",
		"an account that holds a name is a trial user already", "the shell is there", "no private path is open to other logins",
		"the release lists the asset", "its help lists --system-roots, which the rule pins", "the pin has an archive for the platform"} {
		i := trialUsersIndex(tasks, name)
		require.GreaterOrEqual(t, i, 0, name)
		assert.Less(t, i, firstWrite, "%q comes after a write", name)
	}
	// the pinned programs are checked once they are in place, before any account is made
	assert.Less(t, trialUsersIndex(tasks, "the programs are root's and only root's to write"), trialUsersIndex(tasks, "each trial user's group"))
}

// nova-sandbox comes from the release, checked against its SHA256SUMS, never from the login's ~/.local/bin.
func TestTrialUsersSandboxIsTheRelease(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	get := trialUsersTask(t, tasks, "the asset, checked against its digest")["ansible.builtin.get_url"].(map[string]any)
	assert.Equal(t, "sha256:{{ trial_users_sha256 }}", get["checksum"])
	cp := trialUsersTask(t, tasks, "root's nova-sandbox, the verified file")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ trial_users_dl.path }}/nova-sandbox", cp["src"])
	assert.Equal(t, "root", cp["owner"])
	assert.Equal(t, "0755", cp["mode"])
	help := trialUsersTask(t, tasks, "its help lists --system-roots, which the rule pins")["ansible.builtin.assert"].(map[string]any)
	assert.Equal(t, "'--system-roots' in trial_users_help.stdout", help["that"])
	reset := trialUsersTask(t, tasks, "root's nova-trial-reset, its root the run's")["ansible.builtin.copy"].(map[string]any)
	assert.Contains(t, reset["content"], "regex_replace('(?m)^root=/var/lib/nova-trial$'")
	b, err := os.ReadFile(trialUsersRole + "/files/nova-trial-reset")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(b), "\nroot=/var/lib/nova-trial\n"), "the line the play rewrites")
}

func TestTrialUsersAccountsAndDirectories(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	user := trialUsersTask(t, tasks, "each trial user (a system user, password locked, no shell, its own group only)")["ansible.builtin.user"].(map[string]any)
	assert.Equal(t, true, user["system"])
	assert.Equal(t, true, user["password_lock"])
	assert.Equal(t, false, user["create_home"], "no skeleton copied in")
	assert.Equal(t, "", user["groups"])
	assert.Equal(t, false, user["append"])
	assert.Equal(t, "{{ item }}", user["group"])
	assert.Equal(t, "{{ trial_users_shell }}", user["shell"])
	assert.NotContains(t, user, "password")

	// no directory both a trial user and the login write: out/ is the user's (0750, the login reads), in/ the login's
	// (0750, the user reads); no set-group-id, no group write
	plan := asText(trialUsersTask(t, tasks, "each user's home, scratch, output and input directory, planned")["ansible.builtin.set_fact"].(map[string]any)["trial_users_dir_plan"])
	for _, want := range []string{
		"[trial_users_root_norm ~ '/home/' ~ item.1, item.1, item.1, '0700', item.1]",
		"[trial_users_root_norm ~ '/slot' ~ item.0, item.1, item.1, '0700', item.1]",
		"[trial_users_root_norm ~ '/out/slot' ~ item.0, item.1, item.1, '0750', item.1]",
		"[trial_users_root_norm ~ '/in/slot' ~ item.0, trial_users_login, item.1, '0750', item.1]",
	} {
		assert.Contains(t, plan, want)
	}
	m, err := os.ReadFile(trialUsersRole + "/tasks/main.yml")
	require.NoError(t, err)
	for _, never := range []string{"2770", "0770", "0775", "0777"} {
		assert.NotContains(t, string(m), never)
	}

	sudoers := trialUsersTask(t, tasks, "the sudoers drop-in")["ansible.builtin.template"].(map[string]any)
	assert.Equal(t, "0440", sudoers["mode"])
	assert.Equal(t, "root", sudoers["owner"])
	assert.Equal(t, "/usr/sbin/visudo -c -f %s", sudoers["validate"])
	assert.Equal(t, false, trialUsersTask(t, tasks, "the sudoers drop-in passes visudo (a read, under --check too)")["check_mode"])

	// the reach check fails on any line, ERROR included, and says so loudly when it could not run
	reach := trialUsersTask(t, tasks, "no trial user reaches a private path, has sudo or another group, and every check was made")
	assert.Equal(t, "trial_users_reach.stdout_lines | map('trim') | select | list | length == 0", reach["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Contains(t, trialUsersTask(t, tasks, "the users' own reach is unverified until they exist")["ansible.builtin.debug"].(map[string]any)["msg"], "TRIAL-USERS-REACH-UNVERIFIED")
	receipt := trialUsersTask(t, tasks, "the receipt")["ansible.builtin.debug"].(map[string]any)
	assert.Contains(t, receipt["msg"], "TRIAL-USERS host={{ inventory_hostname }} slots={{ trial_users_n }}")
	assert.Contains(t, receipt["msg"], "reach={{ 'unverified' if trial_users_reach is skipped else 'ok' }}")
}

// Removal deletes the root, the programs' directory, the sudoers drop-in and the limits file: each is the play's own
// path and no other, checked first, before the machine is read (trial_users_functional_test.go runs the refusals).
func TestTrialUsersRemovalTargetsArePinned(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	first := tasks[0]
	assert.Equal(t, "the paths and names the run writes are its own", first["name"])
	that := first["ansible.builtin.assert"].(map[string]any)["that"].([]any)
	for _, want := range []string{
		"(trial_users_root | normpath) == '/var/lib/nova-trial' or (trial_users_root | normpath).startswith('/var/lib/nova-trial/')",
		"trial_users_bin == '/opt/nova/trial/bin'",
		"trial_users_sudoers == '/etc/sudoers.d/90-nova-trial-users'",
		"trial_users_limits == '/etc/security/limits.d/90-nova-trial-users.conf'",
		"trial_users_sandbox == trial_users_bin ~ '/nova-sandbox' and trial_users_reset == trial_users_bin ~ '/nova-trial-reset'",
		"trial_users_opencode == trial_users_bin ~ '/opencode'",
	} {
		assert.Contains(t, that, want)
	}
	assert.Equal(t, "{{ trial_users_root | normpath }}", trialUsersTask(t, tasks, "the login")["ansible.builtin.set_fact"].(map[string]any)["trial_users_root_norm"])
	for _, f := range []string{"main.yml", "remove.yml"} {
		b, err := os.ReadFile(trialUsersRole + "/tasks/" + f)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "{{ trial_users_root }}/", "%s: every path is the normalized root", f)
	}
}

// Removal runs only under trial_users_remove, refuses while a trial user runs anything, takes the rule away before the
// accounts, and names what the removed uids still own.
func TestTrialUsersRemovalIsBehindItsFlag(t *testing.T) {
	t.Parallel()
	main := trialUsersTasks(t, "main.yml")
	assert.Equal(t, "trial_users_remove | bool", trialUsersTask(t, main, "removal (trial_users_remove)")["when"])

	tasks := trialUsersTasks(t, "remove.yml")
	order := []string{"the trial users on the machine, and their processes (a read)", "no trial user runs anything", "the sudoers drop-in is gone",
		"root's programs are gone", "their limits are gone", "the login leaves each trial user's group", "each trial user is gone",
		"their homes, scratch, input and output directories are gone", "files the removed uids still own (a read)"}
	for i := 1; i < len(order); i++ {
		a, b := trialUsersIndex(tasks, order[i-1]), trialUsersIndex(tasks, order[i])
		require.True(t, a >= 0 && b >= 0, "%q %q", order[i-1], order[i])
		assert.Less(t, a, b, "%q before %q", order[i-1], order[i])
	}
	b, err := os.ReadFile(trialUsersRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(b), "trial_users_leftover_dirs: [/tmp, /var/tmp, /dev/shm]")
}

// Only machines -l names and trial_users_hosts lists (a -l reaching any other refuses the whole run), whose row is
// linux, not WSL, and whose login is listed.
func TestTrialUsersPlayScope(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("trial-users.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	require.Len(t, plays, 1)
	assert.Equal(t, "bench", plays[0]["hosts"])
	assert.Equal(t, true, plays[0]["any_errors_fatal"])
	tasks := tasksOf(t, plays[0])
	hosts := tasks[0]
	assert.Equal(t, true, hosts["run_once"])
	assert.Equal(t, []any{
		"ansible_limit is defined and (ansible_limit | string | length) > 0",
		"trial_users_listed | length > 0",
		"trial_users_listed | reject('match', '^[A-Za-z0-9][A-Za-z0-9._-]*$') | list | length == 0",
		"ansible_play_hosts_all | difference(trial_users_listed) | length == 0",
	}, hosts["ansible.builtin.assert"].(map[string]any)["that"])
	assert.Equal(t, "end_host", tasks[1]["ansible.builtin.meta"])
	assert.Equal(t, "(nova_os | default('linux')) != 'linux'", tasks[1]["when"])
	assert.NotContains(t, string(b), "nova_trial_bench", "the opt-in is the run's list, not a host variable")
	m, err := os.ReadFile(trialUsersRole + "/tasks/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(m), "'microsoft' in (ansible_facts['kernel'] | lower)", "WSL is skipped: its interop gives any login root")
	assert.Contains(t, string(m), "- trial_users_login in trial_users_logins")
}

// The download is staged in root's own 0700 directory, verified there, installed from there, and the installed file is
// hashed again; each trial user gets hard limits.
func TestTrialUsersStagingAndLimits(t *testing.T) {
	t.Parallel()
	tasks := trialUsersTasks(t, "main.yml")
	block := trialUsersTask(t, tasks, "the verified nova-sandbox")
	assert.Equal(t, true, block["become"], "the staging directory is root's")
	assert.NotNil(t, trialUsersTask(t, tasks, "root's directory for the download (0700; a read's scratch)")["ansible.builtin.tempfile"])
	rehash := trialUsersTask(t, tasks, "the installed file is the release's")["ansible.builtin.assert"].(map[string]any)
	assert.Contains(t, rehash["that"], "(trial_users_installed.stat.checksum | default('')) == trial_users_sha256")
	assert.Less(t, trialUsersIndex(tasks, "root's nova-sandbox, the verified file"), trialUsersIndex(tasks, "the installed file, hashed again"))

	b, err := os.ReadFile(trialUsersRole + "/templates/limits.j2")
	require.NoError(t, err)
	for _, want := range []string{"{{ u }} hard nproc {{ trial_users_nproc }}", "{{ u }} hard fsize {{ trial_users_fsize_kib }}", "{{ u }} hard nofile {{ trial_users_nofile }}"} {
		assert.Contains(t, string(b), want)
	}
	d, err := os.ReadFile(trialUsersRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(d), "trial_users_nproc: 512\n")
	r, err := os.ReadFile(trialUsersRole + "/files/nova-trial-reset")
	require.NoError(t, err)
	assert.Contains(t, string(r), "  killall\n  cont_parents \"$s\"\n", "each pass kills, then continues a stopped parent")
	assert.Contains(t, string(r), `setpriv --reuid="$uid" --regid="$gid" --clear-groups -- kill -s KILL -- -1`,
		"the kill is one kill(-1) as the user, which no fork races (a fork bomb is held at trial_users_nproc anyway)")
}

// Every script the role runs is one of files/, run under /bin/sh, and every one of files/ has a functional test.
func TestTrialUsersScriptsAreFiles(t *testing.T) {
	t.Parallel()
	used := map[string]bool{}
	for _, f := range []string{"main.yml", "remove.yml"} {
		for _, task := range trialUsersTasks(t, f) {
			assert.Nil(t, task["ansible.builtin.shell"], "%s: %v runs inline shell; put it in files/ with a test", f, task["name"])
			if s, ok := task["ansible.builtin.script"].(map[string]any); ok {
				assert.Equal(t, "/bin/sh", s["executable"])
				used[strings.Fields(asText(s["cmd"]))[0]] = true
			}
		}
	}
	entries, err := os.ReadDir(trialUsersRole + "/files")
	require.NoError(t, err)
	tests, err := os.ReadFile("trial_users_scripts_functional_test.go")
	require.NoError(t, err)
	for _, e := range entries {
		if e.Name() != "nova-trial-reset" {
			assert.True(t, used[e.Name()], "%s is not run by the role", e.Name())
		}
		assert.Contains(t, string(tests), `"`+e.Name()+`"`, "%s has no functional test", e.Name())
	}
}

// A trial user cannot enter the login's home, so the trial's harness is root's copy of the opencode the opencode role
// pins: read from that role's defaults (one pin, never a second copy of the digests), fetched at its digest into root's
// own 0700 directory, installed as opencode.bin with the role's wrapper beside it, hashed again, and held to the same
// root-owned rule as nova-sandbox. The login's ~/.local/bin copy is never the source.
func TestTrialUsersOpencodeIsThePin(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(trialUsersRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, "{{ trial_users_bin }}/opencode", d["trial_users_opencode"])
	for _, never := range []string{"nova_opencode_version", "nova_opencode_sha256", "nova_opencode_assets"} {
		assert.NotContains(t, d, never, "the pin is roles/opencode's alone")
	}

	tasks := trialUsersTasks(t, "main.yml")
	pin := trialUsersTask(t, tasks, "the pinned opencode (roles/opencode/defaults/main.yml)")["ansible.builtin.include_vars"].(map[string]any)
	assert.Equal(t, "{{ role_path }}/../opencode/defaults/main.yml", pin["file"])
	assert.NotContains(t, pin, "name", "the pin's names as the opencode role has them")
	assert.Less(t, trialUsersIndex(tasks, "the pinned opencode (roles/opencode/defaults/main.yml)"), trialUsersIndex(tasks, "the pin has an archive for the platform"))

	block := trialUsersTask(t, tasks, "the verified opencode")
	assert.Equal(t, true, block["become"], "the staging directory is root's")
	assert.NotNil(t, trialUsersTask(t, tasks, "root's directory for the opencode download (0700; a read's scratch)")["ansible.builtin.tempfile"])
	get := trialUsersTask(t, tasks, "the opencode archive, checked against the pin's digest")["ansible.builtin.get_url"].(map[string]any)
	assert.Equal(t, "sha256:{{ nova_opencode_sha256[trial_users_opencode_platform] }}", get["checksum"])
	assert.Equal(t, "{{ nova_opencode_release_url }}/{{ trial_users_opencode_archive }}", get["url"])
	assert.True(t, strings.HasPrefix(asText(get["dest"]), "{{ trial_users_oc_dl.path }}/"))

	bin := trialUsersTask(t, tasks, "root's opencode.bin, the verified binary")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ trial_users_oc_dl.path }}/opencode", bin["src"])
	assert.Equal(t, "{{ trial_users_opencode }}.bin", bin["dest"])
	wrap := trialUsersTask(t, tasks, "root's opencode, the wrapper")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "{{ trial_users_opencode }}", wrap["dest"])
	for _, cp := range []map[string]any{bin, wrap} {
		assert.Equal(t, "root", cp["owner"])
		assert.Equal(t, "root", cp["group"])
		assert.Equal(t, "0755", cp["mode"])
	}

	// the wrapper sets the environment and execs the binary exactly as the login's does
	var role []map[string]any
	rb, err := os.ReadFile("roles/opencode/tasks/main.yml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(rb, &role))
	theirs := asText(flattenTasks(t, role)[taskIndex(flattenTasks(t, role), "the wrapper")]["ansible.builtin.copy"].(map[string]any)["content"])
	ours := asText(wrap["content"])
	keep := func(text string) []string {
		var out []string
		for _, l := range strings.Split(text, "\n") {
			if l != "" && !strings.HasPrefix(l, "# ") {
				out = append(out, l)
			}
		}
		return out
	}
	assert.Equal(t, keep(theirs), keep(ours))

	rehash := trialUsersTask(t, tasks, "the installed opencode.bin is the pin's")["ansible.builtin.assert"].(map[string]any)
	assert.Contains(t, rehash["that"], "(trial_users_oc_installed.stat.checksum | default('')) == trial_users_oc_unpacked.stat.checksum")
	assert.Less(t, trialUsersIndex(tasks, "root's opencode.bin, the verified binary"), trialUsersIndex(tasks, "the installed opencode.bin, hashed again"))
	assert.Less(t, trialUsersIndex(tasks, "the unpacked binary, hashed"), trialUsersIndex(tasks, "root's opencode.bin, the verified binary"))
	ver := trialUsersTask(t, tasks, "what root's opencode answers (a read, as the login)")
	assert.Nil(t, ver["become"], "root never runs opencode")
	assert.Equal(t, []any{"{{ trial_users_opencode }}", "--version"}, ver["ansible.builtin.command"].(map[string]any)["argv"])

	pinned := trialUsersTask(t, tasks, "the programs and the directories above them (a read)")
	assert.Equal(t, []any{"{{ trial_users_sandbox }}", "{{ trial_users_reset }}", "{{ trial_users_opencode }}", "{{ trial_users_opencode }}.bin"}, pinned["loop"])
	assert.Less(t, trialUsersIndex(tasks, "root's opencode, the wrapper"), trialUsersIndex(tasks, "the programs and the directories above them (a read)"))

	from, to := trialUsersIndex(tasks, "the pinned opencode (roles/opencode/defaults/main.yml)"), trialUsersIndex(tasks, "the programs and the directories above them (a read)")
	for _, task := range tasks[from:to] {
		text, err := yaml.Marshal(task)
		require.NoError(t, err)
		for _, never := range []string{"nova_opencode_bin_dir", "nova_bin_dir", "nova_home", "nova_opencode_cache_dir"} {
			assert.NotContains(t, string(text), never, "%v: the trial's opencode never comes from the login's copy", task["name"])
		}
	}
	receipt := trialUsersTask(t, tasks, "the receipt")["ansible.builtin.debug"].(map[string]any)
	assert.Contains(t, receipt["msg"], "path={{ trial_users_opencode }}")
}
