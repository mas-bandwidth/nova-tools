//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TypeScript 7's build adds the native compiler's package and @types/node after its directory is in place, so an
// install cut short there still has node_modules/.bin/tsc, the probe. Its run probe, run as the role runs it (bash, in
// the directory, with $dest), passes only for a complete prefix: each failure below is reported broken, so the next run
// moves it aside and installs it again rather than adopting it.
func TestFunctionalSDKTypeScriptRunProbeRefusesAnInstallCutShort(t *testing.T) {
	t.Parallel()
	native := map[string]string{"darwin/arm64": "darwin-arm64", "linux/amd64": "linux-x64"}[runtime.GOOS+"/"+runtime.GOARCH]
	if native == "" {
		t.Skipf("no native TypeScript pin for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	tool := sdkToolNamed(t, readSDKDefaults(t), "typescript-native")
	require.NotEmpty(t, tool.Run, "typescript-native has a run probe")
	sums := map[string]string{
		"darwin-arm64": "sha512-gowzar9MwS/aRWp6f3a4KUqzRjAZjOsmGNCM6LcTgXum+dBfgsBVMN+AgvOCCbguXyick6LJhpBszxMebJ8syA==",
		"linux-x64":    "sha512-EYdf2cNg7rgCWJnxCdJ+F3V39O8ihb37eHAu1LK8oAFizgTQbPOK7zHHXbPt8rX24COqODXeI3sIf0fCXG7H/A==",
	}
	const typesNode = "sha512-uUyQ2XLEz+EXh34lmS3GhKrkqn/8FU7KUiKRpk347At2bmnMVWss45yz8b4FG/tUtmV1tV/+TVkITItPROyeeQ=="
	lock := func(entries ...[2]string) string {
		s := "{\n  \"packages\": {\n"
		for _, e := range entries {
			s += "    \"node_modules/" + e[0] + "\": {\n      \"integrity\": \"" + e[1] + "\"\n    },\n"
		}
		return s + "    \"\": {}\n  }\n}\n"
	}
	full := lock([2]string{"@typescript/typescript-" + native, sums[native]}, [2]string{"@types/node", typesNode})
	for _, c := range []struct {
		name               string
		nativeDir, typesTo bool
		lock               string
		ok                 bool
	}{
		{"complete", true, true, full, true},
		{"@types/node never installed", true, false, lock([2]string{"@typescript/typescript-" + native, sums[native]}), false},
		{"@types/node unpacked, not in the lock", true, true, lock([2]string{"@typescript/typescript-" + native, sums[native]}), false},
		{"native package missing", false, true, full, false},
		{"native package at another integrity", true, true, lock([2]string{"@typescript/typescript-" + native, "sha512-other"}, [2]string{"@types/node", typesNode}), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dest := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dest, "node_modules/.bin"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dest, "node_modules/.bin/tsc"), []byte("#!/bin/sh\n"), 0o755))
			if c.nativeDir {
				require.NoError(t, os.MkdirAll(filepath.Join(dest, "node_modules/@typescript/typescript-"+native), 0o755))
			}
			if c.typesTo {
				require.NoError(t, os.MkdirAll(filepath.Join(dest, "node_modules/@types/node"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dest, "node_modules/@types/node/package.json"), []byte("{}\n"), 0o644))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dest, "package-lock.json"), []byte(c.lock), 0o644))
			out, err := exec.Command("/bin/bash", "-c", "cd \"$1\" && dest=\"$1\" && "+tool.Run, "bash", dest).CombinedOutput()
			if c.ok {
				assert.NoError(t, err, "%s", out)
			} else {
				assert.Error(t, err, "an install cut short is broken: %s", out)
			}
		})
	}
}
