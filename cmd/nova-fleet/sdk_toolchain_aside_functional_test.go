//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sdk_toolchain_aside_functional_test.go runs aside.yml's scripts and link.yml's SHARE-HELD move on temp trees, under
// /bin/sh, with the role's variables put in as the play quotes them or passes them as arguments.

func asideScriptVar(t *testing.T, file, task, name string) string {
	t.Helper()
	v, _ := runnerTask(t, taskFileOf(t, sdkToolchainRole+"/tasks/"+file), task)["vars"].(map[string]any)
	sh := asText(v[name])
	require.NotEmpty(t, sh)
	require.NotContains(t, sh, "{{", "the script takes its values as arguments")
	return sh
}

func runShArgs(t *testing.T, sh string, args ...string) ([]string, error) {
	t.Helper()
	out, err := exec.Command("/bin/sh", append([]string{"-c", sh, "sh"}, args...)...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if text == "" {
		return nil, err
	}
	return strings.Split(text, "\n"), err
}

func TestFunctionalSDKAsideNamesHandEntriesAndThePlaysOwn(t *testing.T) {
	t.Parallel()
	sdk := filepath.Join(t.TempDir(), "sdk")
	makeTree(t, sdk,
		[]string{"bin", "dl", "go1.26.10/bin", "rustup-1.29.1", "cargo-fuzz-0.13.1", "playwright-1.64.1", "go1.26.6", "ruby-4.0.9.broken-20261126T021123Z"},
		[]string{"env.sh", "env.sh.123.2026-11-10@03:56:50~", "playwright.env", ".hidden", ".gomodcache-schema.stage-ab12",
			".coursier-schema.old-20261130T000000Z-1", ".other.stage-x"},
		map[string]string{"llvm": "llvm-22.1.8", "jazzerjs": "/home/nova/sdk/jazzerjs-4.0.0"})
	sh := sdkToolchainScript(t, "aside.yml", "what the shared SDK holds that no pin names", map[string]string{
		"{{ (' ' ~ (sdk_managed | join(' ')) ~ ' ') | quote }}": " bin dl env.sh dotnet-home go1.26.10 llvm rustup-1.29.1 cargo-fuzz-0.13.1 ",
		"{{ sdk_dir | quote }}":                                 sdk,
		sdkKeptExpr:                                             sdkKept,
	})
	got := runScript(t, sh)
	assert.ElementsMatch(t, []string{
		"HAND playwright-1.64.1", "HAND go1.26.6", "HAND playwright.env", "HAND .hidden", "HAND jazzerjs", "HAND .other.stage-x",
		"OWN ruby-4.0.9.broken-20261126T021123Z", "OWN env.sh.123.2026-11-10@03:56:50~",
		"OWN .gomodcache-schema.stage-ab12", "OWN .coursier-schema.old-20261130T000000Z-1",
	}, got, "a dangling link is named; a managed short name (llvm) is not; a kept entry's leftover is trial-assets' own")
}

func TestFunctionalSDKAsideMovesEachEntryAndNeverOverwrites(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the script runs GNU stat and mv -T; the shared SDK is Linux only")
	}
	tmp := t.TempDir()
	sdk, aside := filepath.Join(tmp, "sdk"), filepath.Join(tmp, "aside")
	makeTree(t, sdk, []string{"kani-0.63.0/bin", "go1.26.10"}, []string{"kani-0.63.0/bin/kani", "playwright.env"},
		map[string]string{"playwright": "/home/nova/sdk/playwright-1.64.1"})
	sh := asideScriptVar(t, "aside.yml", "each entry is moved aside under its own name", "sdk_aside_script")
	got, err := runShArgs(t, sh, sdk, aside, "kani-0.63.0", "playwright.env", "playwright")
	require.NoError(t, err, "%v", got)
	assert.Equal(t, []string{"MOVED kani-0.63.0", "MOVED playwright.env", "MOVED playwright"}, got)
	assert.FileExists(t, filepath.Join(aside, "kani-0.63.0/bin/kani"))
	l, err := os.Readlink(filepath.Join(aside, "playwright"))
	require.NoError(t, err)
	assert.Equal(t, "/home/nova/sdk/playwright-1.64.1", l, "a link is moved as a link")
	assert.DirExists(t, filepath.Join(sdk, "go1.26.10"), "what was not named stays")
	st, err := os.Stat(aside)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), st.Mode().Perm())

	// something already there: nothing at all is moved
	makeTree(t, sdk, []string{"kani-0.63.0", "zig-0.17.1"}, nil, nil)
	got, err = runShArgs(t, sh, sdk, aside, "zig-0.17.1", "kani-0.63.0")
	require.Error(t, err)
	assert.Contains(t, strings.Join(got, "\n"), "is in the way")
	assert.DirExists(t, filepath.Join(sdk, "zig-0.17.1"))
	assert.NoDirExists(t, filepath.Join(aside, "zig-0.17.1"))
}

func TestFunctionalSDKShareHeldMoveKeepsEachPath(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the script runs GNU mv -T; the shared SDK is Linux only")
	}
	tmp := t.TempDir()
	own, aside := filepath.Join(tmp, "sdk"), filepath.Join(tmp, "aside")
	makeTree(t, own, []string{"rustup-1.29.1/toolchains/stable/lib", "opam/default/lib/extra", "go1.26.6/bin"}, []string{"go1.26.6/bin/go"}, nil)
	sh := asideScriptVar(t, "link.yml", "what the old SDK holds that the shared one lacks is moved aside (nova_sdk_aside_dir)", "sdk_share_aside_script")
	got, err := runShArgs(t, sh, own, aside, "rustup-1.29.1/toolchains/stable", "opam/default/lib/extra", "go1.26.6")
	require.NoError(t, err, "%v", got)
	assert.Len(t, got, 3)
	assert.DirExists(t, filepath.Join(aside, "rustup-1.29.1/toolchains/stable/lib"))
	assert.DirExists(t, filepath.Join(aside, "opam/default/lib/extra"))
	assert.FileExists(t, filepath.Join(aside, "go1.26.6/bin/go"))
	assert.DirExists(t, filepath.Join(own, "rustup-1.29.1/toolchains"), "only the named path moves")
	assert.NoDirExists(t, filepath.Join(own, "rustup-1.29.1/toolchains/stable"))
}

// sdk-toolchain --check over a shared SDK where trial-assets has run: the play itself (not one script of it) passes,
// with each nova_sdk_kept entry and its lock (.<name>.lock) counted as its own, and still fails a hand entry. The
// SDK pins two tools (go and node, which the role looks up by name), present, so nothing is fetched; the shared SDK is a temporary directory of the login's.
func TestFunctionalSDKToolchainCheckKeepsTheTrialCachesAndLocks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("a shared SDK is x86_64 Linux only")
	}
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", tmp).Run() })
	shared := filepath.Join(tmp, "opt-nova")
	sdk := filepath.Join(shared, "sdk")
	makeTree(t, sdk, []string{"bin", "dl", "go-1.0/bin", "node-1.0/bin", "gomodcache-schema/cache", "coursier-schema/https"},
		[]string{"go-1.0/bin/go", "node-1.0/bin/node", "env.sh", ".gomodcache-schema.lock", ".coursier-schema.lock"}, nil)
	require.NoError(t, os.Symlink(sdk, filepath.Join(tmp, "sdk"))) // nova_sdk_dir already names the shared SDK
	// readable by every login and writable by none other, as the shared SDK's own checks want it
	require.NoError(t, exec.Command("chmod", "-R", "a+rX,go-w", shared).Run())
	vars := filepath.Join(tmp, "vars.json")
	require.NoError(t, os.WriteFile(vars, []byte(`{
  "nova_sdk_shared": true, "nova_shared_dir": "`+shared+`", "nova_sdk_dir": "`+tmp+`/sdk", "nova_sdk_shell_rc": false,
  "nova_sdk_tools": [
    {"name": "go", "version": "1.0", "dir": "go-1.0", "probe": "bin/go", "links": ["bin/go"],
     "linux": {"url": "https://example.invalid/go-1.0.tar.gz", "sha256": "`+strings.Repeat("0", 64)+`"}},
    {"name": "node", "version": "1.0", "dir": "node-1.0", "probe": "bin/node", "links": ["bin/node"],
     "linux": {"url": "https://example.invalid/node-1.0.tar.gz", "sha256": "`+strings.Repeat("0", 64)+`"}}],
  "nova_sdk_rustup": {"version": "0"}, "nova_sdk_cargo_tools": [], "nova_sdk_dotnet_more": []
}`), 0o600))
	inv := filepath.Join(tmp, "hosts.ini")
	require.NoError(t, os.WriteFile(inv, []byte("[runner]\nlocalhost ansible_connection=local ansible_python_interpreter=auto_silent\n"), 0o600))
	check := func() (string, error) {
		cmd := exec.Command("ansible-playbook", "-i", inv, filepath.Join(fleet, "sdk-toolchain.yml"), "--check", "-e", "@"+vars)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(tmp, "ansible-local"),
			"ANSIBLE_REMOTE_TMP="+filepath.Join(tmp, "ansible-remote"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := check()
	require.NoError(t, err, out)
	assert.NotContains(t, out, "SDK-TOOLCHAIN UNPINNED")
	assert.Contains(t, out, "SDK-TOOLCHAIN host=localhost platform=linux tools=2 present=2 would-install=0")

	// the check is live: a hand entry beside them still fails the run, naming it alone
	require.NoError(t, os.Mkdir(filepath.Join(sdk, "handmade"), 0o755))
	out, err = check()
	assert.Error(t, err)
	assert.Regexp(t, `SDK-TOOLCHAIN UNPINNED host=localhost: \S+ holds handmade, which no pin names`, out)
}
