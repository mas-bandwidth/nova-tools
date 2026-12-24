package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const forgejoRole = "roles/forgejo-runner"

func TestForgejoRunnerInstall(t *testing.T) {
	t.Parallel()
	const tasks = forgejoRole + "/tasks/install.yml"
	const config = forgejoRole + "/tasks/config.yml"
	const binaryTasks = forgejoRole + "/tasks/binary.yml"
	metadata := roleTask(t, config, "Check enrollment")["ansible.builtin.stat"].(map[string]any)
	for _, k := range []string{"follow", "get_checksum", "get_mime", "get_attributes"} {
		assert.Equal(t, false, metadata[k], k)
	}
	binary := roleTask(t, binaryTasks, "Install the verified")["ansible.builtin.get_url"].(map[string]any)
	assert.Equal(t, "sha256:{{ forgejo_runner_sha256 }}", binary["checksum"])
	assert.Equal(t, "root", binary["owner"])
	assert.Equal(t, false, binary["use_netrc"])
	unit := roleTask(t, tasks, "Enable and start")
	service := unit["ansible.builtin.systemd_service"].(map[string]any)
	assert.Equal(t, "started", service["state"], "reapplying must not restart an active job")
	assert.Equal(t, true, service["enabled"])
	assert.Equal(t, "not forgejo_runner_hold and (not ansible_check_mode or not fj_service.changed)", unit["when"], "a held runner is never enabled or started")
	// the enrolled configuration holds the registration's token: read and written, never logged
	for _, name := range []string{"Read the enrolled", "The cache settings", "The cache section wanted", "Set the cache server"} {
		assert.Equal(t, true, roleTask(t, config, name)["no_log"], name)
	}
	shape := roleTask(t, config, "Require a configuration")["ansible.builtin.assert"].(map[string]any)["that"]
	assert.Equal(t, []any{"fj_config_doc is mapping",
		"'cache' not in fj_config_doc or fj_config_doc.cache is none or fj_config_doc.cache is mapping",
		"'runner' not in fj_config_doc or fj_config_doc.runner is none or fj_config_doc.runner is mapping"}, shape)
	wanted := roleTask(t, config, "The cache section wanted")["ansible.builtin.set_fact"].(map[string]any)
	assert.NotContains(t, wanted["fj_cache_now"], "default({}, true)")
	assert.NotContains(t, wanted["fj_cache_want"], "default({}, true)")
	assert.Contains(t, wanted["fj_runner_want"], "product([':host'])", "every label runs on the host executor")
	restart := roleTask(t, tasks, "Restart the runner")
	assert.Equal(t, "not forgejo_runner_hold and not ansible_check_mode and (fj_pending.stat.exists or (fj_started is not changed and (fj_config_file is changed or fj_service is changed or fj_dropin | default({}) is changed)))", restart["when"])
	// a restart lost to a busy runner or to the run's end stays owed: recorded before any later step can fail, and
	// cleared only by a restart done (or a start this run made); TestFunctionalForgejoRunnerRestartOwed runs it
	assert.Equal(t, "not ansible_check_mode and fj_config_file is changed", roleTask(t, tasks, "Record the restart a changed configuration owes")["when"])
	assert.Equal(t, "not ansible_check_mode and fj_service is changed", roleTask(t, tasks, "Record the restart a changed unit owes")["when"])
	assert.Equal(t, "not ansible_check_mode and fj_dropin | default({}) is changed", roleTask(t, tasks, "Record the restart a removed drop-in owes")["when"])
	// recorded at once after each write, before the next step can fail
	for _, w := range [][2]string{{"The enrolled configuration", "Record the restart a changed configuration owes"},
		{"Install the isolated service", "Record the restart a changed unit owes"}, {"Remove the kit's drop-in", "Record the restart a removed drop-in owes"}} {
		all := roleFileTasks(t, tasks)
		assert.Equal(t, taskIndex(all, w[0])+1, taskIndex(all, w[1]), w[1])
	}
	assert.Contains(t, restart["ansible.builtin.shell"], "systemctl restart \"$unit\"\nrm -f \"$FJ_PENDING\"\n", "cleared only after the restart")
	assert.Contains(t, restart["ansible.builtin.shell"], "cgroup.procs", "a runner running a job is never restarted")
	// a local build from the control node is checked by digest before the copy, and again on the machine after it
	src := roleTask(t, binaryTasks, "Check the control node")
	assert.Equal(t, "localhost", src["delegate_to"])
	assert.Equal(t, "sha256", src["ansible.builtin.stat"].(map[string]any)["checksum_algorithm"])
	assert.Contains(t, asText(roleTask(t, binaryTasks, "Inspect the locally")["when"]), "forgejo_runner_binary_src != ''")
}

// TestForgejoRunnerDarwin: on a Mac the runner is one LaunchDaemon run as its own hidden login, never as the person
// whose Mac it is: no admin group, no password, no shell, a home of its own; its configuration is a 0400 copy the login
// owns. A restart waits for no job, found by the daemon's children (pgrep -P), and signals nothing but launchd's job.
func TestForgejoRunnerDarwin(t *testing.T) {
	t.Parallel()
	const darwin = forgejoRole + "/tasks/darwin.yml"
	main := roleTask(t, forgejoRole+"/tasks/main.yml", "Install and start one instance on a Mac")
	assert.Equal(t, "ansible_facts['system'] == 'Darwin'", main["when"])
	assert.Equal(t, "darwin.yml", main["ansible.builtin.include_tasks"])
	login := roleTask(t, darwin, "The runner login")
	script := asText(login["ansible.builtin.shell"])
	for _, want := range []string{"IsHidden 1", "UserShell /usr/bin/false", "Password '*'", "AuthenticationAuthority",
		"for g in admin staff com.apple.access_ssh nexus-ai", "CLASH uid", "mkdir -m 0700"} {
		assert.Contains(t, script, want)
	}
	assert.Equal(t, false, login["check_mode"], "check mode runs it with DRY=1, which writes nothing")
	assert.Contains(t, asText(login["environment"].(map[string]any)["DRY"]), "ansible_check_mode")
	copied := roleTask(t, darwin, "The login's own copy")
	assert.Equal(t, true, copied["no_log"])
	args := copied["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "0400", args["mode"])
	assert.Equal(t, "{{ fj_unit }}", args["owner"])
	plist := roleTask(t, darwin, "Install the LaunchDaemon")["ansible.builtin.template"].(map[string]any)
	assert.Equal(t, "plutil -lint %s", plist["validate"])
	restart := asText(roleTask(t, darwin, "Restart the runner")["ansible.builtin.shell"])
	assert.Contains(t, restart, `pgrep -P "$pid"`)
	for _, never := range []string{"pkill", "killall", "kill "} {
		assert.NotContains(t, restart, never)
	}
	tmpl, err := os.ReadFile(forgejoRole + "/templates/runner.plist.j2")
	require.NoError(t, err)
	for _, want := range []string{"<key>UserName</key>\n\t<string>{{ fj_unit }}</string>", "<key>InitGroups</key>\n\t<false/>",
		"<string>{{ forgejo_runner_darwin_path }}</string>", "<key>Nice</key>", "/Users/{{ fj_unit }}/runner.yml"} {
		assert.Contains(t, string(tmpl), want)
	}
	assert.NotContains(t, strings.ToLower(string(tmpl)), "/users/glenn")
}

// TestForgejoRunnerToolchains: a Mac runner's pinned toolchains (virtualgo's Slang) go under its own login's home,
// installed by that login (sudo -u, never root writing where jobs write), the archive's SHA-256 checked before it is
// unpacked and moved into place only whole; never on Linux; a destination is a relative path under the home.
func TestForgejoRunnerToolchains(t *testing.T) {
	t.Parallel()
	const tasks = forgejoRole + "/tasks/toolchains.yml"
	inst := roleTask(t, tasks, "Install the pinned toolchains")
	script := asText(inst["ansible.builtin.shell"])
	for _, want := range []string{`sudo -n -u "$FJ_LOGIN" -H`, `shasum -a 256 "$f.part"`, `[ "$got" != "$FJ_SHA" ]`,
		`mktemp -d "$parent/.stage.XXXXXX"`, `mv "$stage" "$dest"`, `--proto "=$FJ_PROTO"`, "MISMATCH", `if [ "$DRY" = 1 ]`} {
		assert.Contains(t, script, want)
	}
	// the digest is checked before tar runs
	assert.Less(t, strings.Index(script, "MISMATCH"), strings.Index(script, "tar -xf"))
	for _, never := range []string{"/usr/local", "/opt/homebrew", "brew ", "pkill", "killall"} {
		assert.NotContains(t, script, never)
	}
	env := inst["environment"].(map[string]any)
	assert.Equal(t, "https", env["FJ_PROTO"])
	assert.Equal(t, false, inst["check_mode"], "check mode runs it with DRY=1, which writes nothing")
	inc := roleTask(t, forgejoRole+"/tasks/darwin.yml", "The pinned toolchains")
	assert.Equal(t, "toolchains.yml", inc["ansible.builtin.include_tasks"])
	linux := roleTask(t, forgejoRole+"/tasks/main.yml", "Refuse toolchains on Linux")
	assert.Equal(t, "ansible_facts['system'] == 'Linux'", linux["when"])
	shape := roleTask(t, forgejoRole+"/tasks/main.yml", "Accept only pinned toolchains")["ansible.builtin.assert"].(map[string]any)["that"]
	text := strings.Join(func() []string {
		var out []string
		for _, s := range shape.([]any) {
			out = append(out, asText(s))
		}
		return out
	}(), "\n")
	for _, want := range []string{"item.url is match('^https://", "item.sha256 is match('^[0-9a-f]{64}", "item.dest is match('^[A-Za-z0-9]"} {
		assert.Contains(t, text, want)
	}
}

// TestForgejoRunnerJobMemory: each job in a memory cgroup of its own. The shim writes the job's limit in every try,
// before it moves in, sweeps only by rmdir (which the kernel refuses for a cgroup with a process), and never kills.
// The unit is delegated with the runner in its own leaf and never has a finite MemoryHigh; the kit's drop-in is folded
// into the play's unit and removed; a unit change restarts the runner only when it runs no job.
func TestForgejoRunnerJobMemory(t *testing.T) {
	t.Parallel()
	shim, err := os.ReadFile(forgejoRole + "/files/forgejo-job-shim.py")
	require.NoError(t, err)
	s := string(shim)
	// never a shell: a shell drops the action inputs' hyphenated environment names (INPUT_JAVA-VERSION) when it execs
	assert.True(t, strings.HasPrefix(s, "#!/usr/bin/python3 -IS\n"), "an absolute interpreter, isolated from the job's PYTHON* variables")
	assert.Contains(t, s, "os.execv(real, [name] + sys.argv[1:])", "the environment passed as it came")
	loop := s[strings.Index(s, "for _ in range(5):"):]
	assert.Less(t, strings.Index(loop, "memory.max"), strings.Index(loop, "cgroup.procs"), "the limit before the move, in every try")
	assert.Contains(t, s, "os.rmdir(root")
	assert.Contains(t, s, `if not cg.endswith("/runner"):`)
	for _, never := range []string{"rmtree", "os.kill", "memory.high", "subprocess", "os.system", "shutil"} {
		assert.NotContains(t, s, never)
	}
	jobs := forgejoRole + "/tasks/jobs.yml"
	copied := roleTask(t, jobs, "The job shim")["ansible.builtin.copy"].(map[string]any)
	assert.Equal(t, "/usr/local/lib/nova-forgejo-jobs/shim", copied["dest"])
	assert.Equal(t, "forgejo-job-shim.py", copied["src"])
	assert.Equal(t, "0755", copied["mode"])
	assert.Equal(t, "root", copied["owner"])
	link := roleTask(t, jobs, "A link to the shim")["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "../shim", link["src"])
	mem, err := os.ReadFile(forgejoRole + "/templates/runner-memory.j2")
	require.NoError(t, err)
	for _, want := range []string{"Delegate=yes\n", "DelegateSubgroup=runner\n", "MemoryHigh=infinity\n", "MemorySwapMax=0\n", "OOMPolicy=continue\n"} {
		assert.Contains(t, string(mem), want)
	}
	assert.Equal(t, 1, strings.Count(string(mem), "MemoryHigh="))
	for _, tmpl := range []string{"runner.service.j2", "runner-kit.service.j2"} {
		b, err := os.ReadFile(forgejoRole + "/templates/" + tmpl)
		require.NoError(t, err)
		assert.Contains(t, string(b), "{% include 'runner-memory.j2' %}", tmpl)
		assert.Contains(t, string(b), "/usr/local/lib/nova-forgejo-jobs/bin:", tmpl)
	}
	// the play's own unit takes a CPU and IO weight, unset by default, as the kit's unit does
	own, err := os.ReadFile(forgejoRole + "/templates/runner.service.j2")
	require.NoError(t, err)
	assert.Contains(t, string(own), "{% if forgejo_runner_cpu_weight %}\nCPUWeight={{ forgejo_runner_cpu_weight }}\n{% endif %}")
	assert.Contains(t, string(own), "{% if forgejo_runner_io_weight %}\nIOWeight={{ forgejo_runner_io_weight }}\n{% endif %}")
	defs, err := os.ReadFile(forgejoRole + "/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(defs), "\nforgejo_runner_cpu_weight: 0\nforgejo_runner_io_weight: 0\n")
	install := forgejoRole + "/tasks/install.yml"
	dropin := roleTask(t, install, "Remove the kit's drop-in")
	assert.Equal(t, "forgejo_runner_kit", dropin["when"])
	assert.Equal(t, "/etc/systemd/system/{{ fj_unit }}.service.d/50-l3.conf", dropin["ansible.builtin.file"].(map[string]any)["path"])
	assert.Equal(t, "forgejo_runner_job_memory_mib > 0", roleTask(t, install, "Each job's own memory cgroup")["when"])
	kit := forgejoRole + "/tasks/kit.yml"
	files := roleTask(t, kit, "Inspect the kit's home")
	assert.Equal(t, []any{"/home/{{ fj_login }}", "/etc/forgejo-runner-{{ forgejo_runner_instance }}/token",
		"/etc/systemd/system/{{ fj_unit }}-net.service"}, files["loop"])
}

// TestForgejoRunnerMirrors: the runner's local mirrors are refreshed as its own login (never root writing where jobs
// read), with the read token the administrator provisioned (refused when missing or readable by others), never pruned,
// and named to the jobs only once synced.
func TestForgejoRunnerMirrors(t *testing.T) {
	t.Parallel()
	const tasks = forgejoRole + "/tasks/mirrors.yml"
	refresh, err := os.ReadFile(forgejoRole + "/files/forgejo-mirror-refresh.sh")
	require.NoError(t, err)
	r := string(refresh)
	assert.Contains(t, r, `touch "$d/synced"`)
	assert.Contains(t, r, "GIT_CONFIG_NOSYSTEM=1")
	for _, never := range []string{"--prune", "gc --prune", "rm -r"} {
		assert.NotContains(t, r, never)
	}
	token := roleTask(t, tasks, "Require the administrator-provisioned read token")["ansible.builtin.assert"].(map[string]any)["that"]
	var lines []string
	for _, l := range token.([]any) {
		lines = append(lines, asText(l))
	}
	assert.Contains(t, strings.Join(lines, "\n"), "fj_mirror_token_stat.stat.mode in ['0440', '0640']")
	alt := asText(roleTask(t, tasks, "The jobs' alternates")["ansible.builtin.set_fact"].(map[string]any)["fj_alternates"])
	assert.Contains(t, alt, "selectattr('stat.exists')", "only synced mirrors are named to the jobs")
	unit, err := os.ReadFile(forgejoRole + "/templates/runner-mirror.service.j2")
	require.NoError(t, err)
	for _, want := range []string{"User={{ fj_run_user }}", "ProtectSystem=strict", "ReadWritePaths={{ fj_mirror_dir }}", "NoNewPrivileges=yes"} {
		assert.Contains(t, string(unit), want+"\n")
	}
	assert.Equal(t, "forgejo_runner_mirrors | length > 0", roleTask(t, forgejoRole+"/tasks/install.yml", "Local git mirrors")["when"])
}

// TestForgejoRunnerFenceAndGuardLoadWithoutARestart: a kit runner's fence and the machine's shared ccache guard are
// loaded with nft -f, which swaps one table in a transaction. Restarting the kit's -net unit restarts the runner
// (Requires=) and ends its jobs, so neither task file restarts or stops a unit; the guard's unit has no ExecStop (a stop
// would open the store to every login) and is included on every Linux run, whatever the runner's own setting.
// TestFunctionalForgejoRunnerCcacheGuard runs the files in a kernel.
func TestForgejoRunnerFenceAndGuardLoadWithoutARestart(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "/usr/sbin/nft -f {{ fj_fence | quote }}", roleTask(t, forgejoRole+"/tasks/kit.yml", "Load the fence")["ansible.builtin.command"])
	assert.Equal(t, "/usr/sbin/nft -f {{ forgejo_runner_ccache_guard_file | quote }}",
		roleTask(t, forgejoRole+"/tasks/ccache-guard.yml", "Load the guard")["ansible.builtin.command"])
	for _, file := range []string{forgejoRole + "/tasks/kit.yml", forgejoRole + "/tasks/ccache-guard.yml"} {
		for _, task := range roleFileTasks(t, file) {
			b, err := yaml.Marshal(task)
			require.NoError(t, err)
			text := string(b)
			assert.NotContains(t, text, "systemctl", "%s: %s", file, task["name"])
			assert.NotContains(t, text, "restarted", "%s: %s", file, task["name"])
			for _, never := range []string{"stopped", "reloaded", "notify", "flush"} {
				assert.NotContains(t, text, never, "%s: %s", file, task["name"])
			}
		}
	}
	for file, name := range map[string]string{"kit.yml": "The kit login's network fence", "ccache-guard.yml": "The guard's table"} {
		tpl := roleTask(t, forgejoRole+"/tasks/"+file, name)["ansible.builtin.template"].(map[string]any)
		assert.Equal(t, "/usr/sbin/nft -c -f %s", tpl["validate"], "a file nft cannot load is never written")
	}
	unit, err := os.ReadFile(forgejoRole + "/templates/ccache-guard.service.j2")
	require.NoError(t, err)
	assert.NotContains(t, string(unit), "\nExecStop=")
	assert.Contains(t, string(unit), "\nPartOf=nftables.service\n", "a restart of nftables.service, which flushes the ruleset, loads it again")
	include := roleTask(t, forgejoRole+"/tasks/install.yml", "The machine's guard on the shared ccache store")
	assert.Equal(t, "ccache-guard.yml", include["ansible.builtin.include_tasks"])
	assert.Nil(t, include["when"], "every Linux run keeps the guard")
	// every accept before the first reject: the tailnet's IPv6 addresses are inside fc00::/7
	fence, err := os.ReadFile(forgejoRole + "/templates/runner-fence.nft.j2")
	require.NoError(t, err)
	lastAccept, firstReject := strings.LastIndex(string(fence), " accept\n"), strings.Index(string(fence), " reject\n")
	assert.Less(t, lastAccept, firstReject)
}
