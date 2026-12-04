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

// files/nova-sshd-candidate and files/nova-sshd-guard, run against a fake sshd that refuses any config naming the
// post-quantum key type in the spelling the "installed" OpenSSH no longer knows (OpenSSH 10.6 refusing 10.5's
// ssh-mldsa44-ed25519@openssh.com, the MacBook's 11-hour lockout of 2026-12-04).

// fakeSSHD writes an sshd that, for -t and -T, reads the config it is given (-f, else $FAKE_CONF) and every file its
// Include lines name, and refuses one that names $FAKE_BAD ("Bad key types"); -T prints the config's lines lower-cased.
func fakeSSHD(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "sshd")
	require.NoError(t, os.WriteFile(p, []byte(`#!/bin/sh
conf=$FAKE_CONF
mode=
while [ $# -gt 0 ]; do
  case $1 in -t) mode=t ;; -T) mode=T ;; -f) conf=$2; shift ;; esac
  shift
done
all=$(cat "$conf"; for g in $(sed -n 's/^Include //p' "$conf"); do for f in $g; do [ -f "$f" ] && cat "$f"; done; done)
if printf '%s\n' "$all" | grep -q -- "$FAKE_BAD"; then echo "$conf line 1: Bad key types '$FAKE_BAD'." >&2; exit 255; fi
[ "$mode" = T ] && printf '%s\n' "$all" | grep -v '^#' | grep -v '^Include' | awk '{ $1 = tolower($1); print }'
exit 0
`), 0o755))
	return p
}

// sshTree is a live config: sshd_config including sshd_config.d/*, and the drop-ins given.
func sshTree(t *testing.T, dropins map[string]string) (conf, dir string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "sshd_config.d")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	conf = filepath.Join(root, "sshd_config")
	require.NoError(t, os.WriteFile(conf, []byte("Include "+dir+"/*\nUsePAM yes\n"), 0o644))
	for n, c := range dropins {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644))
	}
	return conf, dir
}

func readDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		out[e.Name()] = string(b)
	}
	return out
}

// A candidate the machine's sshd refuses is reported with sshd's words and exit 4, and nothing under the live
// config changes; one it takes is answered with sshd -T over the whole config, the live files untouched too.
func TestFunctionalSSHDCandidateIsCheckedWholeBeforeInstall(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	sshd := fakeSSHD(t, bin)
	live := map[string]string{"100-macos.conf": "UsePAM yes\n"}
	conf, dir := sshTree(t, live)
	run := func(crypto string) (string, string, int) {
		cmd := exec.Command("sh", "files/nova-sshd-candidate", sshd, conf, dir, "00-nova-crypto.conf", "00-nova-keys-only.conf")
		cmd.Env = append(os.Environ(), "FAKE_BAD=ssh-mldsa44-ed25519@openssh.com", "TMPDIR="+t.TempDir(),
			"NOVA_SSHD_1="+crypto, "NOVA_SSHD_2=PasswordAuthentication no\nKbdInteractiveAuthentication no\n")
		var out, errb strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			require.NoError(t, err)
		}
		return out.String(), errb.String(), code
	}

	out, errOut, code := run("KexAlgorithms mlkem768x25519-sha256\nPubkeyAcceptedAlgorithms +ssh-mldsa44-ed25519@openssh.com\n")
	assert.Equal(t, 4, code, "refused")
	assert.Empty(t, out)
	assert.Contains(t, errOut, "Bad key types 'ssh-mldsa44-ed25519@openssh.com'")
	assert.Equal(t, live, readDir(t, dir), "the live drop-ins are untouched")

	out, _, code = run("KexAlgorithms mlkem768x25519-sha256\nPubkeyAcceptedAlgorithms +ssh-mldsa44-ed25519\n")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "kexalgorithms mlkem768x25519-sha256\n")
	assert.Contains(t, out, "pubkeyacceptedalgorithms +ssh-mldsa44-ed25519\n")
	assert.Contains(t, out, "passwordauthentication no\n", "both candidates are read")
	assert.Contains(t, out, "usepam yes\n", "with the live drop-ins beside them")
	assert.Equal(t, live, readDir(t, dir), "the live drop-ins are untouched")

	// a config that does not include the drop-in directory would never read the candidate: refused, not passed
	require.NoError(t, os.WriteFile(conf, []byte("UsePAM yes\n"), 0o644))
	_, errOut, code = run("KexAlgorithms mlkem768x25519-sha256\n")
	assert.Equal(t, 3, code)
	assert.Contains(t, errOut, "includes nothing from")
}

// The guard leaves a config sshd takes alone; when sshd refuses it, the crypto drop-in is moved aside and the
// keys-only one stays, so the next connection is let in; with no crypto drop-in it moves nothing and says so.
func TestFunctionalSSHDGuardSetsTheCryptoDropInAside(t *testing.T) {
	t.Parallel()
	sshd := fakeSSHD(t, t.TempDir())
	conf, dir := sshTree(t, map[string]string{
		"00-nova-crypto.conf":    "PubkeyAcceptedAlgorithms +ssh-mldsa44-ed25519@openssh.com\n",
		"00-nova-keys-only.conf": "PasswordAuthentication no\n",
	})
	aside := filepath.Join(filepath.Dir(dir), "00-nova-crypto.conf.invalid")
	guard := func(bad string) (string, int) {
		cmd := exec.Command("sh", "files/nova-sshd-guard")
		cmd.Env = append(os.Environ(), "NOVA_SSHD_BIN="+sshd, "FAKE_CONF="+conf, "FAKE_BAD="+bad,
			"NOVA_SSHD_DROPIN="+filepath.Join(dir, "00-nova-crypto.conf"), "NOVA_SSHD_ASIDE="+aside)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		require.NoError(t, err)
		return string(out), 0
	}

	out, code := guard("ssh-mldsa44-ed25519-never")
	assert.Equal(t, 0, code)
	assert.Empty(t, out, "a config sshd takes: nothing done, nothing said")
	assert.FileExists(t, filepath.Join(dir, "00-nova-crypto.conf"))

	out, code = guard("ssh-mldsa44-ed25519@openssh.com")
	assert.Equal(t, 0, code, "sshd takes the config once the drop-in is aside")
	assert.Contains(t, out, "SSHD GUARD")
	assert.NoFileExists(t, filepath.Join(dir, "00-nova-crypto.conf"))
	assert.FileExists(t, aside)
	assert.FileExists(t, filepath.Join(dir, "00-nova-keys-only.conf"), "keys only stays")

	// still refused with nothing of the fleet's left to set aside: exit 1, and the keys-only file is never moved
	out, code = guard("PasswordAuthentication")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "nothing of the fleet's to set aside")
	assert.FileExists(t, filepath.Join(dir, "00-nova-keys-only.conf"))
}
