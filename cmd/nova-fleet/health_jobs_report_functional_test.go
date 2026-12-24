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

// roles/health/files/nova-jobs-report, run on disposable homes: the JOBS line names the job directories' count, size,
// the largest, and each out file over the cap, by name and size only (2026-12-12: three self-reading jobs filled
// amd-2's disk with their out files).

func jobsReport(t *testing.T, cap string, homes ...string) string {
	t.Helper()
	cmd := exec.Command("bash", append([]string{"roles/health/files/nova-jobs-report"}, homes...)...)
	cmd.Env = append(os.Environ(), "JOBS_OUT_CAP="+cap, "JOBS_TOP=2", "TMPDIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func jobDir(t *testing.T, home, job string, out int) {
	t.Helper()
	d := filepath.Join(home, ".nexus-jobs", job)
	require.NoError(t, os.MkdirAll(d, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(d, "command"), []byte("echo SECRET-COMMAND\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(d, "out"), []byte(strings.Repeat("SECRET-OUTPUT\n", out/14+1))[:out], 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".nexus-jobs", job+".claim"), nil, 0o600))
}

func TestFunctionalJobsReportNamesTheLargestAndEveryOutOverTheCap(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	nova, emma := filepath.Join(root, "nova"), filepath.Join(root, "emma")
	jobDir(t, nova, "c8def7604e9d327d", 600_000)
	jobDir(t, nova, "0000000000000001", 10)
	jobDir(t, emma, "5ae4e2b3408f8cc0", 300_000)
	jobDir(t, emma, "a7e39381d130ea1a", 50_000)
	line := jobsReport(t, "200000", nova, emma)
	host, err := os.Hostname()
	require.NoError(t, err)
	short := strings.SplitN(host, ".", 2)[0]
	assert.True(t, strings.HasPrefix(line, "JOBS-WARN "+short+" dirs=4 total="), line)
	assert.Contains(t, line, " largest=nova/c8def7604e9d327d:", "the largest first")
	assert.Contains(t, line, ",emma/5ae4e2b3408f8cc0:", "then the next; JOBS_TOP=2 names two")
	assert.NotContains(t, line, "a7e39381d130ea1a", "past JOBS_TOP and under the cap: not named")
	assert.Regexp(t, ` over-cap=(nova/c8def7604e9d327d:[0-9.]+K,emma/5ae4e2b3408f8cc0:[0-9.]+K|emma/5ae4e2b3408f8cc0:[0-9.]+K,nova/c8def7604e9d327d:[0-9.]+K)$`, line)
	assert.NotContains(t, line, "SECRET", "names and sizes only: nothing a job wrote")
	assert.Equal(t, 1, strings.Count(line, "\n")+1, "one line")
}

func TestFunctionalJobsReportUnderTheCapIsAPlainLine(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "nova")
	jobDir(t, home, "0000000000000002", 100)
	line := jobsReport(t, "1073741824", home)
	assert.Regexp(t, `^JOBS [a-z0-9-]+ dirs=1 total=[0-9.]+K largest=nova/0000000000000002:[0-9.]+K$`, line)
}

func TestFunctionalJobsReportWithNoJobsSaysNone(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	assert.Regexp(t, `^JOBS [a-z0-9-]+ none$`, jobsReport(t, "1073741824", empty))
	require.NoError(t, os.MkdirAll(filepath.Join(empty, ".nexus-jobs"), 0o700))
	assert.Regexp(t, `^JOBS [a-z0-9-]+ none$`, jobsReport(t, "1073741824", empty))
}
