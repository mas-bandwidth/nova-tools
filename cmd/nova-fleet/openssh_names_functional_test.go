//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openssh_names_functional_test.go runs openssh.yml's "names an algorithm the client does not know" shell as it is in
// the play, against homes in a temp dir (a fake getent lists them) and the ssh on this machine's PATH as the client.
// The play runs it as root on files the AIs own (ssh-names.yml writes them as the login), so a planted Match exec must
// never run: the file is read as text, never given to ssh. Cold review of the 2026-12-17 drift series.
func TestFunctionalOpenSSHNamesUnreadNeverRunsTheFile(t *testing.T) {
	t.Parallel()
	client, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh client on this machine")
	}
	_, byName, _ := opensshOrder(t)
	task := byName["each login whose fleet ssh config names an algorithm the client in /usr/local/bin does not know"]
	require.NotNil(t, task)
	script := asText(task["ansible.builtin.shell"])

	dir := t.TempDir()
	marker := filepath.Join(dir, "MATCH-EXEC-RAN")
	home := func(name, conf string) string {
		h := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Join(h, ".ssh", "config.d"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(h, ".ssh", "config.d", "nova-fleet"), []byte(conf), 0o600))
		return h
	}
	evil := home("evil", "Match exec \"touch "+marker+"\"\n  PubkeyAcceptedAlgorithms +ssh-mldsa44-ed25519@openssh.com\n"+
		"Host amd-2 amd-2.example\n  HostKeyAlgorithms ^ssh-mldsa44-ed25519@openssh.com\n  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com\n")
	good := home("good", "Host amd-2 amd-2.example\n  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com\n"+
		"  Ciphers=aes256-gcm@openssh.com,chacha20-poly1305@openssh.com\nHost *\n  HostKeyAlgorithms ^ssh-ed25519\n")
	linked := filepath.Join(dir, "linked")
	require.NoError(t, os.MkdirAll(filepath.Join(linked, ".ssh", "config.d"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(evil, ".ssh", "config.d", "nova-fleet"), filepath.Join(linked, ".ssh", "config.d", "nova-fleet")))
	// a linked ~/.ssh and a linked config.d (cold review, second round, finding 10)
	linkedSSH := filepath.Join(dir, "linkedssh")
	require.NoError(t, os.MkdirAll(linkedSSH, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(evil, ".ssh"), filepath.Join(linkedSSH, ".ssh")))
	linkedD := filepath.Join(dir, "linkedd")
	require.NoError(t, os.MkdirAll(filepath.Join(linkedD, ".ssh"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(evil, ".ssh", "config.d"), filepath.Join(linkedD, ".ssh", "config.d")))

	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	// The client is this machine's ssh, less ML-DSA: OpenSSH 10.6 (macOS 27's /usr/bin/ssh) knows
	// ssh-mldsa44-ed25519, so the real list alone would leave evil's line unnamed. Only -Q goes through; any
	// other call is recorded, so the file is never given to a client either.
	clientRan := filepath.Join(dir, "CLIENT-RAN")
	wrapper := filepath.Join(bin, "ssh-less-mldsa")
	require.NoError(t, os.WriteFile(wrapper, []byte("#!/bin/sh\nif [ \"$1\" = -Q ] && [ $# -eq 2 ]; then\n  '"+client+
		"' -Q \"$2\" | grep -v '^ssh-mldsa44-ed25519'\n  exit 0\nfi\ntouch '"+clientRan+"'\nexit 1\n"), 0o755))
	passwd := "evil:x:2001:2001::" + evil + ":/bin/sh\ngood:x:2002:2002::" + good + ":/bin/sh\nlinked:x:2003:2003::" + linked + ":/bin/sh\nlinkedssh:x:2005:2005::" + linkedSSH + ":/bin/sh\nlinkedd:x:2006:2006::" + linkedD + ":/bin/sh\nnohome:x:2004:2004::" + filepath.Join(dir, "none") + ":/bin/sh\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "getent"), []byte("#!/bin/sh\ncat <<'P'\n"+passwd+"P\n"), 0o755))

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "NOVA_SSH_CLIENT="+wrapper, "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	assert.Equal(t, []string{
		"evil: ssh-mldsa44-ed25519@openssh.com",
		"linked: " + filepath.Join(linked, ".ssh", "config.d", "nova-fleet") + " is a link (not read; remove it, then run ssh-names)",
		"linkedssh: " + filepath.Join(linkedSSH, ".ssh") + " is a link (not read; remove it, then run ssh-names)",
		"linkedd: " + filepath.Join(linkedD, ".ssh", "config.d") + " is a link (not read; remove it, then run ssh-names)",
	}, lines, "the retired name for its login, and each link named, never read through")
	_, statErr := os.Stat(marker)
	assert.True(t, os.IsNotExist(statErr), "the planted Match exec ran: the file was given to ssh")
	_, statErr = os.Stat(clientRan)
	assert.True(t, os.IsNotExist(statErr), "the client was run for more than -Q")
}
