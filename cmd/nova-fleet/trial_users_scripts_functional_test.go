//go:build functional

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trial_users_scripts_functional_test.go runs every script in roles/trial-users/files under dash (/bin/sh where there
// is no dash), with fixture files for the accounts and stand-ins for getent, id, runuser, sudo, pgrep, ps, setpriv, kill,
// gpasswd, chown, sleep and awk, so each script's output is checked on inputs the fleet's hosts give it, the users already made included.

const trialUsersFiles = "roles/trial-users/files"

// trialUsersStubs are the stand-ins, each reading its answers from $FAKE.
var trialUsersStubs = map[string]string{
	"getent": `[ "$1" = passwd ] || exit 2
if [ $# -eq 1 ]; then cat "$FAKE/passwd"; exit 0; fi
grep "^$2:" "$FAKE/passwd" || exit 2`,
	"id": `[ "$1" = -nG ] || exit 2
l=$(grep "^$2 " "$FAKE/groups") || { echo "id: $2: no such user" >&2; exit 1; }
echo "${l#* }"`,
	// runuser -u <user> -- <command>: true fails for a user in runuser-broken; test answers from reach, default 1
	"runuser": `u=$2; shift 3
if grep -qx "$u" "$FAKE/runuser-broken" 2>/dev/null; then echo "runuser: cannot run as $u" >&2; exit 1; fi
[ "$1" = true ] && exit 0
rc=$(awk -v k="$u $2 $3" '$1 " " $2 " " $3 == k { print $4 }' "$FAKE/reach" 2>/dev/null)
exit "${rc:-1}"`,
	"sudo": `u=$4
if grep -qx "$u" "$FAKE/sudo" 2>/dev/null; then echo "User $u may run the following commands on bench-1:"; exit 0; fi
echo "User $u is not allowed to run sudo on bench-1."`,
	// ps -e -ww -o pid=,ppid=,uid=,stat=,args=: its nth call prints $FAKE/ps.<n> (the last there is, past the end) when
	// there is a ps.1; otherwise one sleeping process of uid U for each count in $FAKE/running.<U>, which a kill as U takes one off.
	// $FAKE/ps.exit makes it fail with that status; $FAKE/ps.empty makes it answer nothing; $FAKE/procps.needs-room
	// makes it answer nothing, status 1, under any address-space limit, as procps does when its libraries cannot map.
	"ps": `[ "$*" = "-e -ww -o pid= -o ppid= -o uid= -o stat= -o args=" ] || exit 2
[ -f "$FAKE/ps.exit" ] && exit "$(cat "$FAKE/ps.exit")"
[ -f "$FAKE/ps.empty" ] && exit 0
[ -f "$FAKE/procps.needs-room" ] && [ "$(ulimit -v)" != unlimited ] && exit 1
n=$(( $(cat "$FAKE/ps.calls" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$FAKE/ps.calls"
if [ -f "$FAKE/ps.1" ]; then
  while [ ! -f "$FAKE/ps.$n" ]; do n=$((n - 1)); done
  cat "$FAKE/ps.$n"; exit 0
fi
echo "    1     0     0 Ss   /sbin/init"
for f in "$FAKE"/running.*; do
  [ -f "$f" ] || continue
  i=0; while [ "$i" -lt "$(cat "$f")" ]; do echo " $((5000 + i))     1 ${f##*.} S    sh -c x"; i=$((i + 1)); done
done`,
	"kill": `echo "kill $*" >> "$FAKE/log"`,
	// pgrep -u <uid>: running while $FAKE/running.<uid> holds a count above 0; a kill as uid takes one off. Under
	// $FAKE/procps.needs-room and an address-space limit it answers "none", status 1, as pgrep did at 6 MB on amd-1.
	"pgrep": `[ -f "$FAKE/procps.needs-room" ] && [ "$(ulimit -v)" != unlimited ] && exit 1
f="$FAKE/running.$2"; [ -f "$f" ] && [ "$(cat "$f")" -gt 0 ]`,
	// setpriv --reuid=U --regid=G --clear-groups -- kill -s KILL -- -1: logs "kill-as U" and takes one off
	// $FAKE/running.<U>; status 1 when there was nothing to signal; $FAKE/setpriv.exit makes it fail with that status
	"setpriv": `case "$*" in "--reuid="*" --regid="*" --clear-groups -- kill -s KILL -- -1") ;; *) exit 2 ;; esac
u=${1#--reuid=}; echo "kill-as $u" >> "$FAKE/log"; [ -f "$FAKE/setpriv.exit" ] && exit "$(cat "$FAKE/setpriv.exit")"
f="$FAKE/running.$u"; [ -f "$f" ] && [ "$(cat "$f")" -gt 0 ] || exit 1
echo $(( $(cat "$f") - 1 )) > "$f"`,
	// awk: the host's, unless $FAKE/awk.exit makes it fail with that status
	"awk": `[ -f "$FAKE/awk.exit" ] && exit "$(cat "$FAKE/awk.exit")"
exec /usr/bin/awk "$@"`,
	"chown":   `echo "chown $*" >> "$FAKE/log"`,
	"gpasswd": `echo "gpasswd $*" >> "$FAKE/log"`,
	"sleep":   `exit 0`,
}

func trialUsersShell() string {
	if p, err := exec.LookPath("dash"); err == nil {
		return p
	}
	return "/bin/sh"
}

type trialUsersFake struct {
	dir, bin string
}

// The kit is the one PATH every script runs under: the stand-ins and a link to each of the host's other commands, and
// nothing of the host's that a stand-in stands for. Run under the host's own PATH behind the stand-ins, a stand-in that
// would not start (ETXTBSY: a parallel test forks while its file is still open for writing) let the shell fall on to the
// host's own getent, and a script read the runner's real trial users (uid 995 where the fixture says 998). It is written
// once and never touched again while a test uses it, so no test forks with a stand-in open for writing, and what is
// missing from it fails as "not found" rather than answering from the host.
var trialUsersKit struct {
	sync.Mutex
	dir  string
	uses int
}

func openTrialUsersKit(t *testing.T) string {
	t.Helper()
	k := &trialUsersKit
	k.Lock()
	defer k.Unlock()
	if k.uses == 0 {
		dir, err := os.MkdirTemp("", "trial-users-kit.")
		require.NoError(t, err)
		for name, body := range trialUsersStubs {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
		}
		for _, d := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
			ents, err := os.ReadDir(d)
			if err != nil {
				continue // a directory this host lacks
			}
			for _, e := range ents {
				// the first of a name on the host wins; a stand-in's name is never linked
				if _, err := os.Lstat(filepath.Join(dir, e.Name())); err == nil {
					continue
				}
				// ignored: a command that cannot be linked is one the scripts then find missing, loudly
				_ = os.Symlink(filepath.Join(d, e.Name()), filepath.Join(dir, e.Name()))
			}
		}
		k.dir = dir
	}
	k.uses++
	t.Cleanup(func() {
		k.Lock()
		defer k.Unlock()
		if k.uses--; k.uses == 0 {
			_ = os.RemoveAll(k.dir) // ignored: a leftover temporary directory fails nothing
		}
	})
	return k.dir
}

func newTrialUsersFake(t *testing.T, files map[string]string) trialUsersFake {
	t.Helper()
	f := trialUsersFake{dir: t.TempDir(), bin: openTrialUsersKit(t)}
	for name, text := range files {
		require.NoError(t, os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644))
	}
	return f
}

// run runs script (a path) under the shell with the stand-ins first on PATH.
func (f trialUsersFake) run(t *testing.T, script string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(trialUsersShell(), append([]string{script}, args...)...)
	cmd.Env = []string{"PATH=" + f.bin, "FAKE=" + f.dir, "LC_ALL=C"}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else {
		require.NoError(t, err)
	}
	return out.String(), errb.String(), code
}

const trialUsersPasswd = "root:x:0:0:root:/root:/bin/bash\n" +
	"nova:x:1001:1001::/home/nova:/bin/bash\n" +
	"trial1:x:998:998:nova-fleet trial user:/var/lib/nova-trial/home/trial1:/usr/sbin/nologin\n" +
	"trial2:x:997:997:nova-fleet trial user:/var/lib/nova-trial/home/trial2:/usr/sbin/nologin\n"

func TestFunctionalTrialUsersAccountsScript(t *testing.T) {
	t.Parallel()
	script := filepath.Join(trialUsersFiles, "accounts.sh")
	groups := "trial1 trial1\ntrial2 trial2\ntrial9 trial9\n"

	// a first run: no trial user yet
	f := newTrialUsersFake(t, map[string]string{"passwd": "root:x:0:0:root:/root:/bin/bash\n", "groups": ""})
	out, errOut, code := f.run(t, script, "2")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "trial1 ABSENT\ntrial2 ABSENT\n", out)

	// a second run: every user made already, none past the slots (a while loop whose last test is false is not a failure)
	f = newTrialUsersFake(t, map[string]string{"passwd": trialUsersPasswd, "groups": groups})
	out, errOut, code = f.run(t, script, "2")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "trial1 998 /var/lib/nova-trial/home/trial1 /usr/sbin/nologin trial1\n"+
		"trial2 997 /var/lib/nova-trial/home/trial2 /usr/sbin/nologin trial2\n", out)

	// fewer slots than users, and one past them
	f = newTrialUsersFake(t, map[string]string{"passwd": trialUsersPasswd + "trial9:x:990:990::/var/lib/nova-trial/home/trial9:/usr/sbin/nologin\n", "groups": groups})
	out, errOut, code = f.run(t, script, "1")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "trial1 998 /var/lib/nova-trial/home/trial1 /usr/sbin/nologin trial1\nEXTRA trial2\nEXTRA trial9\n", out)
}

// A directory whose ancestors are all searchable by others: under TMPDIR on Linux (a fleet runner's sandbox gives
// /srv/runner-tmp, 0755 under /srv, and walls off /tmp), under /tmp on a Mac, not the per-user temporary directory it
// gives t.TempDir (0700).
func openTempDir(t *testing.T) string {
	t.Helper()
	base := os.TempDir()
	if runtime.GOOS == "darwin" {
		base = "/tmp"
	}
	d, err := os.MkdirTemp(base, "trial-users-test.")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(d) }) // ignored: a leftover temporary directory fails nothing
	require.NoError(t, os.Chmod(d, 0o755))
	return d
}

func TestFunctionalTrialUsersPrivateScript(t *testing.T) {
	t.Parallel()
	d := openTempDir(t)
	mk := func(p string, mode os.FileMode, dir bool) string {
		p = filepath.Join(d, p)
		if dir {
			require.NoError(t, os.Mkdir(p, mode))
		} else {
			require.NoError(t, os.WriteFile(p, nil, mode))
		}
		require.NoError(t, os.Chmod(p, mode))
		return p
	}
	home := mk("home", 0o750, true)
	ssh := filepath.Join(home, ".ssh")
	require.NoError(t, os.Mkdir(ssh, 0o755)) // open itself, closed by the home above it
	require.NoError(t, os.Chmod(ssh, 0o755))
	open := mk("open", 0o755, true)
	enter := mk("enter", 0o711, true)
	readable := mk("readable", 0o644, false)
	closedFile := mk("closed", 0o600, false)
	f := newTrialUsersFake(t, nil)
	out, errOut, code := f.run(t, filepath.Join(trialUsersFiles, "private.sh"), home, ssh, open, enter, readable, closedFile, filepath.Join(d, "none"))
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "CLOSED "+home+"\nCLOSED "+ssh+"\nOPEN "+open+"\nOPEN "+enter+"\nOPEN "+readable+"\nCLOSED "+closedFile+"\nABSENT "+filepath.Join(d, "none")+"\n", out)
}

func TestFunctionalTrialUsersPinnedScript(t *testing.T) {
	t.Parallel()
	script := filepath.Join(trialUsersFiles, "pinned.sh")
	f := newTrialUsersFake(t, nil)
	// root's file in root's directories, no link on the way: nothing to say (Ubuntu's /bin and coreutils are links)
	plain := ""
	for _, c := range []string{"/usr/bin/dash", "/bin/dash"} {
		if fi, err := os.Lstat(c); err == nil && fi.Mode().IsRegular() {
			plain = c
			break
		}
	}
	require.NotEmpty(t, plain, "no dash to stand for root's file")
	out, errOut, code := f.run(t, script, plain)
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "", out)

	d := openTempDir(t)
	out, _, _ = f.run(t, script, filepath.Join(d, "none"))
	assert.Equal(t, "ABSENT "+filepath.Join(d, "none")+"\n", out)
	require.NoError(t, os.Symlink("/usr/bin/env", filepath.Join(d, "link")))
	out, _, _ = f.run(t, script, filepath.Join(d, "link"))
	assert.Contains(t, out, "NOT-A-FILE "+filepath.Join(d, "link")+"\nLINK "+filepath.Join(d, "link")+"\n")
	if os.Getuid() == 0 {
		t.Skip("as root every fixture is root's: the owner rows need an ordinary user")
	}
	bin := filepath.Join(d, "bin")
	require.NoError(t, os.Mkdir(bin, 0o777))
	require.NoError(t, os.Chmod(bin, 0o777))
	p := filepath.Join(bin, "nova-sandbox")
	require.NoError(t, os.WriteFile(p, nil, 0o755))
	out, errOut, code = f.run(t, script, p)
	assert.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "NOT-ROOTS "+p+"\n")
	assert.Contains(t, out, "NOT-ROOTS "+bin+"\nWRITABLE "+bin+"\n")
	assert.NotContains(t, out, "NOT-ROOTS /\n")
}

func TestFunctionalTrialUsersSDKScript(t *testing.T) {
	t.Parallel()
	script := filepath.Join(trialUsersFiles, "sdk.sh")
	f := newTrialUsersFake(t, nil)
	d := t.TempDir()
	for _, p := range []string{"go/bin", "jdk/lib", "zig"} {
		require.NoError(t, os.MkdirAll(filepath.Join(d, p), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(d, "go/bin/go"), nil, 0o755))
	for _, p := range []string{"", "go", "go/bin", "go/bin/go", "jdk", "jdk/lib", "zig"} { // whatever the umask
		require.NoError(t, os.Chmod(filepath.Join(d, p), 0o755))
	}
	out, errOut, code := f.run(t, script, d)
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "", out, "all readable says nothing")

	require.NoError(t, os.WriteFile(filepath.Join(d, "jdk/lib/a"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(d, "jdk/lib/b"), nil, 0o640))
	require.NoError(t, os.Chmod(filepath.Join(d, "jdk/lib/b"), 0o640))
	require.NoError(t, os.Chmod(filepath.Join(d, "zig"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(d, "go/bin/w"), nil, 0o666))
	require.NoError(t, os.Chmod(filepath.Join(d, "go/bin/w"), 0o666))
	out, errOut, code = f.run(t, script, d)
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "UNREADABLE jdk 2 "+filepath.Join(d, "jdk/lib/a")+"\nUNREADABLE zig 1 "+filepath.Join(d, "zig")+"\nWRITABLE "+filepath.Join(d, "go/bin/w")+"\n",
		strings.Replace(out, filepath.Join(d, "jdk/lib/b"), filepath.Join(d, "jdk/lib/a"), 1), "find's order within a toolchain is the filesystem's")

	out, _, _ = f.run(t, script, filepath.Join(d, "none"))
	assert.Equal(t, "ABSENT "+filepath.Join(d, "none")+"\n", out)
}

// Fails closed: runuser that cannot run as the user, and test failing for another reason than "no", are errors.
func TestFunctionalTrialUsersReachScript(t *testing.T) {
	t.Parallel()
	f := newTrialUsersFake(t, map[string]string{
		"groups":         "trial1 trial1\ntrial2 trial2\ntrial3 trial3\ntrial4 trial4 nova\ntrial5 trial5\ntrial6 trial6\n",
		"reach":          "trial1 -x /home/nova 0\ntrial3 -r /home/nova 2\n",
		"runuser-broken": "trial2\n",
		"sudo":           "trial5\n",
	})
	out, errOut, code := f.run(t, filepath.Join(trialUsersFiles, "reach.sh"), "trial1 trial2 trial3 trial4 trial5 trial6", "/home/nova", "/home/nova/.ssh")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "REACHES trial1 /home/nova\n"+
		"ERROR trial2 runuser cannot run as it\n"+
		"ERROR trial3 test -r /home/nova exit 2\n"+
		"GROUPS trial4 trial4 nova\n"+
		"SUDO trial5\n", out)
}

func TestFunctionalTrialUsersRemovalScripts(t *testing.T) {
	t.Parallel()
	f := newTrialUsersFake(t, map[string]string{
		"passwd":      trialUsersPasswd + "trial3:x:996:996::/home/trial3:/bin/sh\ntrial4:x:1004:1004::/var/lib/nova-trial/home/trial4:/bin/sh\n",
		"groups":      "nova nova sudo trial1\n",
		"running.998": "1\n",
	})
	out, errOut, code := f.run(t, filepath.Join(trialUsersFiles, "found.sh"), "/var/lib/nova-trial")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "USER trial1 998\nRUNNING trial1\nUSER trial2 997\n", out, "only system accounts whose home is the root's")

	out, errOut, code = f.run(t, filepath.Join(trialUsersFiles, "leave.sh"), "nova", "trial1", "trial2")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "LEFT trial1\n", out)
	log, err := os.ReadFile(filepath.Join(f.dir, "log"))
	require.NoError(t, err)
	assert.Equal(t, "gpasswd -d nova trial1\n", string(log))

	d := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(d, "tmp/x"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(d, "tmp/x/f"), nil, 0o644))
	me := strconv.Itoa(os.Getuid())
	out, errOut, code = f.run(t, filepath.Join(trialUsersFiles, "leftovers.sh"), me+" 4242", filepath.Join(d, "tmp"), filepath.Join(d, "none"))
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "LEFTOVER "+me+" 3 "+filepath.Join(d, "tmp")+"\n", out)
}

// nova-trial-reset with its root and PATH pointed at a fixture: the two lines the play and this test rewrite.
func trialUsersReset(t *testing.T, f trialUsersFake, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(trialUsersFiles, "nova-trial-reset"))
	require.NoError(t, err)
	text := string(b)
	for _, line := range []string{"\nroot=/var/lib/nova-trial\n", "\nPATH=/usr/sbin:/usr/bin:/sbin:/bin\n"} {
		require.Equal(t, 1, strings.Count(text, line), line)
	}
	text = strings.Replace(text, "\nroot=/var/lib/nova-trial\n", "\nroot="+root+"\n", 1)
	text = strings.Replace(text, "\nPATH=/usr/sbin:/usr/bin:/sbin:/bin\n", "\nPATH="+f.bin+"\n", 1)
	p := filepath.Join(t.TempDir(), "nova-trial-reset")
	require.NoError(t, os.WriteFile(p, []byte(text), 0o755))
	return p
}

func TestFunctionalTrialUsersResetRefuses(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	f := newTrialUsersFake(t, map[string]string{"passwd": trialUsersPasswd + "trial7:x:1007:1007::" + root + "/home/trial7:/bin/sh\n" +
		"trial8:x:995:995::/home/trial8:/usr/sbin/nologin\n"})
	reset := trialUsersReset(t, f, root)
	for _, args := range [][]string{{}, {"root"}, {"trial"}, {"trial0"}, {"trial01"}, {"trial1x"}, {"../trial1"}, {"trial-1"},
		{"trial1", "trial2"}, {"nova"}, {"--kill"}, {"--kill", "root"}, {"--kill", "trial1", "trial2"}, {"trial1", "--kill"}, {"--wipe", "trial1"}} {
		_, errOut, code := f.run(t, reset, args...)
		assert.Equal(t, 2, code, "%q: %s", args, errOut)
		assert.Contains(t, errOut, "run: nova-trial-reset [--kill] trial<K>")
	}
	for _, u := range []string{"trial3", "trial7", "trial8"} { // no such user; uid 1000 or above; home elsewhere
		_, errOut, code := f.run(t, reset, u)
		assert.Equal(t, 1, code, "%s: %s", u, errOut)
	}
	log, _ := os.ReadFile(filepath.Join(f.dir, "log")) // ignored: absent means nothing was killed
	assert.Empty(t, string(log), "a refused name kills nothing")
}

// A full reset kills every process of the user, pass after pass, empties its three directories and gives
// each back its owner and mode.
func TestFunctionalTrialUsersResetKillsAndEmpties(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	f := newTrialUsersFake(t, map[string]string{
		"passwd":      "trial2:x:997:997::" + root + "/home/trial2:/usr/sbin/nologin\n",
		"running.997": "2\n", // one process forked past the first pass
	})
	outside := filepath.Join(t.TempDir(), "keep")
	require.NoError(t, os.WriteFile(outside, []byte("x"), 0o644))
	for _, d := range []string{"home/trial2/.cache", "slot2/work/deep", "out/slot2", "slot1/other"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o755))
	}
	require.NoError(t, os.Chmod(filepath.Join(root, "out/slot2"), 0o777)) // a trial may chmod its own directory
	require.NoError(t, os.WriteFile(filepath.Join(root, "slot2/work/deep/f"), nil, 0o400))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "out/slot2/link")))
	require.NoError(t, os.WriteFile(filepath.Join(root, "slot1/other/f"), nil, 0o644))

	out, errOut, code := f.run(t, trialUsersReset(t, f, root), "trial2")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "TRIAL-RESET user=trial2 uid=997 passes=2\n", out)
	for d, mode := range map[string]os.FileMode{"home/trial2": 0o700, "slot2": 0o700, "out/slot2": 0o750} {
		e, err := os.ReadDir(filepath.Join(root, d))
		require.NoError(t, err, "the directory itself stays")
		assert.Empty(t, e, d)
		fi, err := os.Stat(filepath.Join(root, d))
		require.NoError(t, err)
		assert.Equal(t, mode, fi.Mode().Perm(), d)
	}
	_, err := os.Stat(outside)
	assert.NoError(t, err, "a link is removed, never what it names")
	_, err = os.Stat(filepath.Join(root, "slot1/other/f"))
	assert.NoError(t, err, "another slot is left alone")
	log, err := os.ReadFile(filepath.Join(f.dir, "log"))
	require.NoError(t, err)
	assert.Equal(t, "kill-as 997\nkill-as 997\n"+
		"chown trial2:trial2 "+root+"/home/trial2\nchown trial2:trial2 "+root+"/slot2\nchown trial2:trial2 "+root+"/out/slot2\n", string(log),
		"each pass kills every process of the user at once, as the user")

	// a missing directory is refused
	require.NoError(t, os.Remove(filepath.Join(root, "out/slot2")))
	_, errOut, code = f.run(t, trialUsersReset(t, f, root), "trial2")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "out/slot2 is not a directory")
}

// --kill kills, and leaves every directory as it is: the worker runs it the moment a wall returns.
func TestFunctionalTrialUsersResetKillOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	f := newTrialUsersFake(t, map[string]string{
		"passwd":      "trial3:x:996:996::" + root + "/home/trial3:/usr/sbin/nologin\n",
		"running.996": "1\n",
	})
	require.NoError(t, os.MkdirAll(filepath.Join(root, "out/slot3"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "out/slot3/result"), []byte("r"), 0o644))
	out, errOut, code := f.run(t, trialUsersReset(t, f, root), "--kill", "trial3")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "TRIAL-KILL user=trial3 uid=996 passes=1\n", out)
	_, err := os.Stat(filepath.Join(root, "out/slot3/result"))
	assert.NoError(t, err, "the output stays for the worker to read")
	log, err := os.ReadFile(filepath.Join(f.dir, "log"))
	require.NoError(t, err)
	assert.Equal(t, "kill-as 996\n", string(log))

	// nothing running: no pass, no signal
	f = newTrialUsersFake(t, map[string]string{"passwd": "trial3:x:996:996::" + root + "/home/trial3:/usr/sbin/nologin\n"})
	out, errOut, code = f.run(t, trialUsersReset(t, f, root), "--kill", "trial3")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, "TRIAL-KILL user=trial3 uid=996 passes=0\n", out)
}

// A zombie of the trial user runs nothing, so it never holds a reset (it once kept a slot "still running" after 50
// passes, its parent the login's sudo, stopped): a stopped parent is continued so it reaps, before the kill of each pass
// and while zombies are left; one that never reaps is reported and left alone, whatever its command line says: a pid
// from a snapshot may name another process by the time of a signal, and a command line is whatever its process wrote.
func TestFunctionalTrialUsersResetZombies(t *testing.T) {
	t.Parallel()
	const (
		pid1     = "    1     0     0 Ss   /sbin/pid1\n"
		sudo     = "  700   600  1000 T    sudo -n -u trial2 /opt/nova/trial/bin/nova-sandbox --system-roots minimal -- sh\n"
		zombie   = "  701   700   997 Z    [sh] <defunct>\n"
		zombie2  = "  702   700   997 Z    [opencode] <defunct>\n"
		live     = "  701   700   997 T    sh -c x\n"
		otherCmd = "  700   600     0 T    python3 /srv/runner.py -u trial2\n"
		sudo3    = "  700   600  1000 T    sudo -n -u trial3 sh -c x -u trial2\n"
		sandbox  = "  700   600     0 S    /opt/nova/trial/bin/nova-sandbox --read /x --write ROOT/slot2 -- sh\n"
	)
	root := t.TempDir()
	cont10 := strings.Repeat("kill -CONT 700\n", 10)
	for _, tc := range []struct {
		name   string
		ps     []string
		passes int
		log    string
		errOut string
	}{
		{"reaped once its stopped parent runs", []string{pid1 + sudo + zombie + zombie2, pid1 + sudo + zombie + zombie2, pid1}, 0,
			"kill -CONT 700\n", ""},
		{"a live process, then its zombie", []string{pid1 + sudo + live, pid1 + sudo + zombie, pid1 + sudo + zombie, pid1}, 1,
			"kill-as 997\nkill -CONT 700\nkill -CONT 700\n", ""},
		{"a zombie leader whose threads run is killed", []string{pid1 + "  450     1   997 Zl   [leader] <defunct>\n", pid1}, 1,
			"kill-as 997\n", ""},
		{"a backslash-c in one row hides no row after it", []string{pid1 + "  300   400   997 Z    [\\c] <defunct>\n" +
			"  400     1   997 S    python3 evil.py\n", pid1}, 1, "kill-as 997\n", ""},
		{"the trial's wedged sudo is reported, not killed", []string{pid1 + sudo + zombie + zombie2}, 0,
			cont10, "nova-trial-reset: trial2 leaves 2 zombie(s) of parent 700, not killed (pid ppid uid state command: 700 600 1000 T sudo -n -u trial2"},
		{"the trial's wedged nova-sandbox is reported, not killed", []string{pid1 + strings.ReplaceAll(sandbox, "ROOT", root) + zombie}, 0,
			"", "nova-trial-reset: trial2 leaves 1 zombie(s) of parent 700, not killed"},
		{"another parent is reported", []string{pid1 + otherCmd + zombie}, 0,
			cont10, "nova-trial-reset: trial2 leaves 1 zombie(s) of parent 700, not killed (pid ppid uid state command: 700 600 0 T python3 /srv/runner.py -u trial2)"},
		{"another trial's sudo is reported", []string{pid1 + sudo3 + zombie}, 0,
			cont10, "nova-trial-reset: trial2 leaves 1 zombie(s) of parent 700, not killed"},
		{"a long command line is cut to 200 bytes", []string{pid1 + "  700   600  1000 S    " + strings.Repeat("x", 5000) + "\n" + zombie}, 0,
			"", "command: 700 600 1000 S " + strings.Repeat("x", 200-len("700 600 1000 S ")) + ")"},
	} {
		files := map[string]string{"passwd": "trial2:x:997:997::" + root + "/home/trial2:/usr/sbin/nologin\n"}
		for i, p := range tc.ps {
			files["ps."+strconv.Itoa(i+1)] = p
		}
		f := newTrialUsersFake(t, files)
		out, errOut, code := f.run(t, trialUsersReset(t, f, root), "--kill", "trial2")
		assert.Equal(t, 0, code, "%s: %s", tc.name, errOut)
		assert.Equal(t, "TRIAL-KILL user=trial2 uid=997 passes="+strconv.Itoa(tc.passes)+"\n", out, tc.name)
		log, _ := os.ReadFile(filepath.Join(f.dir, "log")) // ignored: absent means no signal
		assert.Equal(t, tc.log, string(log), tc.name)
		assert.NotRegexp(t, `(?m)^kill -KILL`, string(log), "%s: no parent is ever killed", tc.name)
		if tc.errOut == "" {
			assert.Empty(t, errOut, tc.name)
		} else {
			assert.Contains(t, errOut, tc.errOut, tc.name)
		}
	}
}

// The kill fails closed. A ps or awk that fails, a ps that lists no pid 1, a kill that fails, or a process of the user
// running again after the kill ends the reset with a refusal and
// a non-zero status, never with TRIAL-KILL or TRIAL-RESET, which the worker would read as "nothing of the trial runs".
func TestFunctionalTrialUsersResetFailsClosed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "out/slot2"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "out/slot2/result"), []byte("r"), 0o644))
	for _, tc := range []struct {
		name   string
		files  map[string]string
		errOut string
	}{
		{"ps fails", map[string]string{"ps.exit": "2\n", "running.997": "1\n"}, "nova-trial-reset: ps failed (exit 2), so the processes of trial2 are unknown"},
		{"ps fails with status 1", map[string]string{"ps.exit": "1\n"}, "nova-trial-reset: ps failed (exit 1)"},
		{"ps answers nothing", map[string]string{"ps.empty": "", "running.997": "1\n"}, "nova-trial-reset: ps listed no pid 1, so the processes of trial2 are unknown"},
		{"the kill as the user fails", map[string]string{"setpriv.exit": "126\n", "running.997": "1\n"}, "nova-trial-reset: the kill as trial2 failed (exit 126)"},
		{"awk fails", map[string]string{"awk.exit": "2\n", "running.997": "1\n"}, "nova-trial-reset: "},
		{"a process starts again after the kill", map[string]string{"ps.1": "    1     0     0 Ss   /sbin/init\n",
			"ps.2": "    1     0     0 Ss   /sbin/init\n  500     1   997 S    sh -c x\n"}, "nova-trial-reset: trial2 runs 1 process(es) again after the kill"},
	} {
		for _, args := range [][]string{{"--kill", "trial2"}, {"trial2"}} {
			files := map[string]string{"passwd": "trial2:x:997:997::" + root + "/home/trial2:/usr/sbin/nologin\n"}
			for k, v := range tc.files {
				files[k] = v
			}
			f := newTrialUsersFake(t, files)
			out, errOut, code := f.run(t, trialUsersReset(t, f, root), args...)
			assert.Equal(t, 1, code, "%s %q: %s", tc.name, args, errOut)
			assert.Empty(t, out, "%s %q: no TRIAL-KILL or TRIAL-RESET", tc.name, args)
			assert.Contains(t, errOut, tc.errOut, "%s %q", tc.name, args)
			assert.Contains(t, errOut, "run: nova-trial-reset [--kill] trial<K>", "%s %q", tc.name, args)
			_, err := os.Stat(filepath.Join(root, "out/slot2/result"))
			assert.NoError(t, err, "%s %q: nothing is emptied", tc.name, args)
		}
	}
}

// The caller's resource limits reach the script through sudo. Under an address-space limit procps answers "none"
// (status 1 from pgrep at 6 MB on amd-1, 2026-12-12), so the script lifts the limits before anything runs: the kill
// still sees and kills the trial's process. Before the fix this run printed TRIAL-KILL passes=0 and signalled nothing.
func TestFunctionalTrialUsersResetLiftsCallerLimits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("an address-space limit is Linux's: macOS refuses RLIMIT_AS")
	}
	t.Parallel()
	root := t.TempDir()
	f := newTrialUsersFake(t, map[string]string{
		"passwd":            "trial3:x:996:996::" + root + "/home/trial3:/usr/sbin/nologin\n",
		"running.996":       "1\n",
		"procps.needs-room": "",
	})
	reset := trialUsersReset(t, f, root)
	// the caller's soft limit, as nova would carry it into sudo; 1 GiB is room for dash and the stand-ins
	cmd := exec.Command(trialUsersShell(), "-c", `ulimit -Sv 1048576 || exit 99; exec "$0" "$@"`, trialUsersShell(), reset, "--kill", "trial3")
	cmd.Env = []string{"PATH=" + f.bin, "FAKE=" + f.dir, "LC_ALL=C"}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	require.NoError(t, cmd.Run(), errb.String())
	assert.Equal(t, "TRIAL-KILL user=trial3 uid=996 passes=1\n", out.String())
	log, err := os.ReadFile(filepath.Join(f.dir, "log"))
	require.NoError(t, err, "the process was signalled")
	assert.Equal(t, "kill-as 996\n", string(log))
}
