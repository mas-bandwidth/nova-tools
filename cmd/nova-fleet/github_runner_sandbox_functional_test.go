//go:build functional

package main

import (
	"io/fs"
	"os"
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
	parseBind := func(v string) (src, dst string) {
		src, dst, ok := strings.Cut(v, ":")
		if !ok {
			return src, src
		}
		dst, _, _ = strings.Cut(dst, ":")
		return src, dst
	}
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "BindPaths="); ok {
			src, dst := parseBind(v)
			source[dst] = src
			if strings.HasPrefix(src, dir+"/") || src == dir {
				boundOwn[dst] = true
			}
		}
	}
	// nexus keeps its drivers' sockets in /var/tmp so that no sandbox reaches them: /tmp, /var/tmp and TMPDIR are three directories
	for _, p := range []string{"/tmp", "/var/tmp"} {
		for dst, src := range source {
			if dst != p && dst != src && src == source[p] && source[p] != "" {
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
			if src, dst := parseBind(v); under(src, dir) {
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
			src, dst := parseBind(v)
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

func TestFunctionalRunnerUnitRecreatesBindSourcesBeforeNamespace(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerTemplateRecreatesBindSourcesBeforeStart still runs")
	}
	me, err := user.Current()
	require.NoError(t, err)
	const dirsUnitName = "nova-runner-dirs-o-r-1"

	// 1. Fleet login (sandbox on), dedicated runner login (sandbox on), and unsandboxed units all pass
	// bindPrestartProblems, and renderRunnerUnitsDirect matches ansible-playbook byte-for-byte across all three modes.
	service, dirsService, _, home := renderRunnerUnitsWithDirs(t)
	assert.Empty(t, bindPrestartProblems(service, dirsService, dirsUnitName, me.Username, me.HomeDir, "/runners/o-r-1"))
	directSvc, directDirs, _ := renderRunnerUnitsDirect(t, runnerDirectRenderOpts{
		CurrentUser: me.Username,
		EnvHome:     home,
		PasswdHome:  me.HomeDir,
		RunnerUser:  me.Username,
		RunnerDir:   "/runners/o-r-1",
		Sandbox:     true,
	})
	assert.Equal(t, service, directSvc, "direct Go render of runner.service.j2 (fleet login, sandbox=true)")
	assert.Equal(t, dirsService, directDirs, "direct Go render of runner-dirs.service.j2 (fleet login, sandbox=true)")

	service, dirsService, _, home = renderRunnerUnitsWithDirs(t, "-e", "github_runner_user=ghrunner-t")
	assert.Empty(t, bindPrestartProblems(service, dirsService, dirsUnitName, "ghrunner-t", "/home/ghrunner-t", "/runners/o-r-1"))
	directSvc, directDirs, _ = renderRunnerUnitsDirect(t, runnerDirectRenderOpts{
		CurrentUser: me.Username,
		EnvHome:     home,
		PasswdHome:  me.HomeDir,
		RunnerUser:  "ghrunner-t",
		RunnerHome:  "/home/ghrunner-t",
		RunnerDir:   "/runners/o-r-1",
		Sandbox:     true,
	})
	assert.Equal(t, service, directSvc, "direct Go render of runner.service.j2 (dedicated login, sandbox=true)")
	assert.Equal(t, dirsService, directDirs, "direct Go render of runner-dirs.service.j2 (dedicated login, sandbox=true)")

	service, dirsService, _, home = renderRunnerUnitsWithDirs(t, "-e", "github_runner_sandbox=false")
	assert.Empty(t, bindPrestartProblems(service, dirsService, dirsUnitName, me.Username, me.HomeDir, "/runners/o-r-1"))
	directSvc, directDirs, _ = renderRunnerUnitsDirect(t, runnerDirectRenderOpts{
		CurrentUser: me.Username,
		EnvHome:     home,
		PasswdHome:  me.HomeDir,
		RunnerUser:  me.Username,
		RunnerDir:   "/runners/o-r-1",
		Sandbox:     false,
	})
	assert.Equal(t, service, directSvc, "direct Go render of runner.service.j2 (fleet login, sandbox=false)")
	assert.Equal(t, dirsService, directDirs, "direct Go render of runner-dirs.service.j2 (fleet login, sandbox=false)")

	// 2. Render against a real temp tree and execute the rendered /bin/sh step from runner-dirs.service.j2 across
	// faulted directory, symlink, file, mode, and missing-runner-dir states.
	root := t.TempDir()
	ghHome := filepath.Join(root, "home")
	rdir := filepath.Join(root, "o-r-1")
	require.NoError(t, os.MkdirAll(ghHome, 0o750))
	require.NoError(t, os.MkdirAll(rdir, 0o755))

	service, dirsService, _, _ = renderRunnerUnitsWithDirs(t,
		"-e", "github_runner_user=ghrunner-t",
		"-e", "github_runner_home="+ghHome,
		"-e", "github_runner_dir="+rdir,
	)
	require.Empty(t, bindPrestartProblems(service, dirsService, dirsUnitName, "ghrunner-t", ghHome, rdir))
	shArgv, err := extractRunnerUserPrestartSh(dirsService, "ghrunner-t")
	require.NoError(t, err)

	outside := filepath.Join(root, "outside")
	require.NoError(t, os.MkdirAll(outside, 0o750))
	require.NoError(t, os.Chmod(outside, 0o750))
	canary := filepath.Join(outside, "canary")
	subCanary := filepath.Join(outside, "_temp")
	require.NoError(t, os.WriteFile(canary, []byte("canary-intact"), 0o640))
	require.NoError(t, os.Chmod(canary, 0o640))
	require.NoError(t, os.WriteFile(subCanary, []byte("sub-intact"), 0o640))
	require.NoError(t, os.Chmod(subCanary, 0o640))

	runAndVerify := func(state string) {
		cmd := exec.Command(shArgv[0], shArgv[1:]...)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s: %s", state, string(out))

		for _, p := range []string{
			filepath.Join(rdir, "_work"),
			filepath.Join(rdir, "_work", "_temp"),
			filepath.Join(rdir, "_work", "_tmp"),
			filepath.Join(rdir, "_cache"),
			filepath.Join(rdir, "_cache", "ansible"),
			filepath.Join(rdir, "_cache", "ansible", "tmp"),
			filepath.Join(ghHome, ".rust-homes"),
			filepath.Join(ghHome, ".rust-homes", "o-r-1"),
			filepath.Join(ghHome, ".rust-homes", "o-r-1", "rustup"),
			filepath.Join(ghHome, ".rust-homes", "o-r-1", "cargo"),
		} {
			fi, err := os.Lstat(p)
			require.NoError(t, err, "%s: lstat %s", state, p)
			assert.Zero(t, fi.Mode()&fs.ModeSymlink, "%s: %s is a symlink", state, p)
			assert.True(t, fi.IsDir(), "%s: %s is not a directory", state, p)
			assert.Equal(t, fs.FileMode(0o755), fi.Mode().Perm(), "%s: %s mode", state, p)
		}

		vfi, err := os.Lstat(filepath.Join(rdir, "_work", "_var-tmp"))
		require.NoError(t, err, "%s: lstat _var-tmp", state)
		assert.Zero(t, vfi.Mode()&fs.ModeSymlink, "%s: _var-tmp is a symlink", state)
		assert.True(t, vfi.IsDir(), "%s: _var-tmp is not a directory", state)
		assert.Equal(t, fs.FileMode(0o700), vfi.Mode().Perm(), "%s: _var-tmp mode", state)

		ofi, err := os.Lstat(outside)
		require.NoError(t, err, state)
		assert.Equal(t, fs.FileMode(0o750), ofi.Mode().Perm(), "%s: outside dir mode touched", state)
		for p, want := range map[string]string{canary: "canary-intact", subCanary: "sub-intact"} {
			cfi, err := os.Lstat(p)
			require.NoError(t, err, state)
			assert.True(t, cfi.Mode().IsRegular(), "%s: %s not regular", state, p)
			assert.Equal(t, fs.FileMode(0o640), cfi.Mode().Perm(), "%s: %s mode touched", state, p)
			b, err := os.ReadFile(p)
			require.NoError(t, err, state)
			assert.Equal(t, want, string(b), "%s: %s content touched", state, p)
		}
	}

	// State 1: _work, _cache and .rust-homes completely missing.
	require.NoError(t, os.RemoveAll(filepath.Join(rdir, "_work")))
	require.NoError(t, os.RemoveAll(filepath.Join(rdir, "_cache")))
	require.NoError(t, os.RemoveAll(filepath.Join(ghHome, ".rust-homes")))
	runAndVerify("state 1 (_work, _cache, .rust-homes missing)")

	// State 2: _work exists, _temp, _tmp, _var-tmp, _cache, .rust-homes missing.
	for _, sub := range []string{"_temp", "_tmp", "_var-tmp"} {
		require.NoError(t, os.RemoveAll(filepath.Join(rdir, "_work", sub)))
	}
	require.NoError(t, os.RemoveAll(filepath.Join(rdir, "_cache")))
	require.NoError(t, os.RemoveAll(filepath.Join(ghHome, ".rust-homes")))
	runAndVerify("state 2 (children missing)")

	// State 3: _work/_temp symlinked to outside, _work/_var-tmp a dangling symlink, _work/_tmp a regular file.
	for _, sub := range []string{"_temp", "_tmp", "_var-tmp"} {
		require.NoError(t, os.RemoveAll(filepath.Join(rdir, "_work", sub)))
	}
	require.NoError(t, os.Symlink(outside, filepath.Join(rdir, "_work", "_temp")))
	require.NoError(t, os.Symlink(filepath.Join(root, "missing-target"), filepath.Join(rdir, "_work", "_var-tmp")))
	require.NoError(t, os.WriteFile(filepath.Join(rdir, "_work", "_tmp"), []byte("file"), 0o644))
	runAndVerify("state 3 (live symlink, dangling symlink, regular file)")

	// State 4: _work itself symlinked to outside (which holds canary and _temp).
	require.NoError(t, os.RemoveAll(filepath.Join(rdir, "_work")))
	require.NoError(t, os.Symlink(outside, filepath.Join(rdir, "_work")))
	runAndVerify("state 4 (_work symlinked to outside)")

	// State 5: _work/_var-tmp pre-existing with mode 0755 and _work/_temp pre-existing with mode 0700.
	require.NoError(t, os.Chmod(filepath.Join(rdir, "_work", "_var-tmp"), 0o755))
	require.NoError(t, os.Chmod(filepath.Join(rdir, "_work", "_temp"), 0o700))
	runAndVerify("state 5 (wrong existing modes 0755 and 0700)")

	// State 6: missing or symlinked runner dir fails cleanly without creating a hollow runner dir.
	require.NoError(t, os.RemoveAll(rdir))
	out, err := exec.Command(shArgv[0], shArgv[1:]...).CombinedOutput()
	require.Error(t, err, "missing runner dir must fail: %s", string(out))
	_, statErr := os.Lstat(rdir)
	assert.True(t, os.IsNotExist(statErr), "missing runner dir must not be created")

	require.NoError(t, os.Symlink(outside, rdir))
	out, err = exec.Command(shArgv[0], shArgv[1:]...).CombinedOutput()
	require.Error(t, err, "symlinked runner dir must fail: %s", string(out))
}
