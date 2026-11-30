//go:build functional

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trial_users_functional_test.go renders roles/trial-users/templates/sudoers.j2 through ansible-core on localhost, as
// the role's template task does, and holds the text to the exact rule and to visudo's parse, and runs the role under
// --check on localhost to hold it to its own removal targets. Nothing is installed: the sudoers file goes to a
// temporary directory, and the role's checks come before it reads the machine. trial_users_play_test.go is the
// structural half.

const trialUsersSudoersPlay = `- hosts: localhost
  connection: local
  gather_facts: false
  tasks:
    - ansible.builtin.template: { src: "{{ fleet }}/roles/trial-users/templates/sudoers.j2", dest: "{{ out }}", mode: "0440" }
`

func renderTrialUsersSudoers(t *testing.T, extra string) string {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; trial_users_play_test.go still runs")
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	play, out := filepath.Join(dir, "sudoers.yml"), filepath.Join(dir, "90-nova-trial-users")
	require.NoError(t, os.WriteFile(play, []byte(trialUsersSudoersPlay), 0o644))
	vars := `{"fleet": "` + fleet + `", "out": "` + out + `", "trial_users_login": "alice", "trial_users_names": ["trial1", "trial2", "trial3"],
		"trial_users_sandbox": "/opt/nova/trial/bin/nova-sandbox",
		"trial_users_reset": "/opt/nova/trial/bin/nova-trial-reset"` + extra + `}`
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", vars, play)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir)
	o, err := cmd.CombinedOutput()
	require.NoError(t, err, string(o))
	b, err := os.ReadFile(out)
	require.NoError(t, err)
	visudo, err := exec.LookPath("visudo")
	if err != nil {
		visudo = "/usr/sbin/visudo" // sbin is often off an ordinary login's PATH
	}
	if _, err := os.Stat(visudo); err != nil {
		t.Log("no visudo on this machine: the sudoers text is checked, its parse is not")
		return string(b)
	}
	v, err := exec.CommandContext(ctx, visudo, "-c", "-f", out).CombinedOutput()
	assert.NoError(t, err, "visudo -c -f: %s\n%s", v, b)
	return string(b)
}

const trialUsersHeader = `# managed by nova-fleet trial-users (nova-tools cmd/nova-fleet trial-users.yml): alice runs root's
# nova-sandbox as one of the trial users, only with --system-roots minimal --net-deny first, and root's nova-trial-reset
# as root (it takes only trial<K>); their environment is reset.
Runas_Alias NOVA_TRIAL_USERS = trial1, trial2, trial3
Cmnd_Alias NOVA_TRIAL_SANDBOX = /opt/nova/trial/bin/nova-sandbox --system-roots minimal --net-deny *
Cmnd_Alias NOVA_TRIAL_RESET = /opt/nova/trial/bin/nova-trial-reset
Defaults>NOVA_TRIAL_USERS env_reset, !setenv
`

const trialUsersRules = "alice ALL = (NOVA_TRIAL_USERS) NOPASSWD:NOSETENV: NOVA_TRIAL_SANDBOX\n" +
	"alice ALL = (root) NOPASSWD:NOSETENV: NOVA_TRIAL_RESET\n"

func TestFunctionalTrialUsersSudoers(t *testing.T) {
	t.Parallel()
	assert.Equal(t, trialUsersHeader+
		"Defaults>NOVA_TRIAL_USERS !env_keep\n"+
		trialUsersRules,
		renderTrialUsersSudoers(t, `, "trial_users_env_keep": []`))
}

func TestFunctionalTrialUsersSudoersKeepsNamedEnvironment(t *testing.T) {
	t.Parallel()
	assert.Equal(t, trialUsersHeader+
		"Defaults>NOVA_TRIAL_USERS env_keep = \"JAVA_HOME TMPDIR\"\n"+
		trialUsersRules,
		renderTrialUsersSudoers(t, `, "trial_users_env_keep": ["JAVA_HOME", "TMPDIR"]`))
}

// The role refuses any trial_users_root outside /var/lib/nova-trial, and any trial_users_bin, trial_users_sudoers or
// trial_users_limits but the play's own (removal deletes them), before it reads the machine; the defaults pass that
// check (on a Mac the role then skips, on Linux it goes on to need a fleet login).
func TestFunctionalTrialUsersRefusesOtherRemovalTargets(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; trial_users_play_test.go still runs")
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	run := func(extra string) string {
		dir := t.TempDir()
		play := filepath.Join(dir, "role.yml")
		require.NoError(t, os.WriteFile(play, []byte(`- hosts: localhost
  connection: local
  gather_facts: true
  gather_subset: [min]
  vars_files: ["{{ fleet }}/group_vars/all.yml"]
  tasks:
    - ansible.builtin.include_role: { name: trial-users }
`), 0o644))
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "--check", "-e", "fleet="+fleet, "-e", extra, play)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "TMPDIR="+dir,
			"ANSIBLE_ROLES_PATH="+filepath.Join(fleet, "roles"))
		out, _ := cmd.CombinedOutput() // ignored: the output says which way it went
		return string(out)
	}
	for _, bad := range []string{
		`{"trial_users_bin": "/opt/nova"}`,
		`{"trial_users_bin": "/opt/nova/trial/bin/"}`,
		`{"trial_users_sudoers": "/etc/sudoers.d/90-nova-bench"}`,
		`{"trial_users_sudoers": "/etc/sudoers"}`,
		`{"trial_users_limits": "/etc/security/limits.conf"}`,
		`{"trial_users_root": "/var/lib/nova-trial/../.."}`,
		`{"trial_users_root": "/var/lib"}`,
		`{"trial_users_sandbox": "/usr/bin/env"}`,
		`{"trial_users_opencode": "/home/nova/.local/bin/opencode"}`,
	} {
		out := run(bad)
		assert.Contains(t, out, "want the defaults: removal deletes", bad)
		assert.Contains(t, out, "failed=1", bad)
	}
	out := run(`{"trial_users_root": "/var/lib/nova-trial/./x"}`)
	assert.NotContains(t, out, "want the defaults: removal deletes", "a root under /var/lib/nova-trial is taken")
}
