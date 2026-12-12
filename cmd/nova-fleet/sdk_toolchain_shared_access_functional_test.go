//go:build functional

package main

import (
	"archive/tar"
	"compress/gzip"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sdk_toolchain_shared_access_functional_test.go: a shared SDK (nova_sdk_shared) is run by a runner login that owns none
// of it, so nothing the role installs may be closed to other logins. mini-m5, 2026-12-12: the extra .NET SDK's unpack
// (dotnet.yml) copied its mktemp stage's mode 0700 onto dotnet-10.0.403, and link.yml's readability check failed the run.

func writeTarGz(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	require.NoError(t, f.Close())
}

// The extra SDK lands in the dotnet directory, which keeps its mode: other logins still traverse it.
func TestFunctionalSDKDotnetMoreKeepsTheDotnetDirectoryOpen(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	sdk := filepath.Join(tmp, "sdk")
	home := filepath.Join(sdk, "dotnet-10.0.403")
	require.NoError(t, os.MkdirAll(filepath.Join(sdk, "dl"), 0o755))
	require.NoError(t, os.MkdirAll(home, 0o755))
	archive := filepath.Join(sdk, "dl", "dotnet-sdk-8.0.427-osx-arm64.tar.gz")
	writeTarGz(t, archive, map[string]string{"./sdk/8.0.427/dotnet.dll": "x", "./dotnet": "host", "./LICENSE.txt": "l"})

	task := runnerTask(t, taskFileOf(t, sdkToolchainRole+"/tasks/dotnet.yml"), "each missing SDK unpacked beside the dotnet directory's own")
	sh := asText(task["ansible.builtin.shell"].(map[string]any)["cmd"])
	for k, v := range map[string]string{
		"{{ sdk_dotnet_home | quote }}":                                          "'" + home + "'",
		"{{ (sdk_dir ~ '/.stage-dotnet-XXXXXX') | quote }}":                      "'" + sdk + "/.stage-dotnet-XXXXXX'",
		"{{ (sdk_dir ~ '/dl/' ~ (item[sdk_platform].url | basename)) | quote }}": "'" + archive + "'",
		"{{ item.version }}":                                                     "8.0.427",
	} {
		require.Contains(t, sh, k)
		sh = strings.ReplaceAll(sh, k, v)
	}
	require.NotContains(t, sh, "{{", "every variable of the script is given")
	out, err := exec.Command("/bin/bash", "-c", sh).CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Contains(t, string(out), "SDK-TOOLCHAIN-INSTALLED dotnet-sdk 8.0.427")

	st, err := os.Stat(home)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o005), st.Mode().Perm()&0o005, "the dotnet directory stays readable and traversable by other logins (it is %v)", st.Mode().Perm())
}

// checkModeExprs are link.yml's --check switches, rendered for a run (false) or a --check (true).
func renderCheckMode(sh string, check bool) string {
	for expr, vals := range map[string][2]string{
		"{{ '' if ansible_check_mode else ' -exec chmod o+rX {} +' }}": {" -exec chmod o+rX {} +", ""},
		"{{ 'WOULD-OPEN' if ansible_check_mode else 'OPENED' }}":       {"OPENED", "WOULD-OPEN"},
		"{{ 'WOULD-REMOVE' if ansible_check_mode else 'REMOVED' }}":    {"REMOVED", "WOULD-REMOVE"},
		"{{ '' if ansible_check_mode else 'rm -f \"$f\"' }}":           {`rm -f "$f"`, ""},
	} {
		v := vals[0]
		if check {
			v = vals[1]
		}
		sh = strings.ReplaceAll(sh, expr, v)
	}
	return sh
}

// linkScript is a link.yml task's script for the shared SDK at sdk, as a run or a --check renders it.
func linkScript(t *testing.T, task, sdk string, check bool) string {
	t.Helper()
	sh := asText(runnerTask(t, taskFileOf(t, sdkToolchainRole+"/tasks/link.yml"), task)["ansible.builtin.shell"])
	sh = renderCheckMode(sh, check)
	sh = strings.ReplaceAll(sh, "{{ (nova_shared_dir ~ '/sdk/bin') | quote }}", "'"+sdk+"/bin'")
	sh = strings.ReplaceAll(sh, "{{ (nova_shared_dir ~ '/sdk') | quote }}", "'"+sdk+"'")
	require.NotContains(t, sh, "{{", "every variable of the script is given")
	return sh
}

// link.yml opens what an installer left closed to other logins, naming each path, but never NuGet's user config or a
// credential-like file; --check only names them; the check after a run then finds nothing.
func TestFunctionalSDKSharedOpensWhatOthersCannotRead(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	sdk := filepath.Join(tmp, "sdk")
	makeTree(t, sdk, []string{"dotnet-home/.nuget/NuGet", "dotnet-10.0.403/sdk", "go1.26.10/bin", "tool-1/etc"},
		[]string{"dotnet-home/.nuget/NuGet/NuGet.Config", "dotnet-10.0.403/dotnet", "go1.26.10/bin/go", "tool-1/etc/credentials.json", "tool-1/etc/gh.token", "tool-1/.netrc"}, nil)
	require.NoError(t, filepath.WalkDir(sdk, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(p, 0o755)
	}))
	closed := map[string]fs.FileMode{
		"dotnet-home/.nuget/NuGet/NuGet.Config": 0o600,
		"tool-1/etc/credentials.json":           0o600,
		"tool-1/etc/gh.token":                   0o600,
		"tool-1/.netrc":                         0o600,
		"go1.26.10/bin/go":                      0o700,
		"dotnet-10.0.403":                       0o700,
	}
	for p, m := range closed {
		require.NoError(t, os.Chmod(filepath.Join(sdk, p), m))
	}
	const opener = "nothing in the shared SDK is closed to other logins"
	wantNamed := []string{filepath.Join(sdk, "dotnet-10.0.403"), filepath.Join(sdk, "go1.26.10/bin/go")}

	would := runScript(t, linkScript(t, opener, sdk, true))
	assert.ElementsMatch(t, prefixed("WOULD-OPEN ", wantNamed), would, "--check names what a run would open")
	st, err := os.Stat(filepath.Join(sdk, "dotnet-10.0.403"))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o700), st.Mode().Perm(), "--check changes nothing")

	opened := runScript(t, linkScript(t, opener, sdk, false))
	assert.ElementsMatch(t, prefixed("OPENED ", wantNamed), opened, "each path opened is named")
	for p, want := range map[string]fs.FileMode{
		"dotnet-10.0.403":                       0o705,
		"go1.26.10/bin/go":                      0o705,
		"dotnet-home/.nuget/NuGet/NuGet.Config": 0o600,
		"tool-1/etc/credentials.json":           0o600,
		"tool-1/etc/gh.token":                   0o600,
		"tool-1/.netrc":                         0o600,
	} {
		st, err := os.Stat(filepath.Join(sdk, p))
		require.NoError(t, err)
		assert.Equal(t, want, st.Mode().Perm(), "%s: a credential-like file is never opened", p)
	}
	assert.Empty(t, runScript(t, linkScript(t, opener, sdk, false)), "a second run opens nothing")

	// the check names the credential-like files it cannot read (the run fails on them by name); NuGet's is pruned
	left := runScript(t, linkScript(t, "everything in the shared SDK is readable by other logins", sdk, false))
	assert.ElementsMatch(t, []string{filepath.Join(sdk, "tool-1/etc/credentials.json"), filepath.Join(sdk, "tool-1/etc/gh.token"), filepath.Join(sdk, "tool-1/.netrc")}, left)
}

func prefixed(p string, xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = p + x
	}
	return out
}

// A dangling link in the shared SDK's bin is removed (named under --check, left there); a live one is kept.
func TestFunctionalSDKSharedRemovesDanglingBinLinks(t *testing.T) {
	t.Parallel()
	sdk := filepath.Join(t.TempDir(), "sdk")
	makeTree(t, sdk, []string{"bin", "go1.26.12/bin"}, []string{"go1.26.12/bin/go"},
		map[string]string{"bin/go": "../go1.26.12/bin/go", "bin/old": "../go1.26.10/bin/go"})
	const task = "no dangling link in the shared SDK's bin"
	old := filepath.Join(sdk, "bin/old")
	assert.Equal(t, []string{"WOULD-REMOVE " + old + " -> ../go1.26.10/bin/go"}, runScript(t, linkScript(t, task, sdk, true)))
	_, err := os.Lstat(old)
	require.NoError(t, err, "--check removes nothing")
	assert.Equal(t, []string{"REMOVED " + old + " -> ../go1.26.10/bin/go"}, runScript(t, linkScript(t, task, sdk, false)))
	_, err = os.Lstat(old)
	assert.True(t, os.IsNotExist(err), "the dangling link is gone")
	_, err = os.Stat(filepath.Join(sdk, "bin/go"))
	require.NoError(t, err, "a live link stays")
	assert.Empty(t, runScript(t, linkScript(t, task, sdk, false)))
}

// The runner login's check (github-runner's login tasks), run as this test's login on temp trees.
func TestFunctionalRunnerLoginSDKCheck(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"unix-login.yml", "macos-login.yml"} {
		sh := asText(runnerTask(t, roleTaskFile(t, file), "the runner login can run each command in the shared SDK, as that login")["ansible.builtin.shell"])
		runRunnerSDKCheck(t, file, sh)
	}
}

// runRunnerSDKCheck runs the check's script, as this test's login, on temp trees: an open bin passes, a closed one,
// an empty one, a dangling link and a command this login cannot execute are each named.
func runRunnerSDKCheck(t *testing.T, file, sh string) {
	t.Helper()
	run := func(bin string) []string {
		out, err := exec.Command("/bin/sh", "-c", strings.ReplaceAll(sh, "{{ (nova_shared_dir ~ '/sdk/bin') | quote }}", "'"+bin+"'")).CombinedOutput()
		require.NoError(t, err, "%s: %s", file, out)
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	tmp := t.TempDir()
	tool := filepath.Join(tmp, "go1.26.12", "go")
	require.NoError(t, os.MkdirAll(filepath.Dir(tool), 0o755))
	require.NoError(t, os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755))

	open := filepath.Join(tmp, "open")
	require.NoError(t, os.Mkdir(open, 0o755))
	require.NoError(t, os.Symlink(tool, filepath.Join(open, "go")))
	assert.Equal(t, []string{"CHECKED 1"}, run(open), "%s: an open bin passes", file)

	empty := filepath.Join(tmp, "empty")
	require.NoError(t, os.Mkdir(empty, 0o755))
	assert.Equal(t, []string{"EMPTY " + empty, "CHECKED 0"}, run(empty), "%s: nothing to check is not a pass", file)

	dangling := filepath.Join(tmp, "dangling")
	require.NoError(t, os.Mkdir(dangling, 0o755))
	require.NoError(t, os.Symlink(filepath.Join(tmp, "gone", "go"), filepath.Join(dangling, "go")))
	assert.Equal(t, []string{"DANGLING " + filepath.Join(dangling, "go") + " -> " + filepath.Join(tmp, "gone", "go") + " (gone, or closed to this login)", "CHECKED 1"}, run(dangling), file)

	plain := filepath.Join(tmp, "plain")
	require.NoError(t, os.Mkdir(plain, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(plain, "noexec"), []byte("x"), 0o644))
	assert.Equal(t, []string{"CLOSED " + filepath.Join(plain, "noexec"), "CHECKED 1"}, run(plain), "%s: a plain file is named once, without an arrow", file)

	if os.Geteuid() == 0 {
		return // root reads and enters a closed directory; the rest needs an ordinary login
	}
	closed := filepath.Join(tmp, "closed")
	require.NoError(t, os.Mkdir(closed, 0o755))
	require.NoError(t, os.Symlink(tool, filepath.Join(closed, "go")))
	require.NoError(t, os.Chmod(closed, 0o000))
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	assert.Equal(t, []string{"CLOSED " + closed}, run(closed), "%s: a bin this login cannot enter fails, not CHECKED 0", file)
}

