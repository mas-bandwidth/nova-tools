//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The reversed witness: the play's own find test, run on a tree with a planted group-writable file and a planted
// path owned by someone other than root, names exactly those paths; a clean tree (all root's when the test runs as
// root) names none.
func TestOpenSSHWritableTestNamesAPlantedPath(t *testing.T) {
	t.Parallel()
	vars := opensshPlay(t)["vars"].(map[string]any)
	var test []string
	for _, a := range anyList(vars["openssh_writable_test"]) {
		test = append(test, asText(a))
	}
	require.NotEmpty(t, test)
	if runtime.GOOS == "darwin" { // the play runs GNU find on Linux; BSD find spells the same test this way
		for i, a := range test {
			switch {
			case a == "/022":
				test[i] = "+022"
			case a == "root" && i > 0 && test[i-1] == "-group":
				test[i] = "wheel"
			}
		}
	}
	find := func(paths ...string) []string {
		out, err := exec.Command("/usr/bin/find", append(append(paths, test...), "-print")...).Output()
		require.NoError(t, err)
		return strings.Fields(string(out))
	}
	root := t.TempDir()
	tree := filepath.Join(root, "openssh")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sbin"), 0o755))
	sshd := filepath.Join(tree, "sbin", "sshd")
	require.NoError(t, os.WriteFile(sshd, []byte("x"), 0o755))
	require.NoError(t, os.Chmod(sshd, 0o755))
	planted := filepath.Join(tree, "sbin", "sshd-planted")
	require.NoError(t, os.WriteFile(planted, []byte("x"), 0o755))
	require.NoError(t, os.Chmod(planted, 0o775)) // group-writable, as the trees were
	require.NoError(t, os.Symlink("sshd", filepath.Join(tree, "sbin", "link")))

	if os.Getuid() == 0 {
		// as root: everything is root's but the planted mode and a planted owner
		owned := filepath.Join(tree, "sbin", "sshd-owned")
		require.NoError(t, os.WriteFile(owned, []byte("x"), 0o755))
		require.NoError(t, os.Chmod(owned, 0o755))
		require.NoError(t, os.Chown(owned, 65534, 0))
		assert.ElementsMatch(t, []string{planted, owned}, find(tree))
		require.NoError(t, os.Chmod(planted, 0o755))
		require.NoError(t, os.Chown(owned, 0, 0))
		assert.Empty(t, find(tree), "a tree all root's, no group or other write")
		return
	}
	// as any other user every path is planted: owned by a user other than root
	got := find(tree)
	assert.Contains(t, got, planted)
	assert.Contains(t, got, sshd)
	assert.Contains(t, got, filepath.Join(tree, "sbin", "link"))
	assert.Len(t, got, 5) // tree, sbin, sshd, planted, link: the directories too
}
