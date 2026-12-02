//go:build functional

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// github_runner_retire_svc_functional_test.go runs unix-retire.yml's svc.sh uninstall, removal and failure tasks, as
// the role holds them, through ansible-core on localhost over a runner directory in the test's temporary directory.
// config.sh is a stand-in that refuses, as the runner's does, while .service is there; launchctl is a stand-in on PATH
// whose loaded state is a file, so no real launchd domain is touched.

var retireSvcTasks = []string{
	"a service the runner's own svc.sh installed is uninstalled (its .service)",
	"remove the runner from GitHub (the token reaches the runner on its stdin)",
	"a failed removal says why (the token, if it ever appeared, redacted)",
}

const retireSvcConfig = `#!/bin/sh
IFS= read -r tok
[ "$1" = remove ] || exit 2
if [ -e .service ]; then echo "Failed: Removing service"; echo "Uninstall service first" >&2; exit 1; fi
rm -f .runner
echo removed > ../removed
`

// the stand-in launchctl: bootout unloads unless the label is stuck; print succeeds while it is loaded
const retireSvcLaunchctl = `#!/bin/sh
state=$(dirname "$0")
label=${2##*/}
case "$1" in
  bootout) echo "$2" >> "$state/bootout"; [ -e "$state/stuck" ] && exit 5; rm -f "$state/loaded-$label" ;;
  print) [ -e "$state/loaded-$label" ] ;;
  *) exit 2 ;;
esac
`

type retireSvcRun struct {
	out, dir, home, bin string
	err                 error
}

// runRetireSvc writes .service holding service (with $HOME and $DIR replaced), lets setup plant files, and runs the
// tasks.
func runRetireSvc(t *testing.T, service string, setup func(r retireSvcRun)) retireSvcRun {
	t.Helper()
	root := t.TempDir()
	r := retireSvcRun{home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"), dir: filepath.Join(root, "home", "actions-runner", "o-r-1")}
	require.NoError(t, os.MkdirAll(filepath.Join(r.home, "Library", "LaunchAgents"), 0o755))
	require.NoError(t, os.MkdirAll(r.bin, 0o755))
	require.NoError(t, os.MkdirAll(r.dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, "launchctl"), []byte(retireSvcLaunchctl), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "config.sh"), []byte(retireSvcConfig), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, ".runner"), []byte("{}"), 0o644))
	if service != "" {
		s := os.Expand(service, func(k string) string { return map[string]string{"HOME": r.home, "DIR": root}[k] })
		require.NoError(t, os.WriteFile(filepath.Join(r.dir, ".service"), []byte(s+"\n"), 0o644))
	}
	if setup != nil {
		setup(r)
	}
	all := roleTaskFile(t, "unix-retire.yml")
	tasks := []map[string]any{}
	for _, name := range retireSvcTasks {
		tasks = append(tasks, runnerTask(t, all, name))
	}
	play, err := yaml.Marshal([]map[string]any{{
		"hosts": "localhost", "connection": "local", "gather_facts": true, "gather_subset": []any{"!all"}, "tasks": tasks,
	}})
	require.NoError(t, err)
	playbook := filepath.Join(root, "retire.yml")
	require.NoError(t, os.WriteFile(playbook, play, 0o644))
	vars, err := json.Marshal(map[string]any{
		"github_runner_dir": r.dir, "github_runner_other": false, "github_runner_user": "nobody",
		"github_runner_deregister": true, "github_runner_token": "tok",
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", string(vars), playbook)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+r.home, "PATH="+r.bin+":"+os.Getenv("PATH"),
		"ANSIBLE_LOCAL_TEMP="+filepath.Join(root, "tmp"), "ANSIBLE_REMOTE_TEMP="+filepath.Join(root, "tmp"))
	out, err := cmd.CombinedOutput()
	r.out, r.err = string(out), err
	return r
}

func TestFunctionalRunnerRetireUninstallsTheSvcService(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	plist := "$HOME/Library/LaunchAgents/actions.runner.o-r.host-1.plist"
	removed := func(t *testing.T, r retireSvcRun) {
		t.Helper()
		require.NoError(t, r.err, r.out)
		assert.NoFileExists(t, filepath.Join(r.dir, ".service"), r.out)
		assert.FileExists(t, filepath.Join(filepath.Dir(r.dir), "removed"), "config.sh remove ran: %s", r.out)
	}
	failed := func(t *testing.T, r retireSvcRun, live string) {
		t.Helper()
		require.Error(t, r.err, r.out)
		assert.FileExists(t, filepath.Join(r.dir, ".service"))
		assert.NoFileExists(t, filepath.Join(filepath.Dir(r.dir), "removed"))
		for _, want := range []string{"GITHUB RUNNER REMOVE localhost o-r-1 rc=1", "Uninstall service first",
			"still installed: " + live, "./svc.sh uninstall", "runners after it are not retired in this run"} {
			assert.Contains(t, r.out, want)
		}
		assert.NotContains(t, r.out, "tok\n")
	}

	t.Run("a plist removed by hand", func(t *testing.T) {
		t.Parallel()
		removed(t, runRetireSvc(t, plist, nil))
	})
	t.Run("a loaded LaunchAgent", func(t *testing.T) {
		t.Parallel()
		r := runRetireSvc(t, plist, func(r retireSvcRun) {
			require.NoError(t, os.WriteFile(filepath.Join(r.home, "Library", "LaunchAgents", "actions.runner.o-r.host-1.plist"), nil, 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(r.bin, "loaded-actions.runner.o-r.host-1"), nil, 0o644))
		})
		removed(t, r)
		assert.NoFileExists(t, filepath.Join(r.home, "Library", "LaunchAgents", "actions.runner.o-r.host-1.plist"))
		b, err := os.ReadFile(filepath.Join(r.bin, "bootout"))
		require.NoError(t, err)
		assert.Contains(t, string(b), "/actions.runner.o-r.host-1")
	})
	t.Run("a LaunchAgent that stays loaded", func(t *testing.T) {
		t.Parallel()
		r := runRetireSvc(t, plist, func(r retireSvcRun) {
			require.NoError(t, os.WriteFile(filepath.Join(r.home, "Library", "LaunchAgents", "actions.runner.o-r.host-1.plist"), nil, 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(r.bin, "loaded-actions.runner.o-r.host-1"), nil, 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(r.bin, "stuck"), nil, 0o644))
		})
		failed(t, r, r.home+"/Library/LaunchAgents/actions.runner.o-r.host-1.plist")
		assert.FileExists(t, filepath.Join(r.home, "Library", "LaunchAgents", "actions.runner.o-r.host-1.plist"))
	})
	t.Run("a systemd unit name that is gone", func(t *testing.T) {
		t.Parallel()
		removed(t, runRetireSvc(t, "actions.runner.o-r.retire-test-absent-1.service", nil))
	})
	t.Run("a service file elsewhere that is still there", func(t *testing.T) {
		t.Parallel()
		r := runRetireSvc(t, "$DIR/elsewhere.plist", func(r retireSvcRun) {
			require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(r.home), "elsewhere.plist"), nil, 0o644))
		})
		failed(t, r, filepath.Join(filepath.Dir(r.home), "elsewhere.plist"))
	})
	t.Run("no .service", func(t *testing.T) {
		t.Parallel()
		removed(t, runRetireSvc(t, "", nil))
	})
}
