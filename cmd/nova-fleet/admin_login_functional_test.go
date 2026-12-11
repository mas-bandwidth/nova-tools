//go:build functional

package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ansiblePython is the interpreter ansible-playbook runs under (its shebang), which imports ansible.
func ansiblePython(t *testing.T) string {
	t.Helper()
	pb, err := exec.LookPath("ansible-playbook")
	if err != nil {
		t.Skip("ansible-playbook is not installed on this machine")
	}
	f, err := os.Open(pb)
	require.NoError(t, err)
	defer func() { _ = f.Close() }() // ignored: a read-only file
	line, _ := bufio.NewReader(f).ReadString('\n')
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "#!"))
	require.NotEmpty(t, fields, "ansible-playbook has a shebang")
	if filepath.Base(fields[0]) == "env" && len(fields) > 1 {
		p, err := exec.LookPath(fields[len(fields)-1])
		require.NoError(t, err)
		return p
	}
	return fields[0]
}

// nsHarness drives connection_plugins/nova_ssh.py offline: for each case, the login, admin login, become method and
// target, it prints the login the task logs in as and the become left on it; then reset() on a connection that took
// the admin login, with ssh's subprocess calls recorded instead of run.
const nsHarness = `
import sys
from ansible.plugins.loader import connection_loader, become_loader, init_plugin_loader
init_plugin_loader([])
connection_loader.add_directory(sys.argv[1])
from ansible.playbook.play_context import PlayContext
import ansible.plugins.connection.ssh as sshmod

def conn(login, admin, become, buser):
    c = connection_loader.get("nova_ssh", PlayContext(), "/dev/null")
    b = None
    if become:
        b = become_loader.get(become)
        c.set_become_plugin(b)
    c.set_options(var_options={"ansible_user": login, "nova_admin_login": admin, "ansible_host": "h"})
    if b:
        b.set_options(direct={"become_user": buser})
    c.update_vars({})
    return c

for case in sys.argv[2:]:
    login, admin, become, buser = (case.split(",") + ["", "", "", ""])[:4]
    c = conn(login, admin, become or None, buser)
    print("ROUTE", case, c.get_option("remote_user"), c.become.name if c.become else "-")

class R:
    def __init__(self, rc): self.returncode, self.stderr = rc, ""
sent = []
def run(cmd, **kw):
    sent.append([a.decode() if isinstance(a, bytes) else a for a in cmd])
    return R(0)
sshmod.subprocess.run = run
c = conn("nova", "root", "sudo", "root")
c.reset()
for cmd in sent:
    users = [a for a in cmd if a.startswith("User=")]
    if "-O" in cmd:
        print("RESET", cmd[cmd.index("-O") + 1], ",".join(users))
print("AFTER", c.get_option("remote_user"))
`

func TestFunctionalNovaSSHRoutes(t *testing.T) {
	t.Parallel()
	py := ansiblePython(t)
	script := filepath.Join(t.TempDir(), "harness.py")
	require.NoError(t, os.WriteFile(script, []byte(nsHarness), 0o600))
	dir, err := filepath.Abs("connection_plugins")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cases := []string{
		"nova,root,,",             // no become: the login
		"nova,root,sudo,root",     // become root: the admin login, no sudo left (it is root)
		"nova,root,sudo,ghrunner", // another login: the admin login, then sudo -u
		"nova,root,sudo,nova",     // the login itself: the login, no sudo
		"nova,,sudo,root",         // no admin login: plain ssh
		"nova,root,su,root",       // another become method: plain ssh
		"nova,rowan,sudo,root",    // an admin login that is not root keeps its sudo
	}
	out, err := exec.CommandContext(ctx, py, append([]string{"-I", "-B", script, dir}, cases...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	got := string(out)
	for _, want := range []string{
		"ROUTE nova,root,, nova -",
		"ROUTE nova,root,sudo,root root -",
		"ROUTE nova,root,sudo,ghrunner root sudo",
		"ROUTE nova,root,sudo,nova nova -",
		"ROUTE nova,,sudo,root nova sudo",
		"ROUTE nova,root,su,root nova su",
		"ROUTE nova,rowan,sudo,root rowan sudo",
	} {
		assert.Contains(t, got, want+"\n")
	}
	// reset_connection stops the shared connection of both logins, and leaves the task's login as it was
	assert.Contains(t, got, `RESET stop User="root"`)
	assert.Contains(t, got, `RESET stop User="nova"`)
	assert.Contains(t, got, "AFTER root\n")
}

// alRun is one run of admin-login.yml against this machine over the local connection, with root's tools faked by
// scripts on PATH that act on files in the run's own directory: its sudoers, its groups, its runners and the proof.
type alRun struct {
	dir, me string
}

func newALRun(t *testing.T) alRun {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("admin-login is a Linux play")
	}
	u, err := user.Current()
	require.NoError(t, err)
	if u.Uid == "0" {
		t.Skip("run as a login other than root")
	}
	ansiblePython(t)
	r := alRun{dir: t.TempDir(), me: u.Username}
	for _, d := range []string{"bin", "sudoers.d", "backup"} {
		require.NoError(t, os.MkdirAll(filepath.Join(r.dir, d), 0o755))
	}
	bin := filepath.Join(r.dir, "bin")
	write := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\nS="+r.dir+"\n"+body+"\n"), 0o755))
	}
	// the proof answers what $S/proof says
	write("ssh", `cat "$S/proof"`)
	// sudo: as ansible's become, runs the command; -l -U <login> lists its unrestricted rules; -n true (run by runuser)
	// succeeds while a NOPASSWD rule for the login is left
	write("sudo", `
if [ "$1" = -n ] && [ "$2" = -l ] && [ "$3" = -U ]; then
  cat "$S"/sudoers.d/* 2>/dev/null | grep -E "^$4[[:space:]].*ALL[[:space:]]*\$" | while read -r l; do
    case "$l" in *NOPASSWD*) echo "    (ALL) NOPASSWD: ALL" ;; *) echo "    (ALL : ALL) ALL" ;; esac
  done; exit 0
fi
if [ "$1" = -n ] && [ "$2" = true ]; then
  cat "$S"/sudoers.d/* 2>/dev/null | grep -Eq "^${FAKE_USER:-x}[[:space:]].*NOPASSWD:[[:space:]]*ALL[[:space:]]*\$"; exit
fi
while [ $# -gt 0 ]; do case "$1" in -u|-g|-p|-C|-U) shift 2 ;; -*) shift ;; *) break ;; esac; done
exec "$@"`)
	write("runuser", `[ "$1" = -u ] || exit 2; export FAKE_USER=$2; shift 3; exec "$@"`)
	write("visudo", `exit 0`)
	write("chown", `exit 0`)
	write("getent", `[ "$1" = group ] && grep "^$2:" "$S/group"`)
	write("gpasswd", `
case "$1" in
  -d) awk -F: -v OFS=: -v u="$2" -v g="$3" '$1 == g { n = split($4, m, ","); o = ""; for (i = 1; i <= n; i++) if (m[i] != u) o = o (o == "" ? "" : ",") m[i]; $4 = o } 1' "$S/group" > "$S/group.t" ;;
  -a) awk -F: -v OFS=: -v u="$2" -v g="$3" '$1 == g { $4 = ($4 == "" ? u : $4 "," u) } 1' "$S/group" > "$S/group.t" ;;
esac
mv "$S/group.t" "$S/group"`)
	write("systemctl", `
case "$1" in
  list-units) [ -s "$S/runners" ] && cut -d' ' -f1 "$S/runners" ;;
  show) grep "^${@: -1} " "$S/runners" | cut -d' ' -f2 ;;
esac
exit 0`)
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "sudoers"), []byte("root ALL=(ALL:ALL) ALL\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "proof"), []byte("PROOF uid0\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "runners"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "group"), []byte(
		"sudo:x:27:"+r.me+"\ndocker:x:999:other,"+r.me+"\nkvm:x:992:"+r.me+"\n"), 0o644))
	return r
}

func (r alRun) file(t *testing.T, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, name), []byte(body), 0o644))
}

func (r alRun) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, name))
	if os.IsNotExist(err) {
		return "<none>"
	}
	require.NoError(t, err)
	return string(b)
}

// run runs the play with the extra variables given (JSON), and returns its exit and output.
func (r alRun) run(t *testing.T, extra string) (int, string) {
	t.Helper()
	py := ansiblePython(t)
	inv := filepath.Join(r.dir, "inventory")
	require.NoError(t, os.WriteFile(inv, []byte("[bench]\nt ansible_connection=local ansible_python_interpreter="+py+
		" ansible_become_exe="+filepath.Join(r.dir, "bin", "sudo")+" ansible_user="+r.me+" nova_admin_login=root\n"), 0o644))
	vars := `{"nova_admin_login_control_node": false, "nova_admin_login_sudoers": "` + filepath.Join(r.dir, "sudoers") +
		`", "nova_admin_login_sudoers_dir": "` + filepath.Join(r.dir, "sudoers.d") + `", "nova_admin_login_backup": "` +
		filepath.Join(r.dir, "backup") + `", "nova_admin_login_wsl_probe": "` + filepath.Join(r.dir, "wsl") + `"}`
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	args := []string{"-i", inv, "admin-login.yml", "-e", vars}
	if extra != "" {
		args = append(args, "-e", extra)
	}
	cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(r.dir, "bin")+":"+os.Getenv("PATH"), "ANSIBLE_CONFIG=ansible.cfg", "ANSIBLE_NOCOLOR=1", "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else {
		require.NoError(t, err, string(out))
	}
	return code, string(out)
}

func TestFunctionalAdminLoginRefusals(t *testing.T) {
	t.Parallel()
	r := newALRun(t)
	grant := r.me + " ALL=(ALL) NOPASSWD:ALL\n"
	r.file(t, "sudoers.d/90-nova-bench", grant)

	r.file(t, "proof", "PROOF none uid=1000\n")
	code, out := r.run(t, "")
	assert.NotEqual(t, 0, code, out)
	assert.Contains(t, out, "ADMIN-LOGIN STOP t: root does not reach root from the control node")
	assert.Equal(t, grant, r.read(t, "sudoers.d/90-nova-bench"), "nothing is changed without the proof")

	r.file(t, "proof", "PROOF uid0\n")
	r.file(t, "runners", "github-runner-x.service "+r.me+"\n")
	code, out = r.run(t, "")
	assert.NotEqual(t, 0, code, out)
	assert.Contains(t, out, "ADMIN-LOGIN RUNNERS t: github-runner-x.service run as "+r.me)
	assert.Equal(t, grant, r.read(t, "sudoers.d/90-nova-bench"), "nor while a runner runs as the login")

	r.file(t, "runners", "")
	r.file(t, "wsl", "enabled\n")
	code, out = r.run(t, "")
	assert.Equal(t, 0, code, out)
	assert.Contains(t, out, "ADMIN-LOGIN t LEFT wsl-interop=on")
	assert.Equal(t, grant, r.read(t, "sudoers.d/90-nova-bench"), "nor on WSL with interop on")

	require.NoError(t, os.Remove(filepath.Join(r.dir, "wsl")))
	code, out = r.run(t, `{"nova_admin_login_control_node": true}`)
	assert.NotEqual(t, 0, code, out)
	assert.Contains(t, out, "ADMIN-LOGIN REFUSED t: it is the control node")
	assert.Equal(t, grant, r.read(t, "sudoers.d/90-nova-bench"))
}

func TestFunctionalAdminLoginStripAndRollback(t *testing.T) {
	t.Parallel()
	r := newALRun(t)
	grant := r.me + " ALL=(ALL) NOPASSWD:ALL\n"
	trial := r.me + " ALL = (root) NOPASSWD:NOSETENV: /opt/nova/trial/bin/nova-trial-reset\n"
	r.file(t, "sudoers.d/90-nova-bench", grant)
	r.file(t, "sudoers.d/90-nova-trial-users", trial)

	code, out := r.run(t, "")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "ADMIN-LOGIN t admin=root proof=uid0 removed="+filepath.Join(r.dir, "sudoers.d/90-nova-bench")+":"+r.me)
	assert.Contains(t, out, "sudo-n:"+r.me+"=no")
	assert.Equal(t, "<none>", r.read(t, "sudoers.d/90-nova-bench"), "the unrestricted grant goes")
	assert.Equal(t, trial, r.read(t, "sudoers.d/90-nova-trial-users"), "a one-command rule stays")
	assert.Equal(t, "sudo:x:27:\ndocker:x:999:other\nkvm:x:992:"+r.me+"\n", r.read(t, "group"), "privileged groups go; kvm stays")
	assert.Equal(t, grant, r.read(t, "backup/latest/sudoers.d/90-nova-bench"), "kept for the rollback")
	assert.ElementsMatch(t, []string{r.me + " sudo", r.me + " docker"}, strings.Split(strings.TrimSpace(r.read(t, "backup/latest/groups")), "\n"), "and the groups")

	code, out = r.run(t, "")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "removed=- groups=-", "a second run finds nothing")
	assert.Equal(t, grant, r.read(t, "backup/latest/sudoers.d/90-nova-bench"), "and does not lose the backup")

	code, out = r.run(t, `{"nova_admin_login_rollback": true}`)
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "rolled-back=RESTORED")
	assert.Equal(t, grant, r.read(t, "sudoers.d/90-nova-bench"), "the rollback puts the grant back")
	assert.Contains(t, r.read(t, "group"), "sudo:x:27:"+r.me+"\n")
	assert.Contains(t, r.read(t, "group"), "docker:x:999:other,"+r.me+"\n")
}

func TestFunctionalAdminLoginNoPasswdOnly(t *testing.T) {
	t.Parallel()
	r := newALRun(t)
	pw := r.me + " ALL=(ALL:ALL) ALL\n"
	r.file(t, "sudoers.d/90-nopasswd", pw+r.me+" ALL=(ALL) NOPASSWD: ALL\n")
	code, out := r.run(t, `{"nova_admin_strip_logins": ["`+r.me+`:nopasswd"]}`)
	require.Equal(t, 0, code, out)
	assert.Equal(t, pw, r.read(t, "sudoers.d/90-nopasswd"), "only the NOPASSWD rule goes; the password rule stays")
	assert.Equal(t, "sudo:x:27:"+r.me+"\ndocker:x:999:other\nkvm:x:992:"+r.me+"\n", r.read(t, "group"),
		"the sudo group (password) stays; docker (root without one) goes")
}
