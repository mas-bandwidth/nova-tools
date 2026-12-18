//go:build functional && fleetplay && darwin

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// On a Mac, without root: the LaunchDaemon renders to a plist plutil accepts, with the login, its config copy and the
// PATH; the login script in check mode (DRY=1) reads the directory only, says what it would create and creates nothing.
func TestFunctionalForgejoRunnerDarwin(t *testing.T) {
	t.Parallel()
	const darwin = forgejoRole + "/tasks/darwin.yml"
	dir := t.TempDir()
	src, err := filepath.Abs(forgejoRole + "/templates/runner.plist.j2")
	require.NoError(t, err)
	dest := filepath.Join(dir, "com.nova.nova-forgejo-rgd.plist")
	render := roleTask(t, darwin, "Install the LaunchDaemon")
	delete(render, "become")
	args := render["ansible.builtin.template"].(map[string]any)
	args["src"], args["dest"] = src, dest
	delete(args, "owner")
	delete(args, "group")
	defaults, err := os.ReadFile(forgejoRole + "/defaults/main.yml")
	require.NoError(t, err)
	vars := map[string]any{}
	require.NoError(t, yaml.Unmarshal(defaults, &vars))
	delete(vars, "ansible_become_exe")
	vars["fj_unit"], vars["forgejo_runner_instance"], vars["forgejo_runner_per_commit_seconds"] = "nova-forgejo-rgd", "rgd", 120
	// a uid no user or group holds, and a login name nobody has
	ids, err := exec.Command("dscl", ".", "-list", "/Users", "UniqueID").Output()
	require.NoError(t, err)
	gids, err := exec.Command("dscl", ".", "-list", "/Groups", "PrimaryGroupID").Output()
	require.NoError(t, err)
	held := map[string]bool{}
	for _, line := range strings.Split(string(ids)+string(gids), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			held[f[1]] = true
		}
	}
	uid := 0
	for i := 499; i >= 400 && uid == 0; i-- {
		if !held[strconv.Itoa(i)] {
			uid = i
		}
	}
	require.NotZero(t, uid)
	login := roleTask(t, darwin, "The runner login")
	delete(login, "become")
	login["environment"] = map[string]any{"FJ_LOGIN": "nova-forgejo-zz-test", "FJ_UID": strconv.Itoa(uid), "DRY": "1"}
	play := []map[string]any{{"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars,
		"tasks": []map[string]any{render, login}}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	file := filepath.Join(dir, "darwin.yml")
	require.NoError(t, os.WriteFile(file, b, 0o600))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "one,", "-v", file)
	cmd.Env = append(os.Environ(), "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_NOCOLOR=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	for _, want := range []string{"CHANGED /Groups/nova-forgejo-zz-test created", "CHANGED /Users/nova-forgejo-zz-test created",
		"CHANGED /Users/nova-forgejo-zz-test IsHidden=1", "CHANGED /Users/nova-forgejo-zz-test UserShell=/usr/bin/false",
		"CHANGED home /Users/nova-forgejo-zz-test created"} {
		require.Contains(t, string(out), want)
	}
	require.Error(t, exec.Command("dscl", ".", "-read", "/Users/nova-forgejo-zz-test", "RecordName").Run(), "DRY=1 creates nothing")
	_, err = os.Stat("/Users/nova-forgejo-zz-test")
	require.ErrorIs(t, err, os.ErrNotExist)
	lint, err := exec.Command("plutil", "-lint", dest).CombinedOutput()
	require.NoError(t, err, string(lint))
	plist, err := exec.Command("plutil", "-convert", "json", "-o", "-", dest).Output()
	require.NoError(t, err)
	for _, want := range []string{`"UserName":"nova-forgejo-rgd"`, `"Label":"com.nova.nova-forgejo-rgd"`,
		`"FORGEJO_RUNNER_PER_COMMIT_LIMIT":"120s"`, `"Nice":5`, `"\/Users\/nova-forgejo-rgd\/runner.yml"`} {
		require.Contains(t, string(plist), want)
	}
}

// TestFunctionalForgejoRunnerToolchain: the toolchain script, as the current user (no root, so no sudo -u): DRY=1
// installs nothing; an archive whose digest differs is refused before it is unpacked; the pinned one is unpacked into
// dest with its marker and its check run; a second run sees the marker and changes nothing.
func TestFunctionalForgejoRunnerToolchain(t *testing.T) {
	t.Parallel()
	script := asText(roleTask(t, forgejoRole+"/tasks/toolchains.yml", "Install the pinned toolchains")["ansible.builtin.shell"])
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	src := filepath.Join(dir, "src")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "bin"), 0o755))
	require.NoError(t, os.MkdirAll(home, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(src, "bin", "tool"), []byte("#!/bin/sh\necho tool 2026.20\n"), 0o755))
	archive := filepath.Join(dir, "tool.tar.gz")
	tarOut, err := exec.Command("tar", "-czf", archive, "-C", src, ".").CombinedOutput()
	require.NoError(t, err, string(tarOut))
	b, err := os.ReadFile(archive)
	require.NoError(t, err)
	sum := sha256.Sum256(b)
	pin := hex.EncodeToString(sum[:])
	run := func(sha, dry string) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = "/"
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "FJ_LOGIN=nobody-test", "FJ_DEST=tools/tool/2026.20",
			"FJ_URL=file://" + archive, "FJ_SHA=" + sha, "FJ_CHECK=bin/tool --version", "FJ_PROTO=file", "DRY=" + dry}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	dest := filepath.Join(home, "tools", "tool", "2026.20")
	out, err := run(pin, "1")
	require.NoError(t, err, out)
	require.Contains(t, out, "CHANGED tools/tool/2026.20")
	_, err = os.Stat(dest)
	require.ErrorIs(t, err, os.ErrNotExist, "DRY=1 installs nothing")
	out, err = run(strings.Repeat("0", 64), "0")
	require.Error(t, err, out)
	require.Contains(t, out, "MISMATCH")
	_, err = os.Stat(dest)
	require.ErrorIs(t, err, os.ErrNotExist, "a wrong digest is never unpacked")
	out, err = run(pin, "0")
	require.NoError(t, err, out)
	require.Contains(t, out, "CHECK tools/tool/2026.20: tool 2026.20")
	require.True(t, strings.HasSuffix(strings.TrimSpace(out), "DONE"), out)
	marker, err := os.ReadFile(filepath.Join(dest, ".nova-toolchain-sha256"))
	require.NoError(t, err)
	require.Equal(t, pin+"\n", string(marker))
	out, err = run(pin, "0")
	require.NoError(t, err, out)
	require.Contains(t, out, "OK tools/tool/2026.20")
	require.NotContains(t, out, "CHANGED")
	left, err := filepath.Glob(filepath.Join(home, "tools", "tool", ".stage.*"))
	require.NoError(t, err)
	require.Empty(t, left)
}
