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

// The play's own recovery config, rendered with test values, is read by a real sshd that knows the post-quantum key
// type (the control node's macOS OpenSSH 10.6, or any 10.6 on PATH): sshd -t takes it, and sshd -T says it listens
// on the tailnet addresses only, refuses passwords and keyboard-interactive, lets root in by key only, reads the
// recovery keys file alone, and names nothing under /opt/nova.
func TestFunctionalRecoverySSHDConfigReadBySSHD(t *testing.T) {
	t.Parallel()
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh on PATH")
	}
	isExec := func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	var candidates []string
	if resolved, err := filepath.EvalSymlinks(sshBin); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(filepath.Dir(resolved)), "sbin", "sshd"))
	}
	candidates = append(candidates, filepath.Join(filepath.Dir(filepath.Dir(sshBin)), "sbin", "sshd"))
	if p, err := exec.LookPath("sshd"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, "/usr/local/sbin/sshd", "/usr/sbin/sshd")
	var sshd string
	for _, c := range candidates {
		if isExec(c) {
			sshd = c
			break
		}
	}
	if sshd == "" {
		t.Skip("no sshd on this machine")
	}
	sshdRoot := filepath.Dir(filepath.Dir(sshd))
	if resolved, err := filepath.EvalSymlinks(sshd); err == nil {
		sshdRoot = filepath.Dir(filepath.Dir(resolved))
	}
	sshForDaemon := sshBin
	if p := filepath.Join(sshdRoot, "bin", "ssh"); isExec(p) {
		sshForDaemon = p
	}
	q, err := exec.Command(sshForDaemon, "-Q", "key").Output()
	if err != nil || !strings.Contains(string(q), "ssh-mldsa44-ed25519\n") {
		t.Skip("this machine's OpenSSH does not know ssh-mldsa44-ed25519 (10.6 or later does)")
	}
	keygen := "ssh-keygen"
	if p := filepath.Join(sshdRoot, "bin", "ssh-keygen"); isExec(p) {
		keygen = p
	}
	dir := t.TempDir()
	prefix := filepath.Join(dir, "lib", "openssh")
	require.NoError(t, os.MkdirAll(filepath.Join(prefix, "libexec"), 0o755))
	for _, f := range []string{"sshd-session", "sshd-auth", "sftp-server"} {
		require.NoError(t, os.WriteFile(filepath.Join(prefix, "libexec", f), []byte("#!/bin/sh\nexit 1\n"), 0o755))
	}
	hostkey := filepath.Join(dir, "ssh_host_mldsa44_ed25519_key")
	out, err := exec.Command(keygen, "-q", "-t", "mldsa44-ed25519", "-N", "", "-f", hostkey).CombinedOutput()
	require.NoError(t, err, string(out))
	keys := filepath.Join(dir, "recovery_authorized_keys")
	require.NoError(t, os.WriteFile(keys, nil, 0o644))

	d := opensshDefaults(t)
	join := func(k string) string {
		var s []string
		for _, x := range anyList(d[k]) {
			s = append(s, asText(x))
		}
		return strings.Join(s, ",")
	}
	r := strings.NewReplacer(
		"{{ recovery_addr4 }}", "100.64.0.1",
		"{{ recovery_addr6 }}", "fd7a:115c:a1e0::1",
		"{{ nova_recovery_port }}", "2022",
		"{{ recovery_hostkey }}", hostkey,
		"{{ recovery_keys }}", keys,
		"{{ recovery_prefix }}", prefix,
		"{{ recovery_instance_name }}", "nova-recovery-sshd@.service",
		"{{ nova_openssh_version }}", "10.6p2",
		"{{ nova_sshd_hostkey_add | join(',') }}", join("nova_sshd_hostkey_add"),
		"{{ nova_sshd_pubkey_add | join(',') }}", join("nova_sshd_pubkey_add"),
		"{{ nova_sshd_kex | join(',') }}", join("nova_sshd_kex"),
		"{{ nova_sshd_ciphers | join(',') }}", join("nova_sshd_ciphers"),
	)
	var lines []string
	for _, l := range strings.Split(recoveryContent(t, "its config, whole (no Include, so nothing of nova-sshd's or the distro's is read)"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "{%") {
			continue
		}
		lines = append(lines, r.Replace(l))
	}
	conf := strings.Join(lines, "\n")
	require.NotContains(t, conf, "{{", "every value of the template is rendered")
	path := filepath.Join(dir, "recovery_sshd_config")
	require.NoError(t, os.WriteFile(path, []byte(conf), 0o644))

	out, err = exec.Command(sshd, "-t", "-f", path).CombinedOutput()
	if err != nil && strings.Contains(string(out), "rivilege separation") {
		t.Skipf("this machine's sshd lacks its privsep user or directory: %s", out)
	}
	require.NoError(t, err, "sshd -t: %s", out)
	out, err = exec.Command(sshd, "-T", "-f", path).CombinedOutput()
	require.NoError(t, err, "sshd -T: %s", out)
	got := strings.ToLower(string(out))
	var listen []string
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "listenaddress ") {
			listen = append(listen, l)
		}
	}
	assert.ElementsMatch(t, []string{"listenaddress 100.64.0.1:2022", "listenaddress [fd7a:115c:a1e0::1]:2022"}, listen, "the tailnet addresses only")
	for _, want := range []string{
		"\npasswordauthentication no\n",
		"\nkbdinteractiveauthentication no\n",
		"\npermitemptypasswords no\n",
		"\nauthenticationmethods publickey\n",
		"\nallowusers root\n",
		"\npubkeyacceptedalgorithms ssh-mldsa44-ed25519\n",
		"\nauthorizedkeysfile " + strings.ToLower(keys) + "\n",
	} {
		assert.Contains(t, got, want)
	}
	assert.Regexp(t, `(?m)^permitrootlogin (prohibit-password|without-password)$`, got)
	assert.NotContains(t, got, "/opt/nova")
	assert.NotContains(t, conf, "/opt/nova")
}
