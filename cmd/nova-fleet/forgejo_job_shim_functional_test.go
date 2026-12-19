//go:build functional

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFunctionalForgejoJobShim runs the job shim as a step would start: through a link named for the program, its
// directory first on PATH. Outside a runner's delegated leaf (here) it runs the real program as it is, job or no job,
// with nothing on stderr. The environment reaches the program as it came, hyphenated names too (an action's inputs:
// INPUT_JAVA-VERSION, which a shell shim dropped), with the shim's directory taken off PATH. A program found nowhere else
// on PATH is exit 127, never the shim again.
func TestFunctionalForgejoJobShim(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the shim reads /proc and cgroup v2: Linux only")
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Fatal("the shim runs as /usr/bin/python3, which a Linux runner must have:", err)
	}
	dir := t.TempDir()
	src, err := os.ReadFile(forgejoRole + "/files/forgejo-job-shim.py")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "shim"), src, 0o755))
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	for _, name := range []string{"sh", "env", "no-such-program-here"} {
		require.NoError(t, os.Symlink("../shim", filepath.Join(bin, name)))
	}
	run := func(path string, env []string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, args[0]), args[1:]...)
		cmd.Env = append([]string{"PATH=" + path}, env...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		code := 0
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			require.NoError(t, err)
		}
		return out.String(), errb.String(), code
	}
	path := bin + ":/usr/bin:/bin"
	out, errs, code := run(path, nil, "sh", "-c", "echo ok")
	require.Equal(t, "ok\n", out)
	require.Empty(t, errs)
	require.Zero(t, code)
	job := []string{"RUNNER_TEMP=" + dir + "/job/tmp", "NOVA_FORGEJO_JOB_MEMORY_MAX=1073741824"}
	out, errs, code = run(path, job, "sh", "-c", "echo in-job")
	require.Equal(t, "in-job\n", out, "outside a delegated leaf a job's step runs as it is")
	require.Empty(t, errs)
	require.Zero(t, code)
	// an action's inputs, hyphenated, reach the real program; PATH loses the shim's directory, twice listed or slashed
	out, errs, code = run(bin+"/:"+bin+":/usr/bin:/bin", append(job, "INPUT_JAVA-VERSION=21", "INPUT_IF-NO-FILES-FOUND=error",
		"PYTHONPATH="+dir+"/nowhere"), "env")
	require.Zero(t, code, errs)
	require.Contains(t, out, "INPUT_JAVA-VERSION=21\n")
	require.Contains(t, out, "INPUT_IF-NO-FILES-FOUND=error\n")
	require.Contains(t, out, "PYTHONPATH="+dir+"/nowhere\n", "the job's variables pass as they came")
	require.Contains(t, out, "PATH=/usr/bin:/bin\n")
	require.False(t, strings.Contains(out, bin), "what the step starts finds the real programs")
	_, errs, code = run(path, job, "no-such-program-here")
	require.Equal(t, 127, code)
	require.Contains(t, errs, "no-such-program-here: not found on PATH")
}
