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
	"gopkg.in/yaml.v3"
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

// sshNamesTask is the shell of one ssh-names.yml task, by name.
func sshNamesTask(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	for _, raw := range plays[0]["tasks"].([]any) {
		task := raw.(map[string]any)
		if task["name"] == name {
			return task["ansible.builtin.shell"].(string)
		}
	}
	t.Fatalf("no task %q", name)
	return ""
}

// The revoke removes exactly the lines whose key has a revoked fingerprint (options and comments of the others kept
// byte for byte, an unreadable line kept), says what it removed, and under --check removes nothing.
func TestFunctionalSSHNamesRevokesExactlyTheNamedKeys(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	dir := t.TempDir()
	pub := func(n string) (line, fp string) {
		k := filepath.Join(dir, n)
		require.NoError(t, exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", n, "-f", k).Run())
		b, err := os.ReadFile(k + ".pub")
		require.NoError(t, err)
		out, err := exec.Command("ssh-keygen", "-l", "-E", "sha256", "-f", k+".pub").Output()
		require.NoError(t, err)
		return strings.TrimSpace(string(b)), strings.Fields(string(out))[1]
	}
	keep, _ := pub("keep")
	gone, goneFP := pub("gone")
	sshDir := filepath.Join(dir, "home", ".ssh")
	require.NoError(t, os.MkdirAll(sshDir, 0o700))
	ak := filepath.Join(sshDir, "authorized_keys")
	before := `from="127.0.0.1" ` + keep + "\n" + gone + "\nssh-unknowntype AAAAB3Nz notakey\n"
	require.NoError(t, os.WriteFile(ak, []byte(before), 0o600))
	script := sshNamesTask(t, "the revoked keys leave the login's authorized_keys (nova_ssh_revoked_keys)")
	run := func(check string) string {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = append(os.Environ(), "CHECK="+check, "SSH_DIR="+sshDir, "REVOKED="+goneFP)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	assert.Equal(t, "would-revoke "+goneFP+"\n", run("1"))
	b, _ := os.ReadFile(ak)
	assert.Equal(t, before, string(b), "--check removes nothing")
	assert.Equal(t, "revoked "+goneFP+"\n", run(""))
	b, _ = os.ReadFile(ak)
	assert.Equal(t, `from="127.0.0.1" `+keep+"\nssh-unknowntype AAAAB3Nz notakey\n", string(b))
	assert.Equal(t, "", run(""), "a second run removes nothing")
}

// sshdMacAppleScript extracts vars.sshd_macos_apple_script from sshd.yml so the exact shell task runs against fake
// filesystem roots on Linux and macOS alike.
func sshdMacAppleScript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("sshd.yml")
	require.NoError(t, err)
	var plays []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &plays))
	require.Len(t, plays, 1)
	vars, _ := plays[0]["vars"].(map[string]any)
	script, _ := vars["sshd_macos_apple_script"].(string)
	require.NotEmpty(t, script, "sshd.yml lacks vars.sshd_macos_apple_script")
	return script
}

func TestFunctionalSSHDMacAppleSSHDCheck(t *testing.T) {
	t.Parallel()
	script := sshdMacAppleScript(t)

	// Provide a plutil shim when running on Linux where /usr/bin/plutil is absent.
	shimBin := t.TempDir()
	if _, err := exec.LookPath("plutil"); err != nil {
		plutil := filepath.Join(shimBin, "plutil")
		require.NoError(t, os.WriteFile(plutil, []byte(`#!/usr/bin/env python3
import plistlib, sys
key = sys.argv[2]
path = sys.argv[-1]
with open(path, "rb") as f:
    cur = plistlib.load(f)
for part in key.split("."):
    cur = cur[int(part)] if isinstance(cur, list) else cur[part]
if not isinstance(cur, str):
    sys.exit(1)
print(cur)
`), 0o755))
	}

	makeValidMacRoot := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		for _, d := range []string{
			"System/Library/LaunchDaemons",
			"Library/LaunchDaemons",
			"usr/libexec",
			"usr/sbin",
			"opt/nova",
		} {
			require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o755))
		}
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.openssh.sshd</string>
  <key>Program</key><string>/usr/libexec/sshd-keygen-wrapper</string>
  <key>ProgramArguments</key>
  <array><string>/usr/libexec/sshd-keygen-wrapper</string><string>-i</string></array>
</dict>
</plist>
`
		require.NoError(t, os.WriteFile(filepath.Join(root, "System/Library/LaunchDaemons/ssh.plist"), []byte(plist), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(root, "usr/libexec/sshd-keygen-wrapper"), []byte("#!/bin/sh\nexec /usr/sbin/sshd \"$@\"\n"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "usr/sbin/sshd"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "Library/LaunchDaemons/com.nova.sshd-guard.plist"), []byte("<plist/>"), 0o644))
		return root
	}

	runCheck := func(root string) (string, int) {
		cmd := exec.Command("sh", "-u", "-c", script, "nova-macos-apple-sshd", root)
		cmd.Env = append(os.Environ(), "PATH="+shimBin+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		require.NoError(t, err)
		return string(out), 0
	}

	// 1. Clean Apple sshd layout (with com.nova.sshd-guard.plist present) passes silently.
	clean := makeValidMacRoot(t)
	out, code := runCheck(clean)
	assert.Equal(t, 0, code, out)
	assert.Empty(t, out)

	// 2. ssh.plist pointing at a custom sshd fails.
	badPlist := makeValidMacRoot(t)
	require.NoError(t, os.WriteFile(filepath.Join(badPlist, "System/Library/LaunchDaemons/ssh.plist"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>ProgramArguments</key><array><string>/opt/nova/openssh/sbin/sshd</string></array></dict></plist>`), 0o644))
	out, code = runCheck(badPlist)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "ssh.plist")

	// 3. /usr/libexec/sshd-keygen-wrapper not referencing /usr/sbin/sshd fails.
	badWrap := makeValidMacRoot(t)
	require.NoError(t, os.WriteFile(filepath.Join(badWrap, "usr/libexec/sshd-keygen-wrapper"), []byte("#!/bin/sh\nexec /usr/local/sbin/sshd\n"), 0o755))
	out, code = runCheck(badWrap)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "sshd-keygen-wrapper")

	// 4. /usr/sbin/sshd replaced by a symlink to /opt/nova, /usr/local, or /opt/homebrew fails.
	badSym := makeValidMacRoot(t)
	sshdPath := filepath.Join(badSym, "usr/sbin/sshd")
	require.NoError(t, os.Remove(sshdPath))
	require.NoError(t, os.Symlink("/opt/homebrew/sbin/sshd", sshdPath))
	out, code = runCheck(badSym)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "usr/sbin/sshd")

	// 5. Any custom *sshd*.plist or *openssh*.plist LaunchDaemon other than com.nova.sshd-guard.plist fails.
	badDaemon := makeValidMacRoot(t)
	require.NoError(t, os.WriteFile(filepath.Join(badDaemon, "Library/LaunchDaemons/com.nova.sshd.plist"), []byte("<plist/>"), 0o644))
	out, code = runCheck(badDaemon)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "com.nova.sshd.plist")

	// 6. Any /opt/nova/openssh* install on macOS fails.
	badOpt := makeValidMacRoot(t)
	require.NoError(t, os.MkdirAll(filepath.Join(badOpt, "opt/nova/openssh-10.6p2"), 0o755))
	out, code = runCheck(badOpt)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, out, "openssh-10.6p2")
}
