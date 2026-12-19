package main

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// crash_postgres_play_test.go pins what crash-postgres.yml promises (foundation docs/design/crash-storage.md 2.1): a
// role per binary, none of them able to log in as the owner; the server on the tailnet addresses only; TLS 1.3 with
// the post-quantum hybrid group first; pg_hba refusing every connection without TLS and ending in a reject; every WAL
// segment archived by pgBackRest to an encrypted repository whose host keys are given, never learnt.

type crashRole struct {
	Role     string `yaml:"role"`
	MemberOf string `yaml:"member_of"`
	Login    bool   `yaml:"login"`
	Secret   string `yaml:"secret"`
}

func crashDefaults(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("roles/crash-postgres/defaults/main.yml")
	require.NoError(t, err)
	var d map[string]any
	require.NoError(t, yaml.Unmarshal(b, &d))
	return d
}

// The roles are the design's: crash_owner owns and never logs in; crash_migrate and crash_maint are its members; the
// binaries' roles are members of nothing; every login role's password has a secret name of its own.
func TestCrashPostgresRolesAreTheDesigns(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/crash-postgres/defaults/main.yml")
	require.NoError(t, err)
	var d struct {
		Roles []crashRole `yaml:"nova_crash_pg_roles"`
	}
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Equal(t, []crashRole{
		{Role: "crash_owner"},
		{Role: "crash_migrate", MemberOf: "crash_owner", Login: true, Secret: "CRASH_PG_MIGRATE_PASSWORD"},
		{Role: "crash_ingest", Login: true, Secret: "CRASH_PG_INGEST_PASSWORD"},
		{Role: "crash_web_read", Login: true, Secret: "CRASH_PG_WEB_READ_PASSWORD"},
		{Role: "crash_web_control", Login: true, Secret: "CRASH_PG_WEB_CONTROL_PASSWORD"},
		{Role: "crash_export", Login: true, Secret: "CRASH_PG_EXPORT_PASSWORD"},
		{Role: "crash_maint", MemberOf: "crash_owner", Login: true, Secret: "CRASH_PG_MAINT_PASSWORD"},
	}, d.Roles)
	tasks, err := os.ReadFile("roles/crash-postgres/tasks/db.yml")
	require.NoError(t, err)
	assert.Contains(t, string(tasks), "NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS", "no crash role is more than a role")
	assert.NotRegexp(t, regexp.MustCompile(`(?i)\bGRANT\s+(SELECT|INSERT|UPDATE|DELETE|ALL)\b[^\n]*\bON\s+(TABLE|ALL TABLES)`), string(tasks),
		"table grants are the schema migration's, never the play's")
}

// No value in the defaults names a machine or an address: the database, the restore host and the repository are given.
func TestCrashPostgresDefaultsNameNoMachine(t *testing.T) {
	t.Parallel()
	d := crashDefaults(t)
	for _, k := range []string{"nova_crash_backup_sftp_host", "nova_crash_backup_sftp_user", "nova_crash_restore_sftp_user"} {
		assert.Equal(t, "", d[k], "%s has no default", k)
	}
	assert.Empty(t, d["nova_crash_backup_known_hosts"], "the repository's host keys are given, never a default")
	_, dbHosts := d["nova_crash_db_hosts"]
	assert.False(t, dbHosts, "the database machines are -e nova_crash_db_hosts, never a default")
}

// The server's file: the tailnet addresses only, TLS 1.3 only with the ML-KEM hybrid first, archiving by pgBackRest.
func TestCrashPostgresServerConf(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/crash-postgres/templates/nova-crash.conf.j2")
	require.NoError(t, err)
	conf := string(b)
	for _, want := range []string{
		"listen_addresses = '{{ crash_listen | join(',') }}'",
		"ssl = on",
		"ssl_min_protocol_version = 'TLSv1.3'",
		"ssl_groups = '{{ nova_crash_pg_ssl_groups }}'",
		"password_encryption = scram-sha-256",
		"archive_mode = on",
		"archive_command = 'pgbackrest --stanza={{ nova_crash_backup_stanza }} archive-push %p'",
		"wal_level = replica",
	} {
		assert.Contains(t, conf, want)
	}
	assert.NotContains(t, conf, "'*'", "never every address")
	assert.True(t, strings.HasPrefix(crashDefaults(t)["nova_crash_pg_ssl_groups"].(string), "X25519MLKEM768:"), "the post-quantum hybrid group first")
	tasks, err := os.ReadFile("roles/crash-postgres/tasks/db.yml")
	require.NoError(t, err)
	assert.Contains(t, string(tasks), "select('match', '^(100\\\\.|fd7a:)')", "the listen addresses are the tailnet's alone")
}

// pg_hba: no line lets a connection in without TLS; every login line is hostssl, scram-sha-256, for the one database;
// a connection without TLS is rejected before them and everything else after them.
func TestCrashPostgresHbaIsTLSOnly(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/crash-postgres/templates/nova-crash-pg-hba.conf.j2")
	require.NoError(t, err)
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "{%") {
			lines = append(lines, l)
		}
	}
	require.GreaterOrEqual(t, len(lines), 6)
	for _, l := range lines {
		f := strings.Fields(l)
		switch f[0] {
		case "local":
			assert.Equal(t, "postgres", f[2], "only postgres over the socket: %s", l)
			assert.Equal(t, "peer", f[len(f)-1], l)
		case "hostnossl":
			assert.Equal(t, "reject", f[len(f)-1], "a connection without TLS is only ever rejected: %s", l)
		case "hostssl":
			assert.Equal(t, "{{", f[1][:2], l)
			assert.Equal(t, "scram-sha-256", f[len(f)-1], l)
		case "host":
			assert.Equal(t, "reject", f[len(f)-1], "a plain host line only rejects: %s", l)
		default:
			t.Errorf("unexpected pg_hba line %q", l)
		}
	}
	assert.True(t, strings.HasPrefix(lines[2], "hostnossl"), "TLS is refused-or-required before any login line")
	assert.True(t, strings.HasSuffix(lines[len(lines)-1], "reject") && strings.HasSuffix(lines[len(lines)-2], "reject"), "it ends in rejects")
}

// pgBackRest: encrypted, the repository's host keys strictly checked against the given ones, the passphrase never in
// the main file; the restore test reads through its own login and never writes the repository.
func TestCrashPostgresBackupIsEncryptedAndPinned(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"pgbackrest.conf.j2", "restore-pgbackrest.conf.j2"} {
		b, err := os.ReadFile("roles/crash-postgres/templates/" + f)
		require.NoError(t, err)
		conf := string(b)
		assert.Contains(t, conf, "repo1-cipher-type=aes-256-cbc", f)
		assert.Contains(t, conf, "repo1-sftp-host-key-check-type=strict", f)
		assert.Contains(t, conf, "repo1-sftp-known-host=", f)
	}
	b, err := os.ReadFile("roles/crash-postgres/templates/pgbackrest.conf.j2")
	require.NoError(t, err)
	assert.NotContains(t, string(b), "repo1-cipher-pass", "the passphrase lives in conf.d, root:postgres 0640")
	assert.Contains(t, string(b), "repo1-retention-full={{ nova_crash_backup_retention_full }}")
	assert.Equal(t, 14, crashDefaults(t)["nova_crash_backup_retention_full"], "14 nightly fulls (design 2.1)")
	r, err := os.ReadFile("roles/crash-postgres/templates/restore-pgbackrest.conf.j2")
	require.NoError(t, err)
	assert.Contains(t, string(r), "repo1-sftp-host-user={{ nova_crash_restore_sftp_user }}", "the restore reads through its own (read-only) login")
	for _, f := range []string{"roles/crash-postgres/tasks/db.yml", "roles/crash-postgres/tasks/restore.yml"} {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "ssh-keyscan", "%s: the repository's host keys are given, never learnt", f)
	}
}

// Every task that handles a secret's value hides its result.
func TestCrashPostgresSecretsAreNeverLogged(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"roles/crash-postgres/tasks/db.yml", "roles/crash-postgres/tasks/restore.yml", "roles/crash-postgres/tasks/proof.yml"} {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		var raw []any
		require.NoError(t, yaml.Unmarshal(b, &raw))
		for _, task := range flattenTasks(t, mapsOf(t, raw)) {
			out, err := yaml.Marshal(task)
			require.NoError(t, err)
			body := string(out)
			if _, isAssert := task["ansible.builtin.assert"]; isAssert {
				continue // an assert shows only its own message, which names no value
			}
			if strings.Contains(body, ".pass") && (strings.Contains(body, "PGPASSWORD") || strings.Contains(body, "slurp") || strings.Contains(body, "PASSWORD '") || strings.Contains(body, "cipher-pass")) ||
				strings.Contains(body, "crash_restore_cipher") {
				assert.Equal(t, true, task["no_log"], "%s: task %q handles a secret's value and must be no_log", f, asText(task["name"]))
			}
		}
	}
}

// The restore test restores, starts a cluster on a socket only, checks the canary, and removes what it made.
func TestCrashRestoreTestShape(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/crash-postgres/templates/nova-crash-restore-test.j2")
	require.NoError(t, err)
	s := string(b)
	for _, want := range []string{"--type=immediate", "listen_addresses = ''", "archive_mode = off", "from canary where id = 1", `rm -rf "$RUN"`, "crashstore migrate --check"} {
		assert.Contains(t, s, want)
	}
	assert.True(t, slices.Contains(strings.Fields(crashDefaults(t)["nova_crash_restore_on_calendar"].(string)), "05:00:00"), "after the backup")
}
