//go:build functional

package main

import (
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFunctionalRedisDarwinComparesBeforeLoading runs darwin.yml's comparison and its stop against a fake redis-cli
// serving an ACL LIST: equal user names and hashes pass with no load; a changed hash, an extra user or a rendered file
// that differs from users.acl stops the run naming users only, unless the change is meant.
func TestFunctionalRedisDarwinComparesBeforeLoading(t *testing.T) {
	t.Parallel()
	tasks := taskRange(t, redisDarwinFile, "the running ACL against the rendered users.acl", "the server's clients")
	h := func(c string) string { return "#" + strings.Repeat(c, 64) }
	file := "user default off ~* &* +@all\nuser bus on " + h("a") + " ~bus:* +@stream\nuser admin on " + h("b") + " ~* +@all\n"
	live := "user admin on sanitize-payload " + h("b") + " ~* resetchannels +@all\n" +
		"user bus on sanitize-payload " + h("a") + " ~bus:* resetchannels -@all +@stream\n" +
		"user default off sanitize-payload ~* &* +@all\n"
	for name, c := range map[string]struct {
		live, next string
		meant      bool
		stops      bool
		says       string
	}{
		"equal":       {live: live, says: "bus hashes same"},
		"hash":        {live: strings.Replace(live, h("a"), h("c"), 1), stops: true, says: "bus hashes differ"},
		"extra user":  {live: live + "user viewer on sanitize-payload " + h("d") + " ~* +@read\n", stops: true, says: "names differ"},
		"file":        {live: live, next: strings.Replace(file, "+@stream", "+@stream +@string", 1), stops: true, says: "file differs"},
		"hash, meant": {live: strings.Replace(live, h("a"), h("c"), 1), meant: true},
		// no live comparison is no comparison: a meant change does not go ahead without one
		"acl list fails, meant": {live: "", meant: true, stops: true, says: "acl-list failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "users.acl"), []byte(file), 0o600))
			if c.next != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "users.acl.next"), []byte(c.next), 0o600))
			}
			acl := filepath.Join(dir, "live.acl")
			if c.live != "" {
				require.NoError(t, os.WriteFile(acl, []byte(c.live), 0o600))
			}
			out, err := runTasksLocally(t, tasks, map[string]any{
				"nova_redis_dir": dir, "redis_cli": "redis-cli", "redis_probe": map[string]any{"stdout": "live"},
				"redis_darwin_cfg": map[string]any{"stdout": "same"}, "redis_acl": map[string]any{"changed": false},
				"nova_redis_darwin_change": c.meant,
			}, map[string]string{"redis-cli": `[ "$1 $2" = "ACL LIST" ] && exec cat ` + acl + `; exit 1`}, "-v")
			assert.Empty(t, regexp.MustCompile(`[0-9a-f]{64}`).FindAllString(out, -1), "no hash is printed")
			if c.says != "" {
				assert.Contains(t, out, c.says)
			}
			if c.stops {
				require.Error(t, err, out)
				assert.Contains(t, out, "REDIS STOP")
				_, statErr := os.Stat(filepath.Join(dir, "users.acl.next"))
				assert.True(t, os.IsNotExist(statErr), "users.acl.next is removed on a stop")
				return
			}
			require.NoError(t, err, out)
		})
	}
}

// TestFunctionalRedisACLCheckedByAScratchServer renders users.acl with a real redis-server: a file the scratch server
// loads is moved in; one it cannot (an unmatched '(', which crashes some servers' ACLLoadFromFile) fails the run before
// anything is moved, under --check too, printing no hash and leaving no temp file behind.
func TestFunctionalRedisACLCheckedByAScratchServer(t *testing.T) {
	t.Parallel()
	server, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("no redis-server on this machine")
	}
	cli, err := exec.LookPath("redis-cli")
	if err != nil {
		t.Skip("no redis-cli on this machine")
	}
	tasks := taskRange(t, "roles/redis/tasks/acl.yml", "the scratch-server check", "users.acl is pending")
	me, err := user.Current()
	require.NoError(t, err)
	group, err := user.LookupGroupId(me.Gid)
	require.NoError(t, err)
	for name, c := range map[string]struct {
		rules string
		check bool
		fails bool
	}{
		"valid":                    {rules: "~bus:* +@stream"},
		"unmatched paren":          {rules: "~bus:* +@stream (~x +get", fails: true},
		"unmatched paren, --check": {rules: "~bus:* +@stream (~x +get", check: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "bus.pass"), []byte(strings.Repeat("1", 64)), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "admin.pass"), []byte(strings.Repeat("2", 64)), 0o600))
			const old = "user default off\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "users.acl"), []byte(old), 0o600))
			var extra []string
			if c.check {
				extra = []string{"--check"}
			}
			tmp := t.TempDir()
			withTmp := make([]map[string]any, 0, len(tasks))
			for _, task := range tasks {
				m := maps.Clone(task)
				m["environment"] = map[string]any{"TMPDIR": tmp}
				withTmp = append(withTmp, m)
			}
			out, err := runTasksLocally(t, withTmp, map[string]any{
				"nova_redis_dir": dir, "nova_redis_owner": me.Username, "nova_redis_group": group.Name,
				"redis_acl_default": "off ~* &* +@all", "nova_redis_server": server, "nova_redis_cli": cli,
				"nova_redis_users": []any{
					map[string]any{"name": "bus", "rules": c.rules},
					map[string]any{"name": "admin", "rules": "~* +@all"},
				},
			}, nil, extra...)
			assert.Empty(t, regexp.MustCompile(`[0-9a-f]{64}`).FindAllString(out, -1), "no hash is printed")
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				assert.NotRegexp(t, `^users\.acl\.`, e.Name(), "no temp file left")
			}
			left, _ := filepath.Glob(filepath.Join(tmp, "nova-redis-*"))
			assert.Empty(t, left, "the scratch check removes its dir, after a crash too")
			got, _ := os.ReadFile(filepath.Join(dir, "users.acl"))
			if c.fails {
				require.Error(t, err, out)
				assert.Contains(t, out, "REDIS ACL CHECK FAILED")
				assert.Equal(t, old, string(got), "users.acl is not touched")
				return
			}
			require.NoError(t, err, out)
			if !c.check {
				assert.Contains(t, string(got), "user bus on #")
			}
		})
	}
}

// TestFunctionalRedisDarwinLoadPutsTheOldFileBack: on macOS users.acl.next is moved in only for the load; an ACL LOAD the
// server refuses puts the old users.acl back, and one it takes keeps the new file and leaves no users.acl.prev.
func TestFunctionalRedisDarwinLoadPutsTheOldFileBack(t *testing.T) {
	t.Parallel()
	task := roleTask(t, redisDarwinFile, "users.acl.next checked by a scratch server")
	for name, c := range map[string]struct {
		load  string
		fails bool
	}{"refused": {load: "ERR Error in user declaration", fails: true}, "taken": {load: "OK"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			const old, next = "user default off\n", "user default off\nuser bus on ~bus:*\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "users.acl"), []byte(old), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "users.acl.next"), []byte(next), 0o600))
			out, err := runTasksLocally(t, []map[string]any{task}, map[string]any{
				"nova_redis_dir": dir, "redis_cli": "redis-cli", "redis_acl_check_fn": "redis_acl_check() { :; }",
				"redis_acl_applied": "cp " + filepath.Join(dir, "users.acl") + " " + filepath.Join(dir, "users.acl.applied"),
			}, map[string]string{"redis-cli": `case "$1 $2" in "ACL LOAD") echo "` + c.load + `" ;; "ACL USERS") printf 'default\nbus\n' ;; esac`})
			got, _ := os.ReadFile(filepath.Join(dir, "users.acl"))
			_, prevErr := os.Stat(filepath.Join(dir, "users.acl.prev"))
			assert.True(t, os.IsNotExist(prevErr), "no users.acl.prev is left")
			if c.fails {
				require.Error(t, err, out)
				assert.Equal(t, old, string(got), "the old users.acl is put back")
				assert.Contains(t, out, "put back")
				return
			}
			require.NoError(t, err, out)
			assert.Equal(t, next, string(got))
		})
	}
}

// TestFunctionalRedisDarwinLoadWindowStaysConsistent runs the macOS load script under bash and signals it inside the
// window (a bash INT/TERM/HUP trap runs and then carries on, so the script must act on the signal itself): a TERM between
// the move and the load exits non-zero with the old users.acl back and nothing loaded; a TERM during the load lets it
// finish, records it, and exits non-zero with the new file in place; a users.acl that cannot be kept as .prev stops
// the run before anything is moved.
func TestFunctionalRedisDarwinLoadWindowStaysConsistent(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	body := asText(roleTask(t, redisDarwinFile, "users.acl.next checked by a scratch server")["ansible.builtin.shell"])
	const old, next = "user default off\n", "user default off\nuser bus on ~bus:*\n"
	for name, c := range map[string]struct {
		fakes                    map[string]string
		loaded, wantNew, applied bool
		says                     string
	}{
		"TERM between the move and the load": {
			fakes: map[string]string{"mv": `/bin/mv "$@"; kill -TERM "$(cat "$PIDFILE")"`},
			says:  "interrupted before the ACL LOAD",
		},
		"TERM during the load": {
			fakes:  map[string]string{"redis-cli": `case "$1 $2" in "ACL LOAD") echo load >> "$LOADS"; kill -TERM "$(cat "$PIDFILE")"; sleep 0.2; echo OK ;; "ACL USERS") printf 'default\nbus\n' ;; esac`},
			loaded: true, wantNew: true, applied: true,
			says: "interrupted during the ACL LOAD",
		},
		"users.acl cannot be kept": {
			fakes: map[string]string{"cp": `exit 1`},
			says:  "could not be kept as users.acl.prev",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			require.NoError(t, os.MkdirAll(bin, 0o755))
			loads := filepath.Join(dir, "loads")
			fakes := map[string]string{"redis-cli": `case "$1 $2" in "ACL LOAD") echo load >> "$LOADS"; echo OK ;; "ACL USERS") printf 'default\nbus\n' ;; esac`}
			maps.Copy(fakes, c.fakes)
			for n, s := range fakes {
				require.NoError(t, os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"+s+"\n"), 0o755))
			}
			data := filepath.Join(dir, "data")
			require.NoError(t, os.MkdirAll(data, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(data, "users.acl"), []byte(old), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(data, "users.acl.next"), []byte(next), 0o600))
			script := strings.NewReplacer(
				"{{ nova_redis_dir | quote }}", data,
				"{{ redis_acl_check_fn }}", "redis_acl_check() { :; }",
				"{{ redis_cli }}", "redis-cli",
				"{{ redis_acl_applied }}", "/bin/cp "+filepath.Join(data, "users.acl")+" "+filepath.Join(data, "users.acl.applied"),
			).Replace(body)
			require.NotContains(t, script, "{{")
			file := filepath.Join(dir, "load.sh")
			require.NoError(t, os.WriteFile(file, []byte(script), 0o600))
			pidfile := filepath.Join(dir, "pid")
			cmd := exec.Command(bash, "-c", `echo $$ > "$PIDFILE"; exec bash "$0"`, file)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "PIDFILE="+pidfile, "LOADS="+loads)
			out, err := cmd.CombinedOutput()
			require.Error(t, err, "a signal or a failed copy exits non-zero: %s", out)
			assert.Contains(t, string(out), c.says)
			got, _ := os.ReadFile(filepath.Join(data, "users.acl"))
			if c.wantNew {
				assert.Equal(t, next, string(got), "the loaded file stays")
			} else {
				assert.Equal(t, old, string(got), "the old users.acl is in place")
			}
			_, loadErr := os.Stat(loads)
			assert.Equal(t, c.loaded, loadErr == nil, "ACL LOAD sent")
			applied, appliedErr := os.ReadFile(filepath.Join(data, "users.acl.applied"))
			assert.Equal(t, c.applied, appliedErr == nil, "users.acl.applied written")
			if c.applied {
				assert.Equal(t, next, string(applied))
			}
			_, prevErr := os.Stat(filepath.Join(data, "users.acl.prev"))
			assert.True(t, os.IsNotExist(prevErr), "no users.acl.prev is left")
		})
	}
}
