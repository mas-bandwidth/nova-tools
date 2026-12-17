//go:build functional

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFunctionalPodmanResetOntoTheNewRunDir runs user-manager-off.yml's reset against a real rootless podman whose database
// names a run dir that is gone and cannot be made again (as /run/user/<uid> once the user manager is stopped: logind
// removes it, and /run/user is root's). The witness reproduces amd-1's failure of 2026-12-11 (with that run dir gone,
// every podman call fails: "RunRoot ... is not writable", "default OCI runtime crun not found"); then the play's order:
// the old run dir made again for the reset, the reset script itself against it (with root's CONTAINERS_CONF_OVERRIDE),
// and podman, with the old run dir gone again, on the new one, its run root what the play requires before the user
// manager goes. Skipped where there is no podman; a podman that cannot run rootless fails under NOVA_CONTRACT_STRICT.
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
	podman := func(runDir string, args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command("podman", args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_RUNTIME_DIR="+runDir, "CONTAINERS_CONF_OVERRIDE="+conf)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	t.Cleanup(func() {
		_ = os.Chmod(parent, 0o755) // ignored: cleanup only
		if _, _, err := podman(newDir, "system", "reset", "--force"); err != nil {
			_, _, _ = podman(oldDir, "system", "reset", "--force") // ignored: cleanup only
		}
	})
	if stdout, stderr, err := podman(oldDir, "info", "--format", "{{.Store.RunRoot}}"); err != nil {
		if os.Getenv("NOVA_CONTRACT_STRICT") == "1" {
			t.Fatalf("podman is here but rootless podman does not run (NOVA_CONTRACT_STRICT): %v %s%s", err, stdout, stderr)
		}
		t.Skipf("rootless podman does not run here: %v %s%s", err, stdout, stderr)
	}

	// the user manager gone: the run dir the database names is gone, and its parent is not the login's
	require.NoError(t, os.RemoveAll(oldDir))
	require.NoError(t, os.Chmod(parent, 0o555))
	stdout, stderr, err := podman(newDir, "info", "--format", "{{.Store.RunRoot}}")
	require.Error(t, err, "the witness: with its run dir gone, podman refuses (amd-1, 2026-12-11): %s%s", stdout, stderr)
	assert.Contains(t, stdout+stderr, "not writable")

	// the play: the old run dir made again (containers.yml, as root), then the reset as the login against it
	um := roleTaskFile(t, "user-manager-off.yml")
	block := um[taskIndex(um, "the database reset onto the new run dir, then the user manager goes")]["block"].([]any)
	find := func(name string) map[string]any {
		for _, x := range block {
			if m := x.(map[string]any); m["name"] == name {
				return m
			}
		}
		return nil
	}
	// the play makes the run root the database names when the user manager no longer keeps it
	if mk := find("the run root the database names, there for the reset (made as root when the user manager no longer keeps it)"); mk != nil &&
		strings.Contains(asText(mk["ansible.builtin.shell"]), "github_runner_podman_old_run_dir") {
		require.NoError(t, os.Chmod(parent, 0o755))
		require.NoError(t, os.MkdirAll(oldDir, 0o700))
	}
	task := find("podman system reset, as the runner login, against the run root the database names")
	require.NotNil(t, task)
	reset := asText(task["ansible.builtin.shell"])
	// the run dir the task gives the reset, as the play names it
	runDir := newDir
	if strings.Contains(asText(task["environment"]), "'XDG_RUNTIME_DIR': github_runner_podman_old_run_dir") {
		runDir = oldDir
	}
	script := strings.ReplaceAll(reset, "{{ github_runner_podman_marker }}", "nova-podman-runroot-reset-2")
	require.NotContains(t, script, "{{")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".local", "share"), 0o700))
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_RUNTIME_DIR="+runDir, "CONTAINERS_CONF_OVERRIDE="+conf, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	b, err := cmd.CombinedOutput()
	require.NoError(t, err, string(b))
	assert.Contains(t, string(b), "PODMAN-RESET-DONE")
	assert.FileExists(t, filepath.Join(home, ".local", "share", "nova-podman-runroot-reset-2"))

	// the user manager gone again: podman on the new run dir alone
	require.NoError(t, os.RemoveAll(oldDir))
	require.NoError(t, os.Chmod(parent, 0o555))
	stdout, stderr, err = podman(newDir, "info", "--format", "{{.Store.RunRoot}}")
	require.NoError(t, err, "%s%s", stdout, stderr)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	assert.Equal(t, filepath.Join(newDir, "containers"), lines[len(lines)-1], "the new run root, the old one gone")
}
