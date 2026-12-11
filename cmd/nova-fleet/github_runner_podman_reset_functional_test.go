//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFunctionalPodmanResetOntoTheNewRunDir runs containers.yml's reset against a real rootless podman whose database
// names a run dir that is gone and cannot be made again (as /run/user/<uid> once the user manager is stopped: logind
// removes it, and /run/user is root's). The witness reproduces amd-1's failure of 2026-12-11 (with that run dir gone,
// every podman call fails: "RunRoot ... is not writable", "default OCI runtime crun not found"); then the play's order:
// the old run dir made again for the reset (containers.yml), the reset script itself against it, and podman, with the
// old run dir gone again, on the new one with root's CONTAINERS_CONF_OVERRIDE. Skipped where rootless podman does not
// run.
func TestFunctionalPodmanResetOntoTheNewRunDir(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("no podman on PATH")
	}
	tmp := t.TempDir()
	home, parent, conf := filepath.Join(tmp, "home"), filepath.Join(tmp, "run-user"), filepath.Join(tmp, "containers.conf")
	oldDir, newDir := filepath.Join(parent, "1002"), filepath.Join(tmp, "nova-runner")
	for _, d := range []string{home, oldDir, newDir} {
		require.NoError(t, os.MkdirAll(d, 0o700))
	}
	require.NoError(t, os.WriteFile(conf, []byte("[engine]\ncgroup_manager = \"cgroupfs\"\nevents_logger = \"file\"\n"), 0o644))
	podman := func(runDir string, args ...string) (string, error) {
		cmd := exec.Command("podman", args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_RUNTIME_DIR="+runDir, "CONTAINERS_CONF_OVERRIDE="+conf)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Cleanup(func() {
		_ = os.Chmod(parent, 0o755) // ignored: cleanup only
		if _, err := podman(newDir, "system", "reset", "--force"); err != nil {
			_, _ = podman(oldDir, "system", "reset", "--force") // ignored: cleanup only
		}
	})
	if out, err := podman(oldDir, "info", "--format", "{{.Store.RunRoot}}"); err != nil {
		t.Skipf("rootless podman does not run here: %v %s", err, out)
	}

	// the user manager gone: the run dir the database names is gone, and its parent is not the login's
	require.NoError(t, os.RemoveAll(oldDir))
	require.NoError(t, os.Chmod(parent, 0o555))
	out, err := podman(newDir, "info", "--format", "{{.Store.RunRoot}}")
	require.Error(t, err, "the witness: with its run dir gone, podman refuses (amd-1, 2026-12-11): %s", out)
	assert.Contains(t, out, "not writable")

	// the play: the old run dir made again (containers.yml, as root), then the reset as the login against it
	containers := roleTaskFile(t, "containers.yml")
	if i := taskIndex(containers, "the run root the database names, there for the reset"); i >= 0 &&
		asText(containers[i]["ansible.builtin.file"].(map[string]any)["path"]) == "{{ github_runner_podman_old_run_dir }}" {
		require.NoError(t, os.Chmod(parent, 0o755))
		require.NoError(t, os.MkdirAll(oldDir, 0o700))
	}
	task := runnerTask(t, containers, "podman system reset, as the runner login")
	reset := asText(task["ansible.builtin.shell"])
	// the run dir the task gives the reset, as the play names it
	runDir := map[string]string{"{{ github_runner_podman_old_run_dir }}": oldDir, "{{ github_runner_run_dir }}": newDir}[asText(task["environment"].(map[string]any)["XDG_RUNTIME_DIR"])]
	require.NotEmpty(t, runDir, "the reset's XDG_RUNTIME_DIR is one of the two run dirs")
	script := strings.ReplaceAll(reset, "{{ github_runner_podman_marker }}", "nova-podman-runroot-reset-2")
	require.NotContains(t, script, "{{")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".local", "share"), 0o700))
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_RUNTIME_DIR="+runDir, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	b, err := cmd.CombinedOutput()
	require.NoError(t, err, string(b))
	assert.Contains(t, string(b), "PODMAN-RESET-DONE")
	assert.FileExists(t, filepath.Join(home, ".local", "share", "nova-podman-runroot-reset-2"))

	// the user manager gone again: podman on the new run dir alone
	require.NoError(t, os.RemoveAll(oldDir))
	require.NoError(t, os.Chmod(parent, 0o555))
	out, err = podman(newDir, "info", "--format", "{{.Store.RunRoot}}")
	require.NoError(t, err, out)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	assert.Equal(t, filepath.Join(newDir, "containers"), lines[len(lines)-1], "the new run root, the old one gone")
}
