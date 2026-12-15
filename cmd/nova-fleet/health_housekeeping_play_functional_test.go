//go:build functional && fleetplay

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// health_housekeeping_play_functional_test.go runs health.yml with --check --tags housekeeping on localhost (as a
// bench, connection local) with the real ansible-playbook, a status file in the test's temp dir, and stand-ins for
// nova-fleet rented and aws on PATH. No network, no clock. Tag fleetplay: CI runs it in its fleet job, the one with
// ansible-core (ci.yml); a missing ansible-playbook fails, never skips.

const hkInventory = `bench:
  hosts:
    localhost:
      ansible_connection: local
      ansible_python_interpreter: "{{ ansible_playbook_python }}"
`

// The rented stand-in: one box past its return_by, one not, and a standing hetzner box with none.
const hkRented = `#!/bin/sh
[ "$1" = rented ] || exit 2
echo 'RENTED spill-1 provider=aws id=i-1 market=spot age=1h00m rate=0.60 price_from=provider cost=0.60 return_by=2026-11-13T09:00:00Z PAST purpose="load"'
echo 'RENTED bench-x provider=latitude id=sv_1 market=- age=1h00m rate=4.06 price_from=provider cost=4.06 return_by=2026-12-30T00:00:00Z purpose="xdp"'
echo 'RENTED virtualgo provider=hetzner id=12345678 market=- age=1h00m rate=0.016 price_from=recalled cost=0.02 return_by=- purpose="Virtual Go game backend"'
echo 'RENTED TOTAL machines=3 rate=4.676 cost=4.68 unknown=0 past=1'
`

// The aws stand-in: two regions; r-1 holds one unattached volume, r-2 does not answer.
const hkAws = `#!/bin/sh
case "$*" in
  *describe-regions*) printf 'r-1\tr-2\n' ;;
  *"--region r-1"*) printf 'vol-1\t30\t2026-11-25T00:00:00Z\n' ;;
  *) echo 'Connect timeout on endpoint URL' >&2; exit 255 ;;
esac
`

func runHousekeepingPlay(t *testing.T, status string, env ...string) string {
	t.Helper()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the health play's tests")
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "nova-fleet"), []byte(hkRented), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "aws"), []byte(hkAws), 0o755))
	inv := filepath.Join(dir, "inventory.yml")
	require.NoError(t, os.WriteFile(inv, []byte(hkInventory), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", inv, filepath.Join(fleet, "health.yml"), "--check",
		"--tags", "housekeeping", "-e", "nova_health_housekeeping_status="+status)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"),
		"ANSIBLE_REMOTE_TEMP="+filepath.Join(dir, "rtmp"), "TMPDIR="+dir, "AWS_ACCESS_KEY_ID=", "PATH="+bin+":"+os.Getenv("PATH"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

// The machine's last run is its HOUSEKEEPING line; a box past due and an unattached volume each get a line, a region
// that does not answer says so, and the COST line counts them.
func TestFunctionalHealthHousekeepingReadsTheLastRunAndWhatBills(t *testing.T) {
	t.Parallel()
	status := filepath.Join(t.TempDir(), "housekeeping.status")
	require.NoError(t, os.WriteFile(status, []byte("housekeeping: last run at 2026-12-04 08:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-12-04 08:00:09 UTC\n  removed /x/build (build output, 3.0 GiB): untouched 30 days\n"), 0o644))
	out := runHousekeepingPlay(t, status, "AWS_ACCESS_KEY_ID=stand-in")
	assert.Contains(t, out, "HOUSEKEEPING localhost last run at 2026-12-04 08:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-12-04 08:00:09 UTC")
	assert.Contains(t, out, `RENTED-PAST spill-1 provider=aws`)
	assert.NotContains(t, out, "RENTED-PAST bench-x")
	assert.NotContains(t, out, "RENTED-PAST virtualgo", "a standing hetzner box, with no return_by, is not past")
	assert.Contains(t, out, "VOLUME-UNATTACHED provider=aws region=r-1 id=vol-1 size=30GiB created=2026-11-25T00:00:00Z")
	assert.Contains(t, out, "VOLUME-UNREAD provider=aws region=r-2: Connect timeout on endpoint URL")
	assert.Contains(t, out, "COST past=1 unattached=1")
}

// No run yet, and no AWS keys: each read says what it lacks, never none.
func TestFunctionalHealthHousekeepingSaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	status := filepath.Join(t.TempDir(), "housekeeping.status")
	out := runHousekeepingPlay(t, status)
	assert.Contains(t, out, "HOUSEKEEPING localhost none: no "+status)
	assert.Contains(t, out, "COST past=1 unattached=? | aws volumes not read: no AWS_ACCESS_KEY_ID in the environment; run: nova-secrets exec")
}
