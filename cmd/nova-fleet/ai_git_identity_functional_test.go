//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The git-identity.sh script, run for real (README "ai-logins", "Git identity"): it sets user.name and user.email
// alone, says what it would change in check mode, changes nothing on a second run and refuses a linked file.

func TestAIGitIdentityScript(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	me, err := user.Current()
	require.NoError(t, err)
	home := t.TempDir()
	script, err := filepath.Abs(aiLoginsRole + "/files/git-identity.sh")
	require.NoError(t, err)
	run := func(mode string) string {
		out, err := exec.Command("/bin/sh", script, home, me.Username, "Stella", "stella@robotgamedevelopers.ai", mode).CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Someone\n\temail = someone@example.invalid\n[core]\n\teditor = vi\n"), 0o600))

	assert.Equal(t, "GIT-IDENTITY "+me.Username+"=stella@robotgamedevelopers.ai would-change (was someone@example.invalid)", run("check"))
	b, err := os.ReadFile(filepath.Join(home, ".gitconfig"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "someone@example.invalid", "check mode writes nothing")

	assert.Equal(t, "GIT-IDENTITY "+me.Username+"=stella@robotgamedevelopers.ai changed (was someone@example.invalid)", run("write"))
	assert.Equal(t, "GIT-IDENTITY "+me.Username+"=stella@robotgamedevelopers.ai unchanged", run("write"))

	ident, err := exec.Command("git", "config", "--file", filepath.Join(home, ".gitconfig"), "--get", "core.editor").Output()
	require.NoError(t, err)
	assert.Equal(t, "vi", strings.TrimSpace(string(ident)), "every other line is left")
	cmd := exec.Command("git", "var", "GIT_AUTHOR_IDENT")
	cmd.Dir = home
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "EMAIL=") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(out), "Stella <stella@robotgamedevelopers.ai> "), string(out))

	link := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(home, ".gitconfig"), filepath.Join(link, ".gitconfig")))
	out, err = exec.Command("/bin/sh", script, link, me.Username, "Stella", "stella@robotgamedevelopers.ai", "write").CombinedOutput()
	assert.Error(t, err)
	assert.Contains(t, string(out), "GIT-IDENTITY-LINK")

	// a home that is itself a link is refused too, and nothing is written where it points (cold review, finding 3)
	target := t.TempDir()
	linkedHome := filepath.Join(t.TempDir(), "home")
	require.NoError(t, os.Symlink(target, linkedHome))
	out, err = exec.Command("/bin/sh", script, linkedHome, me.Username, "Stella", "stella@robotgamedevelopers.ai", "write").CombinedOutput()
	assert.Error(t, err)
	assert.Contains(t, string(out), "GIT-IDENTITY-LINK")
	_, statErr := os.Stat(filepath.Join(target, ".gitconfig"))
	assert.True(t, os.IsNotExist(statErr), "nothing written through the linked home")
}

// Third cold review: git-identity.sh reads and writes as the login and never chowns or chmods as root (a hard link to a
// root file, renamed into ~/.gitconfig in mid-run on macOS, would otherwise be handed to the login); a FIFO is refused
// before any read could hang; and each guard, taken out of a copy of the script, lets its harm through.
func TestAIGitIdentityScriptGuards(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	me, err := user.Current()
	require.NoError(t, err)
	script, err := filepath.Abs(aiLoginsRole + "/files/git-identity.sh")
	require.NoError(t, err)
	src, err := os.ReadFile(script)
	require.NoError(t, err)
	var code []string
	for _, l := range strings.Split(string(src), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			code = append(code, l)
		}
	}
	assert.NotContains(t, strings.Join(code, "\n"), "chown", "root never hands a file to the login")
	mutant := func(t *testing.T, cut string) string {
		require.Equal(t, 1, strings.Count(string(src), cut), "the guard is in the script: %q", cut)
		p := filepath.Join(t.TempDir(), "git-identity.sh")
		require.NoError(t, os.WriteFile(p, []byte(strings.Replace(string(src), cut, ":", 1)), 0o755))
		return p
	}
	run := func(script, home string, env ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", script, home, me.Username, "Stella", "stella@robotgamedevelopers.ai", "write")
		cmd.Env = append(os.Environ(), env...)
		// its own process group, all of it killed at the deadline: a git hung on a FIFO must not outlive the test
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 2 * time.Second
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return "TIMEOUT", ctx.Err()
		}
		return string(out), err
	}
	const homeCheck = `if [ -L "$home" ]; then echo "GIT-IDENTITY-LINK $login: $home is a link; nothing was written"; exit 1; fi`
	const fifoCheck = `if [ -e "$f" ] && [ ! -f "$f" ]; then echo "GIT-IDENTITY-NOT-A-FILE $login: $f is not a plain file; nothing was written"; exit 1; fi`

	t.Run("a FIFO is refused at once, and without the check the read hangs", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		require.NoError(t, syscall.Mkfifo(filepath.Join(home, ".gitconfig"), 0o600))
		out, err := run(script, home)
		require.Error(t, err)
		assert.Contains(t, out, "GIT-IDENTITY-NOT-A-FILE")
		out, _ = run(mutant(t, fifoCheck), home)
		assert.Equal(t, "TIMEOUT", out)
	})
	t.Run("a linked home is refused, and without the check it is written through", func(t *testing.T) {
		t.Parallel()
		target := t.TempDir()
		home := filepath.Join(t.TempDir(), "home")
		require.NoError(t, os.Symlink(target, home))
		out, err := run(script, home)
		require.Error(t, err)
		assert.Contains(t, out, "GIT-IDENTITY-LINK")
		assert.NoFileExists(t, filepath.Join(target, ".gitconfig"))
		_, _ = run(mutant(t, homeCheck), home)
		assert.FileExists(t, filepath.Join(target, ".gitconfig"), "without the check the write goes through the link")
	})
	t.Run("every read and write goes through runuser as the login", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		bin := t.TempDir()
		log := filepath.Join(bin, "runuser.log")
		require.NoError(t, os.WriteFile(filepath.Join(bin, "runuser"), []byte("#!/bin/sh\necho \"$*\" >> "+log+"\n[ \"$1\" = -u ] && [ \"$3\" = -- ] || exit 9\nshift 3\nexec \"$@\"\n"), 0o755))
		out, err := run(script, home, "GIT_IDENTITY_FORCE_AS=1", "PATH="+bin+":"+os.Getenv("PATH"))
		require.NoError(t, err, out)
		b, err := os.ReadFile(log)
		require.NoError(t, err)
		f := filepath.Join(home, ".gitconfig")
		for _, want := range []string{"-u " + me.Username + " -- git config --file " + f + " --get user.name",
			"-u " + me.Username + " -- git config --file " + f + " user.email stella@robotgamedevelopers.ai",
			"-u " + me.Username + " -- chmod 0644 " + f} {
			assert.Contains(t, string(b), want)
		}
	})
}
