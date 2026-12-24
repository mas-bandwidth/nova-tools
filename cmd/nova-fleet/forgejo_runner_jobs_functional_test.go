//go:build functional && fleetplay

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// forgejoPlay writes a one-host local play of the given tasks and returns a runner for it: extra is -e values, or --check.
func forgejoPlay(t *testing.T, dir string, vars map[string]any, tasks []map[string]any) func(ok bool, extra ...string) string {
	t.Helper()
	b, err := yaml.Marshal([]map[string]any{{"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars, "tasks": tasks}})
	require.NoError(t, err)
	file := filepath.Join(dir, "play.yml")
	require.NoError(t, os.WriteFile(file, b, 0o600))
	return func(ok bool, extra ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		args := []string{"-i", "one,"}
		for _, v := range extra {
			if v == "--check" {
				args = append(args, v)
			} else {
				args = append(args, "-e", v)
			}
		}
		cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, file)...)
		cmd.Env = append(os.Environ(), "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_NOCOLOR=1")
		out, err := cmd.CombinedOutput()
		if ok {
			require.NoError(t, err, string(out))
		} else {
			require.Error(t, err, string(out))
		}
		return string(out)
	}
}

func forgejoDefaults(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(forgejoRole + "/defaults/main.yml")
	require.NoError(t, err)
	vars := map[string]any{}
	require.NoError(t, yaml.Unmarshal(b, &vars))
	return vars
}

// TestFunctionalForgejoRunnerMemory: the unit's MemoryMax is its percent of the machine, the capacity the jobs whose
// limits fit beside the runner's share, and a capacity past that, or a machine with no room for one job, is refused.
func TestFunctionalForgejoRunnerMemory(t *testing.T) {
	t.Parallel()
	const memory = forgejoRole + "/tasks/memory.yml"
	vars := forgejoDefaults(t)
	vars["fj_unit"] = "forgejo-runner-rgd"
	vars["fj_meminfo"] = map[string]any{"stdout": "{{ test_mib }}"}
	vars["test_mib"] = "31322" // amd-2 and amd-3: MemTotal 32074416 kB
	vars["fj_nproc"] = map[string]any{"stdout": "16"}
	var tasks []map[string]any
	for _, name := range []string{"The unit's memory", "The runner's threads", "The threads' fit", "Require room", "The capacity", "Report the memory"} {
		tasks = append(tasks, roleTask(t, memory, name))
	}
	run := forgejoPlay(t, t.TempDir(), vars, tasks)
	// 31322 MiB * 65% = 20359; less 1024 for the runner = 19335; / 6144 = 3 jobs
	out := run(true)
	require.Contains(t, out, "machine=31322M unit MemoryMax=20359M MemoryHigh=infinity swap=0 job=6144M fits=3")
	require.Contains(t, out, "capacity=3")
	require.Contains(t, run(true, `{"forgejo_runner_capacity":2}`), "capacity=2")
	// the threads: the kit unit's AllowedCPUs (4-7,12-15: 8) at 4 a job fit 2, fewer than memory's 3; the machine's 16 fit 4
	kit := `{"forgejo_runner_kit":true,"forgejo_runner_kit_allowed_cpus":"4-7,12-15","forgejo_runner_threads_per_job":4}`
	out = run(true, kit)
	require.Contains(t, out, "threads=8 per-job=4 cpu-fits=2")
	require.Contains(t, out, "capacity=2")
	require.Contains(t, run(false, kit, `{"forgejo_runner_capacity":3}`), "8 threads fit 2 jobs of 4")
	out = run(true, `{"forgejo_runner_threads_per_job":4}`)
	require.Contains(t, out, "threads=16 per-job=4 cpu-fits=4")
	require.Contains(t, out, "capacity=3", "memory's 3 is the smaller")
	require.Contains(t, run(true, `{"forgejo_runner_job_memory_mib":0}`, `{"forgejo_runner_threads_per_job":8}`), "capacity=2")
	require.Contains(t, run(false, `{"forgejo_runner_capacity":4}`), "fits 3 jobs of 6144 MiB;  not forgejo_runner_capacity 4")
	require.Contains(t, run(false, "test_mib=4000"), "fits 0 jobs")
	require.Contains(t, run(true, `{"forgejo_runner_job_memory_mib":0}`, `{"forgejo_runner_capacity":4}`), "no job memory")
	read := roleTask(t, memory, "Read the machine's memory")
	require.Equal(t, false, read["check_mode"], "a check reads the memory too: it changes nothing")
	require.Equal(t, false, read["changed_when"])
}

// TestFunctionalForgejoRunnerKit: the layer-2b kit's runner, adopted. The play writes its whole unit: the kit's login,
// home, token credential and fence kept, the executable and per-commit limit from the kit's drop-in folded in, and each
// job in its own memory cgroup. Its configuration is the runner's own to read (root, group the login, 0640); any other
// group or mode is refused, and so is a kit runner with no pinned local executable.
func TestFunctionalForgejoRunnerKit(t *testing.T) {
	t.Parallel()
	const main = forgejoRole + "/tasks/main.yml"
	const install = forgejoRole + "/tasks/install.yml"
	const config = forgejoRole + "/tasks/config.yml"
	dir := t.TempDir()
	src, err := filepath.Abs(forgejoRole + "/templates/runner-kit.service.j2")
	require.NoError(t, err)
	dest := filepath.Join(dir, "unit")
	render := roleTask(t, install, "Install the isolated")
	delete(render, "become")
	args := render["ansible.builtin.template"].(map[string]any)
	args["src"], args["dest"] = src, dest
	delete(args, "owner")
	delete(args, "group")
	vars := roleTask(t, main, "Install and start one instance")["vars"].(map[string]any)
	for k, v := range forgejoDefaults(t) {
		vars[k] = v
	}
	sha := strings.Repeat("a", 64)
	vars["forgejo_runner_instance"] = "rgd"
	vars["forgejo_runner_sha256"] = sha
	vars["fj_unit_memory_mib"] = 20359
	vars["fj_alternates"] = "/home/fjrunner-rgd/mirror/virtualgo.git/objects:/home/fjrunner-rgd/mirror/fixed3d.git/objects"
	vars["fj_enrollment"] = map[string]any{"stat": map[string]any{
		"exists": true, "isreg": true, "uid": 0, "mode": "{{ test_mode }}", "gr_name": "{{ test_group }}", "size": 1,
	}}
	vars["test_mode"], vars["test_group"] = "0640", "fjrunner-rgd"
	run := forgejoPlay(t, dir, vars, []map[string]any{roleTask(t, main, "Select a single"), roleTask(t, config, "Require an administrator"), render})
	const kit = `{"forgejo_runner_kit":true,"forgejo_runner_preinstalled":true,"forgejo_runner_version":"13.3.0+nova.7",` +
		`"forgejo_runner_per_commit_seconds":120,"forgejo_runner_kit_executable":"/opt/forgejo-runner/bin/forgejo-runner-13.3.0-nova.7-linux-amd64",` +
		`"forgejo_runner_kit_description":"forgejo-runner amd-2-rgd (robothub, robotgamedevelopers)","forgejo_runner_kit_allowed_cpus":"4-7,12-15",` +
		`"forgejo_runner_kit_cpu_weight":10000,"forgejo_runner_kit_io_weight":1000,` +
		`"forgejo_runner_kit_env":{"CCACHE_DIR":"/home/fjrunner-rgd/.cache/framework-ccache","CCACHE_MAXSIZE":"20G"}}`
	run(true, kit)
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	unit := string(b)
	for _, line := range []string{
		"Description=forgejo-runner amd-2-rgd (robothub, robotgamedevelopers)",
		"After=network-online.target forgejo-runner-rgd-net.service", "Requires=forgejo-runner-rgd-net.service",
		"User=fjrunner-rgd", "Group=fjrunner-rgd", "WorkingDirectory=/home/fjrunner-rgd",
		"ExecStart=/opt/forgejo-runner/bin/forgejo-runner-13.3.0-nova.7-linux-amd64 daemon --config /etc/forgejo-runner-rgd/config.yml",
		"LoadCredential=runner-token:/etc/forgejo-runner-rgd/token",
		"Environment=PATH=/usr/local/lib/nova-forgejo-jobs/bin:/opt/nova/sdk/bin:/opt/nova/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"Environment=FORGEJO_RUNNER_PER_COMMIT_LIMIT=120s", "Environment=CCACHE_DIR=/home/fjrunner-rgd/.cache/framework-ccache",
		"Environment=CCACHE_MAXSIZE=20G", "ProtectSystem=strict", "ProtectHome=tmpfs", "BindPaths=/home/fjrunner-rgd",
		"ReadWritePaths=/home/fjrunner-rgd", "PrivateTmp=yes", "NoNewPrivileges=yes", "AllowedCPUs=4-7,12-15",
		"CPUWeight=10000", "IOWeight=1000", "Delegate=yes", "DelegateSubgroup=runner", "MemoryHigh=infinity",
		"MemoryMax=20359M", "MemorySwapMax=0", "OOMPolicy=continue", "Environment=NOVA_FORGEJO_JOB_MEMORY_MAX=6442450944",
		"KillMode=mixed", "TimeoutStopSec=5min", "Restart=always",
		"Environment=GIT_ALTERNATE_OBJECT_DIRECTORIES=/home/fjrunner-rgd/mirror/virtualgo.git/objects:/home/fjrunner-rgd/mirror/fixed3d.git/objects",
	} {
		require.Contains(t, unit, line+"\n")
	}
	require.Equal(t, 1, strings.Count(unit, "MemoryHigh="), "one MemoryHigh, infinity")
	require.Contains(t, run(false, kit, "test_group=root"), "group fjrunner-rgd, 0640")
	require.Contains(t, run(false, kit, "test_mode=0644"), "private root-owned file")
	run(true, kit, "test_mode=0600", "test_group=root")
	for _, bad := range []string{
		`{"forgejo_runner_kit":true,"forgejo_runner_kit_executable":"/opt/x","forgejo_runner_version":"13.3.0"}`,
		`{"forgejo_runner_kit":true,"forgejo_runner_preinstalled":true,"forgejo_runner_kit_executable":"bin/x"}`,
		`{"forgejo_runner_kit":true,"forgejo_runner_preinstalled":true,"forgejo_runner_kit_executable":"/opt/x","forgejo_runner_kit_env":{"PATH":"/x"}}`,
		`{"forgejo_runner_kit":true,"forgejo_runner_preinstalled":true,"forgejo_runner_kit_executable":"/opt/x","forgejo_runner_kit_env":{"A":"%n"}}`,
		`{"forgejo_runner_kit_allowed_cpus":"4-7;x"}`, `{"forgejo_runner_job_memory_mib":100}`, `{"forgejo_runner_job_shims":["../x"]}`,
	} {
		require.Contains(t, run(false, bad), "Select one Linux or macOS runner", bad)
	}
}
