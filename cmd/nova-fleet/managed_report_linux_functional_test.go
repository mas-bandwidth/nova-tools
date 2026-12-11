//go:build functional && linux

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// roles/health/files/nova-managed-report (health.yml's managed play), run against a disposable Forgejo tree with
// stand-ins for systemctl, journalctl, df and curl on PATH; openssl, date and stat are the machine's own. Linux only:
// the script is GNU's (date -d, stat -c), as the managed machines are.

// managedStandIns: each answers from an environment variable the case sets.
var managedStandIns = map[string]string{
	"systemctl": `#!/bin/sh
case "$1" in
  show) for u in $SC_LOADED; do [ "$u" = "$5" ] && { echo loaded; exit 0; }; done; echo not-found ;;
  --failed) printf '%s' "$SC_FAILED" ;;
  is-active) echo "$SC_ACTIVE"; [ "$SC_ACTIVE" = active ] ;;
  *) exit 2 ;;
esac
`,
	"journalctl": "#!/bin/sh\nprintf '%s' \"$JC_LINES\"\n",
	"df":         "#!/bin/sh\nprintf 'Filesystem 1024-blocks Used Available Capacity Mounted on\\n/dev/sda1 100 1 1 %s%% /\\n' \"$DF_PCT\"\n",
	"curl":       "#!/bin/sh\nprintf '%s' \"$CURL_CODE\"\n",
}

func managedCert(t *testing.T, path string, left time.Duration) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "robothub.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(left)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
}

// managedSet writes a backup set dated age ago, with its MANIFEST or without.
func managedSet(t *testing.T, root, name string, age time.Duration, complete bool) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !complete {
		return
	}
	m := filepath.Join(dir, "MANIFEST")
	if err := os.WriteFile(m, []byte("db sha256 x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(m, when, when); err != nil {
		t.Fatal(err)
	}
}

func runManagedReport(t *testing.T, root string, env ...string) []string {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range managedStandIns {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "roles/health/files/nova-managed-report")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"),
		"FORGEJO_HOME="+filepath.Join(root, "forgejo"), "FORGEJO_BACKUP_DIR="+filepath.Join(root, "backups"),
		"FORGEJO_OFFSITE_STATE="+filepath.Join(root, "offsite", "last-success"),
		"SC_LOADED=", "SC_FAILED=", "SC_ACTIVE=inactive", "JC_LINES=", "DF_PCT=41", "CURL_CODE=000")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("nova-managed-report: %v\n%s", err, out)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Errorf("line %d: got %q, want it to start %q", i+1, got[i], w)
		}
	}
}

// mail, web, models: the disk and the failed units, and every Forgejo check SKIP, never FAIL.
func TestFunctionalManagedReportSkipsForgejoWhereThereIsNone(t *testing.T) {
	t.Parallel()
	got := runManagedReport(t, t.TempDir())
	wantLines(t, got, "PASS disk root=41%", "PASS failed 0",
		"SKIP alerts no forgejo.service", "SKIP cert ", "SKIP backup ", "SKIP offsite ", "SKIP forgejo ")
}

// A git host as it should be: every check PASS; the newest set counted is the newest with a MANIFEST, and an epoch
// in the offsite state is read as one.
func TestFunctionalManagedReportPassesAHealthyForgejo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	managedCert(t, filepath.Join(root, "forgejo/custom/https/current/cert.pem"), 60*24*time.Hour+time.Hour)
	managedCert(t, filepath.Join(root, "forgejo/custom/https/cert.pem"), 2*24*time.Hour) // the older loose pair, not read while current exists
	managedSet(t, filepath.Join(root, "backups"), "20261210T214000Z", 26*time.Hour, true)
	managedSet(t, filepath.Join(root, "backups"), "20261211T214000Z", 2*time.Hour, true)
	managedSet(t, filepath.Join(root, "backups"), "20261211T234000Z", 0, false) // a run still going: no MANIFEST
	if err := os.MkdirAll(filepath.Join(root, "offsite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "offsite", "last-success"), []byte(fmt.Sprintf("%d\n", time.Now().Add(-3*time.Hour).Unix())), 0o644); err != nil {
		t.Fatal(err)
	}
	got := runManagedReport(t, root, "SC_LOADED=forgejo.service forgejo-backup.timer forgejo-offsite.service",
		"SC_ACTIVE=active", "CURL_CODE=200", "JC_LINES=some other error\n")
	wantLines(t, got, "PASS disk root=41%", "PASS failed 0", "PASS alerts 0 in 24h", "PASS cert 60d left",
		"PASS backup newest 20261211T214000Z 2h old", "PASS offsite last success 3h ago", "PASS forgejo active healthz=200")
}

// Every way a git host goes wrong is a FAIL naming it: a full disk, a failed unit, an alert line, a certificate near its
// end (the older loose pair read when there is no current), a stale set, an ISO time too old, Forgejo down.
func TestFunctionalManagedReportFailsByName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	managedCert(t, filepath.Join(root, "forgejo/custom/https/cert.pem"), 10*24*time.Hour+time.Hour)
	managedSet(t, filepath.Join(root, "backups"), "20261209T214000Z", 40*time.Hour, true)
	if err := os.MkdirAll(filepath.Join(root, "offsite"), 0o755); err != nil {
		t.Fatal(err)
	}
	iso := time.Now().Add(-50 * time.Hour).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(root, "offsite", "last-success"), []byte(iso+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := runManagedReport(t, root, "SC_LOADED=forgejo.service", "DF_PCT=96",
		"SC_FAILED=forgejo-backup.service loaded failed failed forgejo backup\n",
		"JC_LINES=FORGEJO-BACKUP-ALERT fsck failed on robot/x\n", "SC_ACTIVE=failed", "CURL_CODE=000")
	wantLines(t, got, "FAIL disk root=96% (at or over 95%)", "FAIL failed 1 unit(s): forgejo-backup.service",
		"FAIL alerts 1 in 24h, last: FORGEJO-BACKUP-ALERT fsck failed on robot/x", "FAIL cert 10d left (under 21d)",
		"FAIL backup newest 20261209T214000Z 40h old (over 30h)", "FAIL offsite last success 50h ago (over 30h)",
		"FAIL forgejo failed healthz=000")
}

// Between: a disk over the warning, a certificate due for renewal soon, and no backup or offsite job installed at all
// are WARN; an installed job that never finished, or no certificate, is FAIL.
func TestFunctionalManagedReportWarnsAndFailsWhatIsMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	managedCert(t, filepath.Join(root, "forgejo/custom/https/current/cert.pem"), 25*24*time.Hour+time.Hour)
	got := runManagedReport(t, root, "SC_LOADED=forgejo.service", "DF_PCT=90", "SC_ACTIVE=active", "CURL_CODE=200")
	wantLines(t, got, "WARN disk root=90% (over 85%)", "PASS failed 0", "PASS alerts", "WARN cert 25d left (under 30d)",
		"WARN backup not installed", "WARN offsite not installed", "PASS forgejo")

	root = t.TempDir()
	got = runManagedReport(t, root, "SC_LOADED=forgejo.service forgejo-backup.timer forgejo-offsite.service", "SC_ACTIVE=active", "CURL_CODE=200")
	wantLines(t, got, "PASS disk", "PASS failed 0", "PASS alerts", "FAIL cert none at ", "FAIL backup no complete set",
		"FAIL offsite no success yet", "PASS forgejo")
}
