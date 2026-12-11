//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roles/tailscale/files/nova-firewall-apps against a fake socketfilterfw: an opt/ symlink is followed to the build it
// names (a Homebrew upgrade moves it), a bare name is found on the services' PATH, each is added and unblocked, and an
// entry that resolves to nothing is named and fails the run.
func TestFunctionalFirewallAppsAllowsEachProgramByItsRealPath(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("no /usr/bin/python3 to resolve paths with")
	}
	d, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mk := func(p, c string, mode os.FileMode) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(d, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(d, p), []byte(c), mode))
	}
	mk("Cellar/pg/18.1/bin/postgres", "#!/bin/sh\n", 0o755)
	require.NoError(t, os.MkdirAll(filepath.Join(d, "opt/pg/bin"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(d, "Cellar/pg/18.1/bin/postgres"), filepath.Join(d, "opt/pg/bin/postgres")))
	mk("svc/bin/sprint", "#!/bin/sh\n", 0o755)
	mk("fw", "#!/bin/sh\necho \"$*\" >> "+filepath.Join(d, "calls")+"\n", 0o755)
	mk("list", "# a comment\n"+filepath.Join(d, "opt/pg/bin/postgres")+"\nsprint\n\nghost\n", 0o644)

	cmd := exec.Command("bash", "roles/tailscale/files/nova-firewall-apps")
	cmd.Env = append(os.Environ(), "NOVA_FIREWALL_APPS="+filepath.Join(d, "list"), "NOVA_FIREWALL_APPS_PATH="+filepath.Join(d, "svc/bin"),
		"NOVA_SOCKETFILTERFW="+filepath.Join(d, "fw"))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	require.ErrorAs(t, err, &ee, string(out))
	assert.Equal(t, 1, ee.ExitCode(), "an entry that resolves to nothing fails the run")
	pg, sprint := filepath.Join(d, "Cellar/pg/18.1/bin/postgres"), filepath.Join(d, "svc/bin/sprint")
	assert.Equal(t, "FIREWALL-APP allowed "+pg+"\nFIREWALL-APP allowed "+sprint+"\nFIREWALL-APP missing ghost\n", string(out))
	calls, err := os.ReadFile(filepath.Join(d, "calls"))
	require.NoError(t, err)
	assert.Equal(t, "--add "+pg+"\n--unblockapp "+pg+"\n--add "+sprint+"\n--unblockapp "+sprint+"\n", string(calls))
}
