//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// arm64_check_functional_test.go runs runner-packages' files/arm64-check.sh (debian-arm64.yml) for real: on an x86_64
// Linux machine with the arm64 packages and the aarch64 binfmt handler it cross-builds C, C++, an io_uring link and
// Go for arm64 and runs each through binfmt; without a compiler it stops at the first case, named, exit 1.

const arm64Check = runnerPackagesRole + "/files/arm64-check.sh"

func TestFunctionalArm64CheckBuildsAndRuns(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the arm64 check is for x86_64 Linux machines")
	}
	if b, err := os.ReadFile("/proc/sys/fs/binfmt_misc/qemu-aarch64"); err != nil || !strings.HasPrefix(string(b), "enabled") {
		t.Skip("no enabled aarch64 binfmt handler on this machine (nova-fleet runner-packages registers it)")
	}
	for _, tool := range []string{"clang", "clang++", "ld.lld", "aarch64-linux-gnu-gcc", "aarch64-linux-gnu-g++", "go", "file"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH (nova-fleet runner-packages installs it)", tool)
		}
	}
	if _, err := os.Stat("/usr/lib/aarch64-linux-gnu/liburing.so"); err != nil {
		t.Skip("no arm64 liburing (liburing-dev:arm64, nova-fleet runner-packages)")
	}
	out, err := runArm64Check(t, os.Getenv("PATH"))
	require.NoError(t, err, out)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, c := range []string{"cc", "c++", "gcc", "g++", "uring", "go"} {
		assert.Contains(t, lines, "ARM64-CHECK "+c+" ok")
	}
	assert.Equal(t, "ARM64-CHECK ok cases=6", lines[len(lines)-1])
}

func TestFunctionalArm64CheckStopsAtTheFirstFailureNamed(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	for _, tool := range []string{"sh", "mktemp", "rm", "cat", "mkdir", "grep", "head", "tr", "file"} {
		if p, err := exec.LookPath(tool); err == nil {
			require.NoError(t, os.Symlink(p, filepath.Join(bin, tool)))
		}
	}
	out, err := runArm64Check(t, bin)
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, out)
	assert.Equal(t, 1, exit.ExitCode())
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := lines[len(lines)-1]
	assert.Regexp(t, `^ARM64-CHECK (binfmt|cc) FAIL .+`, last, "no compiler on PATH: the first case fails, named (binfmt where there is no handler)")
	assert.NotContains(t, out, "ARM64-CHECK ok")
}

// runArm64Check runs the check with PATH set to path and its temporary directory under the test's own.
func runArm64Check(t *testing.T, path string) (string, error) {
	t.Helper()
	script, err := filepath.Abs(arm64Check)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", script)
	cmd.Env = append(os.Environ(), "PATH="+path, "TMPDIR="+t.TempDir())
	b, err := cmd.CombinedOutput()
	return string(b), err
}
