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

// An AI's ~/.ssh/config is replaced by one Include line; the machine's own login keeps its other lines. A machine's
// login that is also a member of the AIs' group was written both ways, and its config lost everything but that line
// (vision, 2026-12-31: the git cache's Include went, and its benches' mirror stood still). The play's own shell runs
// here with a fake getent and a fake id.
func TestFunctionalSSHNamesTheMachinesOwnLoginIsNoAI(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	var line string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "getent group {{ nova_ai_logins_group | quote }}") {
			line = strings.ReplaceAll(l, "{{ nova_ai_logins_group | quote }}", "nova-ai")
		}
	}
	require.NotEmpty(t, line)
	for _, c := range []struct{ name, me, members, want string }{
		{"a member", "nova", "rowan,stella,nova", "rowan\nstella\n"},
		{"no member", "nova", "rowan,stella", "rowan\nstella\n"},
		{"a name that only contains it", "nova", "nova-two,innova", "nova-two\ninnova\n"},
		{"the only member", "nova", "nova", ""},
		{"an empty group", "nova", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin := t.TempDir()
			fake := func(name, out string) {
				require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755))
			}
			fake("getent", "nova-ai:x:979:"+c.members)
			fake("id", c.me)
			cmd := exec.Command("/bin/sh", "-c", line)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Equal(t, c.want, string(out))
		})
	}
}
