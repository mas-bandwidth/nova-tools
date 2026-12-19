//go:build functional && fleetplay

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
	"gopkg.in/yaml.v3"
)

// security_check_push_play_functional_test.go runs the security-check role's own push tasks (those that write or
// remove /etc/nova-security/push.conf and push.header), taken from roles/security-check/tasks/main.yml with that
// directory moved into the test's temp dir and become dropped, through the real ansible-playbook on localhost. A run
// with no push URL (what a nexus_fleet run gets, since it cannot hand over NOVA_SECURITY_CHECK_PUSH_KEY) leaves a
// machine's push files as they were; only nova_security_check_push_remove=true removes them. No network, no host.
// Tag fleetplay: CI runs it in its fleet job, the one with ansible-core (ci.yml); a missing ansible-playbook fails.

func runSecurityCheckPushTasks(t *testing.T, dir string, extra ...string) string {
	t.Helper()
	_, err := exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the security-check play's tests")
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(fleet, securityCheckRole, "tasks/main.yml"))
	require.NoError(t, err)
	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &tasks))
	var push []map[string]any
	for _, task := range tasks {
		y, err := yaml.Marshal(task)
		require.NoError(t, err)
		if strings.Contains(string(y), "/etc/nova-security/push.") {
			delete(task, "become")
			push = append(push, task)
		}
	}
	require.NotEmpty(t, push, "no task of the role writes or removes the push files")
	y, err := yaml.Marshal(push)
	require.NoError(t, err)
	body := strings.ReplaceAll(string(y), "/etc/nova-security/", dir+"/")
	play := "- hosts: localhost\n  connection: local\n  gather_facts: false\n" +
		"  vars_files: [\"" + fleet + "/group_vars/all.yml\", \"" + fleet + "/" + securityCheckRole + "/defaults/main.yml\"]\n" +
		"  tasks:\n" + scPushIndent(body, "    ")
	work := t.TempDir()
	p := filepath.Join(work, "push.yml")
	require.NoError(t, os.WriteFile(p, []byte(play), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	args := append([]string{"-i", "localhost,", "-e", "ansible_python_interpreter={{ ansible_playbook_python }}"}, extra...)
	cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, p)...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(work, "tmp"),
		"ANSIBLE_REMOTE_TEMP="+filepath.Join(work, "rtmp"), "TMPDIR="+work, "NOVA_SECURITY_CHECK_PUSH_KEY=")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return string(out)
}

func scPushIndent(s, pre string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = pre + l
	}
	return strings.Join(lines, "\n") + "\n"
}

func plantPushFiles(t *testing.T) (dir, conf, header string) {
	t.Helper()
	dir = t.TempDir()
	conf, header = filepath.Join(dir, "push.conf"), filepath.Join(dir, "push.header")
	require.NoError(t, os.WriteFile(conf, []byte("url http://monitor-1:8080\nendpoint security_localhost\n"), 0o644))
	require.NoError(t, os.WriteFile(header, []byte("Authorization: Bearer t0ken\n"), 0o600))
	return dir, conf, header
}

// A run with an empty push URL, as nexus_fleet runs it (-e nova_security_check_push_url=), and a run that names no
// URL at all, each leave the push files byte for byte.
func TestFunctionalSecurityCheckPushlessRunKeepsPushFiles(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string][]string{
		"empty url": {"-e", "nova_security_check_push_url="},
		"no url":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, conf, header := plantPushFiles(t)
			runSecurityCheckPushTasks(t, dir, extra...)
			assert.Equal(t, "url http://monitor-1:8080\nendpoint security_localhost\n", readFile(t, conf), "push.conf was changed or removed")
			assert.Equal(t, "Authorization: Bearer t0ken\n", readFile(t, header), "push.header was changed or removed")
		})
	}
}

// Removal is an explicit opt-out: nova_security_check_push_remove=true with no URL removes both files.
func TestFunctionalSecurityCheckPushRemoveOptOut(t *testing.T) {
	t.Parallel()
	dir, conf, header := plantPushFiles(t)
	runSecurityCheckPushTasks(t, dir, "-e", "nova_security_check_push_url=", "-e", "nova_security_check_push_remove=true")
	assert.NoFileExists(t, conf)
	assert.NoFileExists(t, header)
}
