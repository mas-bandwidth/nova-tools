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

// sdk_toolchain_env_functional_test.go renders the sdk-toolchain role's env.sh and java-home.sh through ansible-core's
// templar on localhost, with the role's defaults as the play reads them, once as each platform the role installs on
// (sdk_platform and sdk_dir given as the role sets them), and sources each under /bin/sh with a JDK's java in place
// (sdk_toolchain_play_test.go is the structural half).

const sdkEnvRenderPlay = `- hosts: localhost
  connection: local
  gather_facts: true
  gather_subset: [min]
  vars_files: ["{{ fleet }}/roles/sdk-toolchain/defaults/main.yml"]
  tasks:
    - ansible.builtin.copy:
        content: "{{ lookup('ansible.builtin.template', fleet ~ '/roles/sdk-toolchain/templates/' ~ item ~ '.j2') }}"
        dest: "{{ out }}/{{ item }}"
      loop: [env.sh, java-home.sh]
`

// renderSDKEnv renders env.sh and java-home.sh for a platform into sdk, the SDK directory they name.
func renderSDKEnv(t *testing.T, platform, sdk string) (env, javaHome string) {
	t.Helper()
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	play := filepath.Join(dir, "render.yml")
	require.NoError(t, os.WriteFile(play, []byte(sdkEnvRenderPlay), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", "fleet="+fleet, "-e", "out="+sdk,
		"-e", "sdk_dir="+sdk, "-e", "sdk_platform="+platform, play)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	e, err := os.ReadFile(filepath.Join(sdk, "env.sh"))
	require.NoError(t, err)
	j, err := os.ReadFile(filepath.Join(sdk, "java-home.sh"))
	require.NoError(t, err)
	return string(e), string(j)
}

// sourced is JAVA_HOME after /bin/sh sources the file, with JAVA_HOME set to /elsewhere before it.
func sourced(t *testing.T, file string) string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", `JAVA_HOME=/elsewhere; export JAVA_HOME; . "$1"; printf %s "$JAVA_HOME"`, "sh", file).CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func TestFunctionalSDKEnvExportsJavaHomeOnEveryPlatform(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestSDKToolchainEnvExportsTheJDKsJavaHome still runs")
	}
	jdk := sdkToolNamed(t, readSDKDefaults(t), "jdk").Dir
	for platform, sub := range map[string]string{"linux": "", "darwin": "/Contents/Home"} {
		t.Run(platform, func(t *testing.T) {
			t.Parallel()
			sdk := t.TempDir()
			home := sdk + "/" + jdk + sub
			env, javaHome := renderSDKEnv(t, platform, sdk)
			line := `if [ -x "` + home + `/bin/java" ]; then export JAVA_HOME="` + home + `"; fi`
			assert.Contains(t, env, "\n"+line+"\n")
			assert.Equal(t, 1, strings.Count(env, "JAVA_HOME="))
			assert.Contains(t, javaHome, "\n"+line+"\n")
			assert.Equal(t, 1, strings.Count(javaHome, "JAVA_HOME="))

			// no JDK yet: neither exports it, and a JAVA_HOME set before stays
			assert.Equal(t, "/elsewhere", sourced(t, filepath.Join(sdk, "env.sh")))
			assert.Equal(t, "/elsewhere", sourced(t, filepath.Join(sdk, "java-home.sh")))

			// the JDK in place: both name its home, over the one set before (as runner_env and PATH do)
			require.NoError(t, os.MkdirAll(home+"/bin", 0o755))
			require.NoError(t, os.WriteFile(home+"/bin/java", []byte("#!/bin/sh\n"), 0o755))
			assert.Equal(t, home, sourced(t, filepath.Join(sdk, "env.sh")))
			assert.Equal(t, home, sourced(t, filepath.Join(sdk, "java-home.sh")))
		})
	}
}
