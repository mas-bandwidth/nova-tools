//go:build functional

package main

import (
	"os"
	"os/exec"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFunctionalGateSyncPython runs the Python unit tests of gate_sync.py and gate-sync-watch (pure logic: time is an
// argument; no sockets, network, git or systemd) with the interpreter the git hosts run them with.
func TestFunctionalGateSyncPython(t *testing.T) {
	t.Parallel()
	py := "/usr/bin/python3"
	if _, err := os.Stat(py); err != nil {
		if runtime.GOOS == "linux" {
			t.Fatal("gate-sync runs as /usr/bin/python3, which a Linux runner must have:", err)
		}
		t.Skip("no /usr/bin/python3 on this", runtime.GOOS, "runner")
	}
	cmd := exec.Command(py, "-I", "-B", "-m", "unittest", "discover", "-s", gateSyncRole+"/files", "-p", "test_*.py", "-v")
	cmd.Dir, _ = os.Getwd()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "OK")
}
