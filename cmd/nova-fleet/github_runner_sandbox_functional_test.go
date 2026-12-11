//go:build functional

package main

import (
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// github_runner_sandbox_functional_test.go: a Linux runner's jobs write only their own work dir and the caches the role
// lists (the unit's sandbox, roles/github-runner/templates/runner.service.j2): never /tmp or /var/tmp (a 16G tmpfs a test's
// leftovers filled, 2026-12-03), never the runner login's home, never another runner's directory. The unit is rendered
// through ansible's templar as the play reads it; sandboxProblems reads the rendered unit the way systemd does (the file
// system read-only under ProtectSystem=strict, only the ReadWritePaths open, private /tmp and /var/tmp binds) and names each
// way a job could still write somewhere else. The planted tests prove it goes red for a write to /tmp, to $HOME and to a
// sibling runner's directory, so a unit that opened any of them cannot pass. No clock, no network, nothing started.

// sandboxProblems is every way the unit lets a job of runner dir (a sibling of the runners in base) write outside its own
// work dir and the listed caches. Empty is a unit whose write set is only what the role lists.
func sandboxProblems(unit, home, dir, base string) []string {
	var problems []string
	lines := strings.Split(unit, "\n")
	has := func(prefix string) bool {
		for _, l := range lines {
			if strings.HasPrefix(l, prefix) {
				return true
			}
		}
		return false
	}
	boundOwn := map[string]bool{} // destinations of a BindPaths whose source is the runner's own directory
	source := map[string]string{}
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "BindPaths="); ok {
			src, dst, _ := strings.Cut(v, ":")
			source[dst] = src
			if strings.HasPrefix(src, dir+"/") || src == dir {
				boundOwn[dst] = true
			}
		}
	}
	// nexus keeps its drivers' sockets in /var/tmp so that no sandbox reaches them: /tmp, /var/tmp and TMPDIR are three directories
	for _, p := range []string{"/tmp", "/var/tmp"} {
		for dst, src := range source {
			if dst != p && src == source[p] && source[p] != "" {
				problems = append(problems, p+" is the same directory as "+dst+": a sandbox granted the one reaches the other")
			}
		}
	}
	if !has("ProtectSystem=strict") {
		problems = append(problems, "ProtectSystem=strict is missing: the whole file system is writable to the login")
	}
	if !has("ProtectHome=read-only") {
		problems = append(problems, "ProtectHome=read-only is missing: with ProtectSystem=strict alone a ReadWritePaths entry under /home leaves all of /home writable (the login's home and every sibling runner's directory)")
	}
	// /tmp and /var/tmp are each a private directory of the runner's own bound over them: a job's write there lands in its
	// own work dir and nowhere else (the host's shared tmpfs is never reached)
	for _, p := range []string{"/tmp", "/var/tmp"} {
		if !boundOwn[p] {
			problems = append(problems, p+" is not a bind of a directory of the runner's own: a job writes the host's "+p)
		}
	}
	under := func(p, root string) bool { return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/") }
	binds := map[string]bool{} // destinations of a BindPaths whose source is the runner's own directory
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "BindPaths="); ok {
			if src, dst, _ := strings.Cut(v, ":"); under(src, dir) {
				binds[dst] = true
			}
		}
	}
	own := false
	for _, l := range lines {
		v, ok := strings.CutPrefix(l, "ReadWritePaths=")
		if !ok {
			continue
		}
		p := strings.TrimPrefix(v, "-")
		switch {
		case p == dir:
			own = true
		case under(p, dir), binds[p]:
		case p == "/" || under(dir, p) && p != dir:
			problems = append(problems, "ReadWritePaths="+p+" holds the runner's directory and everything around it")
		case under(p, "/tmp") || under(p, "/var/tmp"):
			problems = append(problems, "ReadWritePaths="+p+" is writable in /tmp or /var/tmp")
		case p == home || under(home, p):
			problems = append(problems, "ReadWritePaths="+p+" is the runner login's home, or above it")
		case under(p, base) && !under(p, dir):
			problems = append(problems, "ReadWritePaths="+p+" is another runner's directory")
		}
	}
	if !own {
		problems = append(problems, "ReadWritePaths does not name the runner's own directory "+dir)
	}
	tmp := ""
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "Environment=TMPDIR="); ok {
			tmp = v
		}
	}
	// TMPDIR is the runner's own directory, or the short path the unit binds the runner's own _work/_temp at
	okTmp := under(tmp, dir)
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "BindPaths="); ok {
			src, dst, _ := strings.Cut(v, ":")
			okTmp = okTmp || tmp != "" && under(tmp, dst) && under(src, dir)
		}
	}
	if !okTmp {
		problems = append(problems, "TMPDIR="+tmp+" is not under the runner's own directory, nor a bind of its _work/_temp")
	}
	return problems
}

func TestRunnerUnitSandboxWritesOnlyItsOwnWorkDir(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerSandboxIsInTheTemplate still runs")
	}
	service, _, _ := renderRunnerUnits(t)
	me, err := user.Current()
	require.NoError(t, err)
	home := me.HomeDir // the login's own home: ansible's user_dir, github_runner_home
	base := "/runners"
	dir := "/runners/o-r-1"
	assert.Empty(t, sandboxProblems(service, home, dir, base), service)
	assert.Contains(t, service, "\nReadWritePaths=/runners/o-r-1\n")
	assert.Contains(t, service, "\nReadWritePaths="+home+"/.cache/staticcheck\n", "a lint cache jobs use is named, not all of ~/.cache")
	assert.NotContains(t, service, "ReadWritePaths=-"+home+"/.cache\n")
	assert.Contains(t, service, "\nEnvironment=ANSIBLE_LOCAL_TEMP=/runners/o-r-1/_cache/ansible/tmp\n", "ansible's temp is inside the runner directory")
	assert.Contains(t, service, "\nBindPaths=/runners/o-r-1/_work/_tmp:/tmp\n", "a job's /tmp write lands in its own work dir")
	assert.NotContains(t, service, "InaccessiblePaths")
	assert.Contains(t, service, "\nProtectSystem=strict\nProtectHome=read-only\n")

	// the record's cache dirs under the login's home are opened as the record names them, and nothing else of the home
	rec := `{"nova_runner_env": {"CCACHE_DIR": "` + filepath.Join(home, ".cache/cc") + `", "HEX_HOME": "/opt/hex", "JAVA_HOME": "` + home + `/jdk"}}`
	service, _, _ = renderRunnerUnits(t, "-e", rec)
	assert.Empty(t, sandboxProblems(service, home, dir, base), service)
	assert.Contains(t, service, "\nReadWritePaths="+home+"/.cache/cc\n")
	assert.NotContains(t, service, "ReadWritePaths=-/opt/hex", "a record path outside the login's home is not opened")
	assert.NotContains(t, service, "ReadWritePaths=-"+home+"/jdk", "only the cache and tool-home keys open a path, not JAVA_HOME")

	// a runner login of its own also writes its own rustup and cargo homes, and no other runner's
	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t")
	assert.Empty(t, sandboxProblems(service, "/home/ghrunner-t", dir, base), service)
	assert.Contains(t, service, "\nReadWritePaths=/home/ghrunner-t/.rust-homes/o-r-1\n")

	// rootless podman (containers.yml sets github_runner_uid): a runner login of its own's run root on its per-boot
	// /run/nova-runner/<uid> from systemd-tmpfiles (it has no user manager to wait for), and its storage, both writable; without the uid neither line is written (amd-1 and hulk,
	// 2026-12-04: "boot ID differs" with a run root on disk, a read-only ~/.local/share/containers under ProtectHome)
	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t", "-e", "github_runner_uid=1234")
	assert.Empty(t, sandboxProblems(service, "/home/ghrunner-t", dir, base), service)
	assert.Contains(t, service, "\nEnvironment=XDG_RUNTIME_DIR=/run/nova-runner/1234\nEnvironment=CONTAINERS_CONF_OVERRIDE=/etc/nova-runner-containers.conf\n")
	assert.Contains(t, service, "\nReadWritePaths=-/run/nova-runner/1234\nReadWritePaths=-/home/ghrunner-t/.local/share/containers\n")
	assert.Contains(t, service, "\nAfter=systemd-tmpfiles-setup.service\n")
	assert.NotContains(t, service, "user@1234", "a runner login of its own has no user manager")
	assert.NotContains(t, service, "RestrictAddressFamilies", "AF_VSOCK is closed on WSL2 only")
	vs, _, _ := renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t", "-e", "github_runner_uid=1234", "-e", "github_runner_deny_vsock=true")
	assert.Contains(t, vs, "\nRestrictAddressFamilies=~AF_VSOCK\n", "no job reaches the Windows host's vsock services")
	assert.NotContains(t, service, "ReadWritePaths=-/home/ghrunner-t/.local/share\n", "only podman's storage, not all of ~/.local/share")
	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t")
	assert.NotContains(t, service, "XDG_RUNTIME_DIR")
	assert.NotContains(t, service, "/run/user/")

	// the switch off is the one way out, and says so: no sandbox lines at all
	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_sandbox=false")
	assert.NotContains(t, service, "ProtectSystem")
	assert.NotEmpty(t, sandboxProblems(service, home, dir, base))

	// planted at the role: an extra write path naming /tmp, the home, or a sibling runner each turns the unit red
	for name, extra := range map[string]string{"/tmp scratch": "/tmp/x", "/var/tmp scratch": "/var/tmp/x", "the home": home, "a sibling runner": "/runners/o-r-2"} {
		service, _, _ = renderRunnerUnits(t, "-e", `{"github_runner_write_extra": ["`+extra+`"]}`)
		assert.NotEmpty(t, sandboxProblems(service, home, dir, base), "planted: github_runner_write_extra names "+name)
	}
}

// Every cache the write set names under the login's home is made by the play before the unit starts and named by the
// unit without `-`: an optional entry whose path was missing was skipped, the cache stayed read-only under ProtectHome,
// and the job's own `mkdir -p` failed (hulk, 2026-12-04: CCACHE_DIR /home/ghrunner/.cache/rocketnet-ccache missing, every
// rocketnet ccache step "mkdir: Read-only file system"). Rendered through ansible's templar, as the play reads it.
func TestRunnerWriteSetCachesAreMadeNeverSkipped(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerWriteSetCachesAreMadeBeforeTheUnits still runs")
	}
	for _, login := range []string{"", "ghrunner-t"} {
		home := "/home/ghrunner-t"
		args := []string{"-e", "github_runner_user=ghrunner-t"}
		if login == "" {
			me, err := user.Current()
			require.NoError(t, err)
			home, args = me.HomeDir, nil
		}
		rec := `{"nova_runner_env": {"CCACHE_DIR": "` + home + `/.cache/rocketnet-ccache", "NUGET_PACKAGES": "` + home + `/.nuget/packages", "HEX_HOME": "/opt/hex"}, "github_runner_write_extra": ["` + home + `/.cache/extra", "/srv/elsewhere"]}`
		service, caches := renderRunnerWriteCaches(t, append(args, "-e", rec)...)
		for _, want := range []string{home + "/.cache/rocketnet-ccache", home + "/.nuget/packages", home + "/.cache/go-build", home + "/.cache/extra"} {
			assert.Contains(t, caches, want, "the play makes it before the unit starts")
		}
		assert.NotContains(t, caches, "/opt/hex", "only caches under the login's home are made")
		assert.NotContains(t, caches, "/srv/elsewhere", "only caches under the login's home are made")
		for _, c := range caches {
			assert.True(t, strings.HasPrefix(c, home+"/"), "a made cache lies under the login's home: "+c)
			assert.Contains(t, service, "\nReadWritePaths="+c+"\n", "the unit opens the made cache")
		}
		for _, l := range strings.Split(service, "\n") {
			p, ok := strings.CutPrefix(l, "ReadWritePaths=-")
			if !ok || !strings.HasPrefix(p, home+"/") {
				continue
			}
			assert.Contains(t, []string{home + "/.cargo", home + "/.rustup"}, p, "an optional entry under the login's home hides a missing cache: "+l)
		}
		assert.Contains(t, service, "\nReadWritePaths=-/srv/elsewhere\n", "a path outside the home stays optional")
	}
}

// The checker itself, planted on a good unit: each way of opening a write outside the work dir is found, by name, and
// the good unit is clean. Plain text in, no ansible.
func TestSandboxProblemsGoesRedForEveryOtherWrite(t *testing.T) {
	t.Parallel()
	good := "Environment=TMPDIR=/srv/runner-tmp\nProtectSystem=strict\nProtectHome=read-only\nBindPaths=/runners/o-r-1/_work/_temp:/srv/runner-tmp\nBindPaths=/runners/o-r-1/_work/_var-tmp:/var/tmp\nBindPaths=/runners/o-r-1/_work/_tmp:/tmp\nReadWritePaths=/runners/o-r-1\nReadWritePaths=/srv/runner-tmp\nReadWritePaths=-/home/g/.cache/go-build\n"
	require.Empty(t, sandboxProblems(good, "/home/g", "/runners/o-r-1", "/runners"))
	plant := func(old, new string) []string {
		require.Contains(t, good, old)
		return sandboxProblems(strings.Replace(good, old, new, 1), "/home/g", "/runners/o-r-1", "/runners")
	}
	assert.Contains(t, strings.Join(plant("ReadWritePaths=-/home/g/.cache/go-build", "ReadWritePaths=/tmp/x"), "\n"), "/tmp or /var/tmp", "a write to /tmp")
	assert.Contains(t, strings.Join(plant("ReadWritePaths=-/home/g/.cache/go-build", "ReadWritePaths=/var/tmp/nova-reserve"), "\n"), "/tmp or /var/tmp", "a write to /var/tmp")
	assert.Contains(t, strings.Join(plant("ReadWritePaths=-/home/g/.cache/go-build", "ReadWritePaths=/home/g"), "\n"), "login's home", "a write to $HOME")
	assert.Contains(t, strings.Join(plant("ReadWritePaths=-/home/g/.cache/go-build", "ReadWritePaths=/home"), "\n"), "login's home", "a write above $HOME")
	assert.Contains(t, strings.Join(plant("ReadWritePaths=-/home/g/.cache/go-build", "ReadWritePaths=/runners/o-r-2"), "\n"), "another runner's directory", "a write to a sibling runner")
	assert.Contains(t, strings.Join(plant("ReadWritePaths=-/home/g/.cache/go-build", "ReadWritePaths=/runners"), "\n"), "everything around it", "a write to the runners' parent")
	assert.Contains(t, strings.Join(plant("ReadWritePaths=/runners/o-r-1\n", ""), "\n"), "own directory", "no write set at all")
	assert.Contains(t, strings.Join(plant("ProtectSystem=strict\n", ""), "\n"), "ProtectSystem=strict is missing")
	assert.Contains(t, strings.Join(plant("ProtectHome=read-only\n", ""), "\n"), "ProtectHome=read-only is missing", "the measured hole: /home writable under strict alone")
	assert.Contains(t, strings.Join(plant("BindPaths=/runners/o-r-1/_work/_tmp:/tmp\n", ""), "\n"), "/tmp is not a bind of a directory of the runner's own", "the host's /tmp left open")
	assert.Contains(t, strings.Join(plant("BindPaths=/runners/o-r-1/_work/_tmp:", "BindPaths=/runners/o-r-2/_work/_tmp:"), "\n"), "/tmp is not a bind of a directory of the runner's own", "a sibling runner's directory as /tmp")
	assert.Contains(t, strings.Join(plant("BindPaths=/runners/o-r-1/_work/_tmp:", "BindPaths=/runners/o-r-1/_work/_temp:"), "\n"), "/tmp is the same directory as", "/tmp bound to the job temp")
	assert.Contains(t, strings.Join(plant("BindPaths=/runners/o-r-1/_work/_var-tmp:", "BindPaths=/runners/o-r-1/_work/_temp:"), "\n"), "/var/tmp is the same directory as", "/var/tmp bound to the job temp is reachable from every sandbox that writes TMPDIR")
	assert.Contains(t, strings.Join(plant("TMPDIR=/srv/runner-tmp", "TMPDIR=/var/lib/x"), "\n"), "TMPDIR=/var/lib/x is not under")
	assert.Contains(t, strings.Join(plant("BindPaths=/runners/o-r-1/_work/_temp:", "BindPaths=/runners/o-r-2/_work/_temp:"), "\n"), "TMPDIR=/srv/runner-tmp is not under", "a bind of a sibling runner's temp is not this runner's")
}
