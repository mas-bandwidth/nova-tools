//go:build functional

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// postgres_darwin_access_functional_test.go runs the postgres role's macOS access files (roles/postgres/tasks/darwin.yml)
// through ansible-core against a throwaway cluster made by initdb in the test's own directory, on loopback and a socket
// of its own: a cluster that trusted every local connection comes out peer over the socket and a password on loopback,
// the loopback-trust roles still let in, and a run whose proof fails puts the files back. The tasks name no macOS
// path once the binaries, data directory and socket are given, so this runs wherever PostgreSQL's tools are.

const pgDarwinPlay = `- hosts: localhost
  connection: local
  gather_facts: true
  gather_subset: [min]
  tasks:
    - ansible.builtin.include_role: { name: "{{ fleet }}/roles/postgres", tasks_from: darwin }
      vars: { pgd_data: "{{ data }}" }
`

type pgCluster struct{ bin, data, socket, port string }

func startTrustCluster(t *testing.T) pgCluster {
	t.Helper()
	for _, p := range []string{"ansible-playbook", "initdb", "pg_ctl", "psql"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skipf("%s is not on PATH; postgres_play_test.go still runs", p)
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("initdb refuses to run as root")
	}
	initdb, _ := exec.LookPath("initdb")
	dir := t.TempDir()
	// a socket path is at most 103 bytes on macOS: the socket's directory is a short one of its own
	sock, err := os.MkdirTemp("/tmp", "pgs")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sock) }) // ignored: a leftover empty directory in /tmp
	c := pgCluster{bin: filepath.Dir(initdb), data: filepath.Join(dir, "data"), socket: sock}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	c.port = fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	require.NoError(t, l.Close())
	pgRun(t, c.bin+"/initdb", "-A", "trust", "-D", c.data)
	pgRun(t, c.bin+"/pg_ctl", "-D", c.data, "-l", filepath.Join(dir, "log"), "-w", "-o",
		"-c listen_addresses=127.0.0.1 -c port="+c.port+" -c unix_socket_directories="+c.socket, "start")
	t.Cleanup(func() { _ = exec.Command(c.bin+"/pg_ctl", "-D", c.data, "-m", "immediate", "stop").Run() }) // ignored: the directory goes with the test
	c.psql(t, "postgres", "", "create role nova_read login; create role nova_sprint login password 'x'; create role nova_config login password 'y'")
	c.psql(t, "postgres", "", "create database nova")
	return c
}

func pgRun(t *testing.T, argv ...string) string {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "LC_ALL=C") // macOS: a postmaster without a valid locale stops ("became multithreaded")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%v: %s", argv, out)
	return string(out)
}

// psql runs sql over the socket (host "") or on loopback as role; it returns the output and whether it ran.
func (c pgCluster) psql(t *testing.T, db, role, sql string) {
	t.Helper()
	out, err := c.try(db, "", role, sql)
	require.NoError(t, err, out)
}

func (c pgCluster) try(db, host, role, sql string) (string, error) {
	args := []string{"-X", "-w", "-qAt", "-v", "ON_ERROR_STOP=1", "-p", c.port, "-d", db, "-c", sql}
	if host == "" {
		args = append(args, "-h", c.socket)
	} else {
		args = append(args, "-h", host)
	}
	if role != "" {
		args = append(args, "-U", role)
	}
	cmd := exec.Command(c.bin+"/psql", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD=", "PGPASSFILE=/nonexistent")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c pgCluster) apply(t *testing.T, extra ...string) (string, error) {
	t.Helper()
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	play := filepath.Join(dir, "pgdarwin.yml")
	require.NoError(t, os.WriteFile(play, []byte(pgDarwinPlay), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	args := []string{"-i", "localhost,", "-e", "fleet=" + fleet, "-e", "data=" + c.data, "-e", "nova_pg_brew_bin=" + c.bin,
		"-e", "nova_pg_brew_socket=" + c.socket, "-e", "nova_pg_port=" + c.port}
	cmd := exec.CommandContext(ctx, "ansible-playbook", append(append(args, extra...), play)...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir,
		"NOVA_PG_PASSWORD=y", "NOVA_SPRINT_PG_PASSWORD=x")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestFunctionalPostgresDarwinAccessClosesTrust(t *testing.T) {
	t.Parallel()
	c := startTrustCluster(t)
	me, err := user.Current()
	require.NoError(t, err)
	_, err = c.try("nova", "127.0.0.1", "nova_sprint", "select 1")
	require.NoError(t, err, "the cluster starts trusting loopback")

	out, err := c.apply(t, "--check", "--diff")
	require.NoError(t, err, out)
	assert.Contains(t, out, "access WOULD-SET: pg_hba.conf pg_ident.conf")
	_, err = c.try("nova", "127.0.0.1", "nova_sprint", "select 1")
	assert.NoError(t, err, "--check changes nothing")

	out, err = c.apply(t)
	require.NoError(t, err, out)
	assert.Contains(t, out, "access set: pg_hba.conf pg_ident.conf")

	got, err := c.try("nova", "127.0.0.1", "nova_sprint", "select 1")
	assert.Error(t, err, "loopback asks a password of a role with one")
	assert.Contains(t, got, "no password supplied")
	got, err = c.try("postgres", "127.0.0.1", me.Username, "select 1")
	assert.Error(t, err, "and of the owner, a superuser")
	assert.Contains(t, got, "no password supplied")
	_, err = c.try("nova", "127.0.0.1", "nova_read", "select 1")
	assert.NoError(t, err, "nova_read keeps loopback without a password (nova_pg_loopback_trust)")
	for role, pw := range map[string]string{"nova_config": "y", "nova_sprint": "x"} {
		cmd := exec.Command(c.bin+"/psql", "-X", "-w", "-qAt", "-h", "127.0.0.1", "-p", c.port, "-U", role, "-d", "nova", "-c", "select 1")
		cmd.Env = append(os.Environ(), "PGPASSWORD="+pw, "PGPASSFILE=/nonexistent")
		got, err := cmd.CombinedOutput()
		assert.NoError(t, err, "%s logs in on loopback with its password: %s", role, got)
	}
	_, err = c.try("postgres", "", "", "select 1")
	assert.NoError(t, err, "the owner over the socket, peer")
	_, err = c.try("nova", "", "nova_sprint", "select 1")
	assert.NoError(t, err, "the owner may be any role over the socket (map nova)")

	out, err = c.apply(t)
	require.NoError(t, err, out)
	assert.Contains(t, out, "access as declared")
}

func TestFunctionalPostgresDarwinAccessPutsTheFilesBackWhenItsProofFails(t *testing.T) {
	t.Parallel()
	c := startTrustCluster(t)
	before, err := os.ReadFile(filepath.Join(c.data, "pg_hba.conf"))
	require.NoError(t, err)
	out, err := c.apply(t, "-e", `{"nova_pg_loopback_trust": ["nova_read", "nobody_here"]}`)
	require.Error(t, err, out)
	assert.Contains(t, out, "PG ROLLED-BACK")
	assert.Contains(t, out, "PROOF loopback refused nobody_here")
	after, err := os.ReadFile(filepath.Join(c.data, "pg_hba.conf"))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "the file that was there is back")
	_, err = c.try("nova", "127.0.0.1", "nova_sprint", "select 1")
	assert.NoError(t, err, "and the server reads it again")
}

func TestFunctionalPostgresDarwinAccessStopsBeforeWritingWithoutAProofPassword(t *testing.T) {
	t.Parallel()
	c := startTrustCluster(t)
	before, err := os.ReadFile(filepath.Join(c.data, "pg_hba.conf"))
	require.NoError(t, err)
	out, err := c.apply(t, "-e", `{"nova_pg_loopback_proof": {"nova_config": "NOVA_TEST_NO_SUCH_PASSWORD"}}`)
	require.Error(t, err, out)
	assert.Contains(t, out, "PG STOP localhost: the loopback proof needs NOVA_TEST_NO_SUCH_PASSWORD")
	after, err := os.ReadFile(filepath.Join(c.data, "pg_hba.conf"))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing was written")
}
