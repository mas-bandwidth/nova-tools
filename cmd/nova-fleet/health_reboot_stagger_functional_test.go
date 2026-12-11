//go:build functional

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The nightly reboot's minute, rendered by ansible-core from the role's own set_fact over 32 machines: every one at a
// distinct minute inside 02:00-06:00, and a run limited with -l gives a machine the same minute as a run over all.
func TestFunctionalRebootMinutesAreDistinctAndStableUnderLimit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	dir := t.TempDir()
	hosts := ""
	for i := range 32 {
		hosts += fmt.Sprintf("bench-%02d ansible_connection=local\n", i)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hosts"), []byte(hosts), 0o644))
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	sw := roleTask(t, "roles/health/tasks/main.yml", "the reboot's switch and minute")
	sf := sw["ansible.builtin.set_fact"].(map[string]any)
	play := []map[string]any{{
		"hosts": "all", "gather_facts": false, "vars_files": []any{fleet + "/roles/health/defaults/main.yml"},
		"tasks": []any{
			map[string]any{"ansible.builtin.set_fact": map[string]any{"health_reboot_at": sf["health_reboot_at"]}},
			map[string]any{"ansible.builtin.debug": map[string]any{"msg": "AT {{ inventory_hostname }} {{ health_reboot_at }}"}},
		},
	}}
	b, err := yaml.Marshal(play)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "play.yml"), b, 0o644))
	at := func(extra ...string) map[string]string {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ansible-playbook", append([]string{"-i", filepath.Join(dir, "hosts"), filepath.Join(dir, "play.yml")}, extra...)...)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		got := map[string]string{}
		for _, m := range regexp.MustCompile(`AT (bench-\d+) (\d\d:\d\d)`).FindAllStringSubmatch(string(out), -1) {
			got[m[1]] = m[2]
		}
		return got
	}
	all := at()
	require.Len(t, all, 32)
	seen := map[string]bool{}
	for h, m := range all {
		assert.False(t, seen[m], "%s shares %s", h, m)
		seen[m] = true
		assert.True(t, m >= "02:00" && m < "06:00", "%s at %s", h, m)
	}
	assert.Equal(t, all["bench-17"], at("-l", "bench-17")["bench-17"], "-l does not move a machine's minute")
}
