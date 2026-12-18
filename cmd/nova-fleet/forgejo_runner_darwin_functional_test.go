//go:build functional && fleetplay && darwin

package main

import (
	"context"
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
