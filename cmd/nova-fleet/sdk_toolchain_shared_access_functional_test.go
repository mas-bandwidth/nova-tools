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
		"{{ sdk_dotnet_home | quote }}":                                                     "'" + home + "'",
		"{{ (sdk_dir ~ '/.stage-dotnet-XXXXXX') | quote }}":                                 "'" + sdk + "/.stage-dotnet-XXXXXX'",
		"{{ (sdk_dir ~ '/dl/' ~ (item[sdk_platform].url | basename)) | quote }}":            "'" + archive + "'",
		"{{ item.version }}":                                                                "8.0.427",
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

// link.yml opens what an installer left closed to other logins, but never NuGet's user config; the check after it
// then finds nothing.
func TestFunctionalSDKSharedOpensWhatOthersCannotRead(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	sdk := filepath.Join(tmp, "sdk")
	makeTree(t, sdk, []string{"dotnet-home/.nuget/NuGet", "dotnet-10.0.403/sdk", "go1.26.10/bin"},
		[]string{"dotnet-home/.nuget/NuGet/NuGet.Config", "dotnet-10.0.403/dotnet", "go1.26.10/bin/go"}, nil)
	require.NoError(t, filepath.WalkDir(sdk, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return os.Chmod(p, 0o755)
	}))
	nuget := filepath.Join(sdk, "dotnet-home/.nuget/NuGet/NuGet.Config")
	require.NoError(t, os.Chmod(nuget, 0o600))
	require.NoError(t, os.Chmod(filepath.Join(sdk, "go1.26.10/bin/go"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(sdk, "dotnet-10.0.403"), 0o700))
	vars := map[string]string{"{{ (nova_shared_dir ~ '/sdk') | quote }}": sdk}

	opened := runScript(t, sdkToolchainScript(t, "link.yml", "nothing in the shared SDK is closed to other logins", vars))
	assert.ElementsMatch(t, []string{filepath.Join(sdk, "dotnet-10.0.403"), filepath.Join(sdk, "go1.26.10/bin/go")}, opened, "what was closed is named")
	for p, want := range map[string]fs.FileMode{
		filepath.Join(sdk, "dotnet-10.0.403"):  0o705,
		filepath.Join(sdk, "go1.26.10/bin/go"): 0o705,
		nuget:                                   0o600,
	} {
		st, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, want, st.Mode().Perm(), p)
	}
	assert.Empty(t, runScript(t, sdkToolchainScript(t, "link.yml", "everything in the shared SDK is readable by other logins", vars)), "the check then passes")
	assert.Empty(t, runScript(t, sdkToolchainScript(t, "link.yml", "nothing in the shared SDK is closed to other logins", vars)), "a second run opens nothing")
}
