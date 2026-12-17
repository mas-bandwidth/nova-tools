//go:build functional && linux

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const systemdCgroupShimSource = `
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <spawn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/vfs.h>
#include <unistd.h>

#define CGROUP2_SUPER_MAGIC 0x63677270
#ifndef POSIX_SPAWN_SETCGROUP
#define POSIX_SPAWN_SETCGROUP 0x0100
#endif

static void populate_cg(const char *path) {
	if (!path || strncmp(path, "/sys/fs/cgroup", 14) != 0) return;
	char buf[1024];
	const char *null_links[] = { "cgroup.procs", "cgroup.threads", "cgroup.subtree_control", "cgroup.kill", NULL };
	for (int i = 0; null_links[i]; i++) {
		snprintf(buf, sizeof(buf), "%s/%s", path, null_links[i]);
		int rc = symlink("/dev/null", buf);
		(void)rc;
	}
	const char *files[] = { "cgroup.controllers", "cgroup.events", "cgroup.type", "cgroup.stat", "cgroup.freeze", NULL };
	for (int i = 0; files[i]; i++) {
		snprintf(buf, sizeof(buf), "%s/%s", path, files[i]);
		int fd = open(buf, O_CREAT | O_WRONLY, 0644);
		if (fd >= 0) {
			ssize_t ignored;
			if (strcmp(files[i], "cgroup.events") == 0) {
				ignored = write(fd, "populated 0\nfrozen 0\n", 21);
			} else if (strcmp(files[i], "cgroup.type") == 0) {
				ignored = write(fd, "domain\n", 7);
			}
			(void)ignored;
			close(fd);
		}
	}
}

int posix_spawnattr_setcgroup_np(posix_spawnattr_t *attr, int cgroup) {
	(void)attr;
	(void)cgroup;
	return 0;
}

int posix_spawnattr_setflags(posix_spawnattr_t *attr, short int flags) {
	static int (*real_fn)(posix_spawnattr_t *, short int) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "posix_spawnattr_setflags");
	return real_fn(attr, (short int)(flags & ~POSIX_SPAWN_SETCGROUP));
}

int statfs(const char *path, struct statfs *buf) {
	static int (*real_fn)(const char *, struct statfs *) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "statfs");
	int r = real_fn(path, buf);
	if (r == 0 && path && strncmp(path, "/sys/fs/cgroup", 14) == 0) buf->f_type = CGROUP2_SUPER_MAGIC;
	return r;
}

int statfs64(const char *path, struct statfs64 *buf) {
	static int (*real_fn)(const char *, struct statfs64 *) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "statfs64");
	int r = real_fn(path, buf);
	if (r == 0 && path && strncmp(path, "/sys/fs/cgroup", 14) == 0) buf->f_type = CGROUP2_SUPER_MAGIC;
	return r;
}

int fstatfs(int fd, struct statfs *buf) {
	static int (*real_fn)(int, struct statfs *) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "fstatfs");
	int r = real_fn(fd, buf);
	if (r == 0) {
		char link[64], target[512];
		snprintf(link, sizeof(link), "/proc/self/fd/%d", fd);
		ssize_t n = readlink(link, target, sizeof(target) - 1);
		if (n > 0) {
			target[n] = '\0';
			if (strncmp(target, "/sys/fs/cgroup", 14) == 0) buf->f_type = CGROUP2_SUPER_MAGIC;
		}
	}
	return r;
}

int fstatfs64(int fd, struct statfs64 *buf) {
	static int (*real_fn)(int, struct statfs64 *) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "fstatfs64");
	int r = real_fn(fd, buf);
	if (r == 0) {
		char link[64], target[512];
		snprintf(link, sizeof(link), "/proc/self/fd/%d", fd);
		ssize_t n = readlink(link, target, sizeof(target) - 1);
		if (n > 0) {
			target[n] = '\0';
			if (strncmp(target, "/sys/fs/cgroup", 14) == 0) buf->f_type = CGROUP2_SUPER_MAGIC;
		}
	}
	return r;
}

int name_to_handle_at(int dirfd, const char *pathname, struct file_handle *handle, int *mount_id, int flags) {
	static int (*real_fn)(int, const char *, struct file_handle *, int *, int) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "name_to_handle_at");
	unsigned int orig_bytes = handle ? handle->handle_bytes : 0;
	int r = real_fn(dirfd, pathname, handle, mount_id, flags);
	if (r < 0 && errno == EOVERFLOW && handle && orig_bytes >= sizeof(uint64_t)) {
		struct stat st;
		if (fstatat(dirfd, pathname ? pathname : "", &st, flags & AT_EMPTY_PATH) == 0) {
			uint64_t id = (uint64_t)st.st_ino;
			memcpy(handle->f_handle, &id, sizeof(uint64_t));
			handle->handle_bytes = sizeof(uint64_t);
			handle->handle_type = 1;
			if (mount_id) *mount_id = 0;
			errno = 0;
			return 0;
		}
	}
	return r;
}

int mkdir(const char *pathname, mode_t mode) {
	static int (*real_fn)(const char *, mode_t) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "mkdir");
	int r = real_fn(pathname, mode);
	if (r == 0) populate_cg(pathname);
	return r;
}

int mkdirat(int dirfd, const char *pathname, mode_t mode) {
	static int (*real_fn)(int, const char *, mode_t) = NULL;
	if (!real_fn) real_fn = dlsym(RTLD_NEXT, "mkdirat");
	int r = real_fn(dirfd, pathname, mode);
	if (r == 0) {
		if (pathname && pathname[0] == '/') {
			populate_cg(pathname);
		} else if (pathname) {
			char link[64], base[512], full[1024];
			snprintf(link, sizeof(link), "/proc/self/fd/%d", dirfd);
			ssize_t n = readlink(link, base, sizeof(base) - 1);
			if (n > 0) {
				base[n] = '\0';
				snprintf(full, sizeof(full), "%s/%s", base, pathname);
				populate_cg(full);
			}
		}
	}
	return r;
}
`

// TestFunctionalRunnerUnitsStartUnderSystemd boots a private /usr/lib/systemd/systemd --system instance as PID 1 inside
// an unprivileged rootless namespace and starts the actual rendered github-runner-o-r-1.service and
// nova-runner-dirs-o-r-1.service units. It verifies:
//  1. Without the companion directory unit, a missing _work/_temp bind source fails unit start with 226/NAMESPACE.
//  2. Placing ExecStartPre=+ on the runner unit itself runs after systemd mounts BindPaths=, clobbering _work/_temp
//     ownership to root:root through /srv/runner-tmp and failing the unit start.
//  3. Cold start of the rendered runner unit + companion nova-runner-dirs oneshot with _work, _cache, .rust-homes and
//     /srv/runner-tmp absent creates every directory with exact ownership and mode, enforces self-binds against rmdir
//     in the unit's mount namespace, and runs run.sh as the dedicated runner login.
//  4. Warm restart with _work/_temp already present preserves _work/_temp ownership as the runner login (never root),
//     replaces a planted symlink without touching its target, and restores 0700 on _work/_var-tmp.
//  5. Crash auto-restart (Restart=always) after _work is removed re-runs nova-runner-dirs (RemainAfterExit=no) and
//     returns the runner unit to active.
func TestFunctionalRunnerUnitsStartUnderSystemd(t *testing.T) {
	t.Parallel()
	strict := os.Getenv("NOVA_CONTRACT_STRICT") == "1"

	systemdBin := "/usr/lib/systemd/systemd"
	if _, err := os.Stat(systemdBin); err != nil {
		if _, altErr := os.Stat("/lib/systemd/systemd"); altErr == nil {
			systemdBin = "/lib/systemd/systemd"
		} else if strict {
			t.Fatalf("systemd binary missing under NOVA_CONTRACT_STRICT: %v", err)
		} else {
			t.Skipf("systemd binary not present: %v", err)
		}
	}
	for _, bin := range []string{"podman", "unshare", "systemctl", "runuser", "cc"} {
		if _, err := exec.LookPath(bin); err != nil {
			if strict {
				t.Fatalf("required tool %s missing under NOVA_CONTRACT_STRICT: %v", bin, err)
			}
			t.Skipf("required tool %s not on PATH: %v", bin, err)
		}
	}

	tmp := t.TempDir()
	podmanHome := filepath.Join(tmp, "podman-home")
	podmanRun := filepath.Join(tmp, "podman-run")
	podmanConf := filepath.Join(tmp, "containers.conf")
	for _, d := range []string{podmanHome, podmanRun} {
		require.NoError(t, os.MkdirAll(d, 0o700))
	}
	require.NoError(t, os.WriteFile(podmanConf, []byte("[engine]\ncgroup_manager = \"cgroupfs\"\nevents_logger = \"file\"\n"), 0o644))

	podmanEnv := func() []string {
		var clean []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") ||
				strings.HasPrefix(kv, "XDG_RUNTIME_DIR=") ||
				strings.HasPrefix(kv, "CONTAINERS_CONF_OVERRIDE=") ||
				strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=") {
				continue
			}
			clean = append(clean, kv)
		}
		return append(clean,
			"HOME="+podmanHome,
			"XDG_RUNTIME_DIR="+podmanRun,
			"CONTAINERS_CONF_OVERRIDE="+podmanConf,
		)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(podmanRun, "libpod", "tmp", "pause.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL) // ignored: cleanup only
			}
		}
		cmd := exec.Command("podman", "system", "reset", "--force")
		cmd.Dir = tmp
		cmd.Env = podmanEnv()
		_ = cmd.Run() // ignored: cleanup only
	})

	probe := exec.Command("podman", "unshare", "true")
	probe.Dir = tmp
	probe.Env = podmanEnv()
	if out, err := probe.CombinedOutput(); err != nil {
		if strict {
			t.Fatalf("rootless podman unshare failed under NOVA_CONTRACT_STRICT: %v: %s", err, string(out))
		}
		t.Skipf("rootless podman unshare unavailable here: %v: %s", err, string(out))
	}

	const (
		runnerUser   = "ghrunner-t"
		runnerHome   = "/home/ghrunner-t"
		runnerDir    = "/home/ghrunner-t/actions-runner/o-r-1"
		runnerUnit   = "github-runner-o-r-1"
		dirsUnitName = "nova-runner-dirs-o-r-1"
	)

	_, _, writeCaches := renderRunnerUnitsDirect(t, runnerDirectRenderOpts{
		RunnerUser: runnerUser,
		RunnerHome: runnerHome,
		RunnerDir:  runnerDir,
		RunnerUnit: runnerUnit,
		Sandbox:    true,
	})
	var service, dirsService string
	if _, err := exec.LookPath("ansible-playbook"); err == nil {
		service, dirsService, _, _ = renderRunnerUnitsWithDirs(t,
			"-e", "github_runner_user="+runnerUser,
			"-e", "github_runner_home="+runnerHome,
			"-e", "github_runner_dir="+runnerDir,
		)
	} else {
		service, dirsService, _ = renderRunnerUnitsDirect(t, runnerDirectRenderOpts{
			RunnerUser: runnerUser,
			RunnerHome: runnerHome,
			RunnerDir:  runnerDir,
			RunnerUnit: runnerUnit,
			Sandbox:    true,
		})
	}
	require.Empty(t, bindPrestartProblems(service, dirsService, dirsUnitName, runnerUser, runnerHome, runnerDir))

	// Build witness units from the rendered runner unit so every sandbox/bind directive matches production.
	noDirsUnit := strings.ReplaceAll(service, "Requires="+dirsUnitName+".service\n", "")
	noDirsUnit = strings.ReplaceAll(noDirsUnit, "After="+dirsUnitName+".service\n", "")
	noDirsUnit = strings.ReplaceAll(noDirsUnit, "Restart=always\n", "Restart=no\n")

	inUnitPrestart := strings.Replace(
		noDirsUnit,
		"ExecStart="+runnerDir+"/run.sh\n",
		`ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`+"\n"+
			`ExecStartPre=+:runuser -u "`+runnerUser+`" -- /bin/sh -ec 'chmod 0755 "`+runnerDir+`/_work/_temp"'`+"\n"+
			"ExecStart="+runnerDir+"/run.sh\n",
		1,
	)

	shimSrc := filepath.Join(tmp, "cg2shim.c")
	shimSO := filepath.Join(tmp, "cg2shim.so")
	require.NoError(t, os.WriteFile(shimSrc, []byte(systemdCgroupShimSource), 0o644))
	ccCmd := exec.Command("cc", "-shared", "-fPIC", "-O2", shimSrc, "-o", shimSO, "-ldl")
	ccCmd.Dir = tmp
	ccOut, err := ccCmd.CombinedOutput()
	require.NoError(t, err, "compile cg2shim.so: %s", string(ccOut))

	stageDir := filepath.Join(tmp, "stage")
	require.NoError(t, os.MkdirAll(stageDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stageDir, runnerUnit+".service"), []byte(service), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stageDir, dirsUnitName+".service"), []byte(dirsService), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stageDir, "witness-missing-source.service"), []byte(noDirsUnit), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stageDir, "witness-in-unit-prestart.service"), []byte(inUnitPrestart), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stageDir, "caches.txt"), []byte(strings.Join(writeCaches, "\n")+"\n"), 0o644))

	driverScript := filepath.Join(tmp, "run_systemd_pid1.sh")
	scriptBody := `#!/bin/sh
set -eu

STAGE_SRC="$1"
SHIM_SRC="$2"
SYSTEMD_BIN="$3"

mount -t tmpfs tmpfs /run
mkdir -p /run/stage
cp -R "$STAGE_SRC/." /run/stage/
cp "$SHIM_SRC" /run/cg2shim.so

mount -t tmpfs tmpfs /tmp
mount -t tmpfs tmpfs /var/tmp
mount -t tmpfs tmpfs /home
mount -t tmpfs tmpfs /srv
chmod 1777 /tmp /var/tmp

# Pick an unused UID/GID inside the mapped 1..65535 subuid range for ghrunner-t.
GH_UID=2042
while awk -F: -v u="$GH_UID" '$3 == u || $1 == "ghrunner-t" { found=1 } END { exit !found }' /etc/passwd; do
  GH_UID=$((GH_UID + 1))
done
cp /etc/passwd /run/passwd
cp /etc/group /run/group
printf 'ghrunner-t:x:%d:%d::/home/ghrunner-t:/bin/sh\n' "$GH_UID" "$GH_UID" >> /run/passwd
printf 'ghrunner-t:x:%d:\n' "$GH_UID" >> /run/group
mount --bind /run/passwd /etc/passwd
mount --bind /run/group /etc/group

# Isolate systemd unit and generator directories so PID 1 boots only our test targets and units.
mount -t tmpfs tmpfs /usr/lib/systemd/system
mount -t tmpfs tmpfs /etc/systemd/system
mount -t tmpfs tmpfs /usr/lib/systemd/system-generators
if [ -d /etc/systemd/system-generators ]; then mount -t tmpfs tmpfs /etc/systemd/system-generators; fi
if [ -d /lib/systemd/system ] && [ ! -L /lib ]; then mount -t tmpfs tmpfs /lib/systemd/system || true; fi

for tgt in default.target multi-user.target basic.target sysinit.target local-fs.target local-fs-pre.target swap.target sockets.target timers.target paths.target slices.target shutdown.target umount.target final.target network-online.target; do
  printf '[Unit]\nDescription=Isolated %s\nDefaultDependencies=no\n' "$tgt" > "/etc/systemd/system/$tgt"
done
for stub in systemd-tmpfiles-setup.service nova-runner-login-net.service; do
  printf '[Unit]\nDescription=Stub %s\nDefaultDependencies=no\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n' "$stub" > "/etc/systemd/system/$stub"
done
cp /run/stage/*.service /etc/systemd/system/

mount -t tmpfs tmpfs /sys/fs/cgroup
for f in cgroup.procs cgroup.threads cgroup.subtree_control cgroup.kill; do ln -s /dev/null "/sys/fs/cgroup/$f"; done
for f in cgroup.controllers cgroup.events cgroup.type; do touch "/sys/fs/cgroup/$f"; done
printf '0::/\n' > /run/fake_proc_cgroup
mount --bind /run/fake_proc_cgroup /proc/self/cgroup

RHOME="/home/ghrunner-t"
RDIR="$RHOME/actions-runner/o-r-1"
mkdir -p "$RDIR"
while IFS= read -r cdir; do
  [ -n "$cdir" ] || continue
  mkdir -p "$cdir"
done < /run/stage/caches.txt

cat > "$RDIR/run.sh" <<'EOS'
#!/bin/sh
set -eu
trap 'exit 0' TERM INT
RHOME="/home/ghrunner-t"
RDIR="$RHOME/actions-runner/o-r-1"

id -un > "$TMPDIR/whoami"
printf 'ok-tmpdir' > "$TMPDIR/from-tmpdir"
printf 'ok-tmp' > /tmp/from-tmp
printf 'ok-vartmp' > /var/tmp/from-vartmp

for d in "$RDIR/_work/_temp" "$RDIR/_work/_tmp" "$RDIR/_work/_var-tmp"; do
  if rmdir "$d" 2>/dev/null; then
    echo "UNLINKED:$d" > "$TMPDIR/err"
    exit 91
  fi
done

printf 'ready' > "$TMPDIR/ready"
while [ ! -f "$RDIR/trigger-crash" ]; do
  sleep 0.03
done
rm -f "$RDIR/trigger-crash"
exit 1
EOS
chmod 0755 "$RDIR/run.sh"
chown -R "$GH_UID:$GH_UID" "$RHOME"
chmod 0750 "$RHOME"

(
  set +e
  FAIL=0
  fail() {
    echo "FAIL: $*"
    FAIL=1
  }

  i=0
  while [ "$i" -lt 150 ]; do
    st=$(systemctl is-system-running 2>/dev/null || true)
    if [ "$st" = "running" ] || [ "$st" = "degraded" ]; then
      break
    fi
    sleep 0.02
    i=$((i + 1))
  done
  echo "SYSTEMD_BOOT_STATE=$(systemctl is-system-running 2>&1)"

  # Stage 1: Without companion directory unit, missing _work/_temp fails 226/NAMESPACE.
  mkdir -p /srv/runner-tmp
  chmod 0755 /srv/runner-tmp
  rm -rf "$RDIR/_work"
  systemctl start witness-missing-source.service 2>/dev/null || true
  i=0
  while [ "$i" -lt 100 ]; do
    [ "$(systemctl show -P ActiveState witness-missing-source.service)" = "failed" ] && break
    sleep 0.02
    i=$((i + 1))
  done
  s1_state=$(systemctl show -P ActiveState witness-missing-source.service)
  s1_status=$(systemctl show witness-missing-source.service -p ExecMainStatus --value)
  echo "STAGE1_MISSING_SOURCE_STATE=$s1_state STATUS=$s1_status"
  [ "$s1_state" = "failed" ] || fail "expected witness-missing-source.service failed, got $s1_state"
  [ "$s1_status" = "226" ] || fail "expected ExecMainStatus=226, got $s1_status"

  # Stage 2: In-unit ExecStartPre=+ runs with BindPaths= already mounted, chowning _work/_temp to root:root.
  mkdir -p "$RDIR/_work/_temp" "$RDIR/_work/_tmp" "$RDIR/_work/_var-tmp" "$RHOME/.rust-homes/o-r-1/rustup" "$RHOME/.rust-homes/o-r-1/cargo"
  chmod 0755 "$RDIR/_work" "$RDIR/_work/_temp" "$RDIR/_work/_tmp"
  chmod 0700 "$RDIR/_work/_var-tmp"
  chown -R "$GH_UID:$GH_UID" "$RDIR/_work" "$RHOME/.rust-homes"
  if systemctl start witness-in-unit-prestart.service 2>/dev/null; then
    fail "witness-in-unit-prestart.service unexpectedly succeeded"
  fi
  s2_owner=$(stat -c '%U:%G' "$RDIR/_work/_temp")
  s2_state=$(systemctl is-active witness-in-unit-prestart.service 2>/dev/null || true)
  echo "STAGE2_IN_UNIT_PRESTART_OWNER=$s2_owner STATE=$s2_state"
  [ "$s2_owner" = "root:root" ] || fail "expected in-unit ExecStartPre=+ to clobber _work/_temp to root:root, got $s2_owner"
  [ "$s2_state" = "failed" ] || fail "expected witness-in-unit-prestart.service failed, got $s2_state"

  # Stage 3: Cold start of rendered github-runner-o-r-1.service + nova-runner-dirs-o-r-1.service from completely absent dirs.
  rm -rf "$RDIR/_work" "$RDIR/_cache" "$RHOME/.rust-homes" /srv/runner-tmp
  if ! systemctl start github-runner-o-r-1.service; then
    systemctl status github-runner-o-r-1.service nova-runner-dirs-o-r-1.service --no-pager || true
    fail "cold start of github-runner-o-r-1.service failed"
  fi
  i=0
  while [ "$i" -lt 100 ] && [ ! -f "$RDIR/_work/_temp/ready" ]; do
    sleep 0.02
    i=$((i + 1))
  done
  [ -f "$RDIR/_work/_temp/ready" ] || fail "runner did not reach ready on cold start"
  s3_runner=$(systemctl is-active github-runner-o-r-1.service)
  s3_dirs=$(systemctl is-active nova-runner-dirs-o-r-1.service || true)
  s3_who=$(cat "$RDIR/_work/_temp/whoami")
  s3_srv=$(stat -c '%F:%U:%G:%a' /srv/runner-tmp)
  s3_temp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_temp")
  s3_tmp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_tmp")
  s3_vartmp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_var-tmp")
  s3_srv_ino=$(stat -c '%i' /srv/runner-tmp)
  s3_temp_ino=$(stat -c '%i' "$RDIR/_work/_temp")
  echo "STAGE3_COLD_START runner=$s3_runner dirs=$s3_dirs who=$s3_who srv=$s3_srv _temp=$s3_temp _vartmp=$s3_vartmp"
  [ "$s3_runner" = "active" ] || fail "expected runner active, got $s3_runner"
  [ "$s3_dirs" = "inactive" ] || fail "expected oneshot inactive (RemainAfterExit=no), got $s3_dirs"
  [ "$s3_who" = "ghrunner-t" ] || fail "expected whoami=ghrunner-t, got $s3_who"
  [ "$s3_srv" = "regular empty file" ] && fail "/srv/runner-tmp is not a directory"
  [ "$s3_srv" = "directory:root:root:755" ] || fail "unexpected /srv/runner-tmp stat: $s3_srv"
  [ "$s3_srv_ino" != "$s3_temp_ino" ] || fail "host /srv/runner-tmp and _work/_temp must be distinct inodes"
  for p in \
    "$RDIR/_work" \
    "$RDIR/_work/_temp" \
    "$RDIR/_work/_tmp" \
    "$RDIR/_cache" \
    "$RDIR/_cache/ansible" \
    "$RDIR/_cache/ansible/tmp" \
    "$RHOME/.rust-homes" \
    "$RHOME/.rust-homes/o-r-1" \
    "$RHOME/.rust-homes/o-r-1/rustup" \
    "$RHOME/.rust-homes/o-r-1/cargo"; do
    st=$(stat -c '%F:%U:%G:%a' "$p")
    [ "$st" = "directory:ghrunner-t:ghrunner-t:755" ] || fail "unexpected stat on $p: $st"
  done
  [ "$s3_vartmp" = "directory:ghrunner-t:ghrunner-t:700" ] || fail "unexpected _work/_var-tmp stat: $s3_vartmp"
  [ "$(cat "$RDIR/_work/_temp/from-tmpdir")" = "ok-tmpdir" ] || fail "TMPDIR mirror failed"
  [ "$(cat "$RDIR/_work/_tmp/from-tmp")" = "ok-tmp" ] || fail "/tmp mirror failed"
  [ "$(cat "$RDIR/_work/_var-tmp/from-vartmp")" = "ok-vartmp" ] || fail "/var/tmp mirror failed"

  # Stage 4: Warm restart with _work/_temp already present + planted symlink and wrong _var-tmp mode.
  systemctl stop github-runner-o-r-1.service
  OUTSIDE="$RHOME/outside-canary"
  mkdir -p "$OUTSIDE"
  chmod 0750 "$OUTSIDE"
  printf 'canary-ok' > "$OUTSIDE/canary.txt"
  chmod 0640 "$OUTSIDE/canary.txt"
  chown -R "$GH_UID:$GH_UID" "$OUTSIDE"

  rm -f "$RDIR/_work/_temp/ready"
  rm -rf "$RDIR/_work/_tmp"
  ln -s "$OUTSIDE" "$RDIR/_work/_tmp"
  chmod 0755 "$RDIR/_work/_var-tmp"

  if ! systemctl restart github-runner-o-r-1.service; then
    fail "warm restart of github-runner-o-r-1.service failed"
  fi
  i=0
  while [ "$i" -lt 100 ] && [ ! -f "$RDIR/_work/_temp/ready" ]; do
    sleep 0.02
    i=$((i + 1))
  done
  [ -f "$RDIR/_work/_temp/ready" ] || fail "runner did not reach ready on warm restart"
  s4_temp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_temp")
  s4_tmp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_tmp")
  s4_vartmp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_var-tmp")
  s4_canary=$(stat -c '%a' "$OUTSIDE/canary.txt"):$(cat "$OUTSIDE/canary.txt")
  echo "STAGE4_WARM_RESTART _temp=$s4_temp _tmp=$s4_tmp _vartmp=$s4_vartmp canary=$s4_canary"
  [ "$s4_temp" = "directory:ghrunner-t:ghrunner-t:755" ] || fail "warm restart altered _work/_temp: $s4_temp"
  [ "$s4_tmp" = "directory:ghrunner-t:ghrunner-t:755" ] || fail "warm restart did not replace symlink at _work/_tmp: $s4_tmp"
  [ "$s4_vartmp" = "directory:ghrunner-t:ghrunner-t:700" ] || fail "warm restart did not restore 0700 on _work/_var-tmp: $s4_vartmp"
  [ "$s4_canary" = "640:canary-ok" ] || fail "outside canary touched: $s4_canary"

  # Stage 5: Host removes _work while running + runner process exits 1 -> Restart=always re-runs nova-runner-dirs.
  mkdir -p /etc/systemd/system/github-runner-o-r-1.service.d
  printf '[Service]\nRestartSec=100ms\n' > /etc/systemd/system/github-runner-o-r-1.service.d/fast-restart.conf
  systemctl daemon-reload
  rm -rf "$RDIR/_work"
  touch "$RDIR/trigger-crash"
  i=0
  while [ "$i" -lt 150 ] && [ ! -f "$RDIR/_work/_temp/ready" ]; do
    sleep 0.03
    i=$((i + 1))
  done
  [ -f "$RDIR/_work/_temp/ready" ] || fail "runner did not recover via Restart=always after _work removal"
  s5_runner=$(systemctl is-active github-runner-o-r-1.service)
  s5_restarts=$(systemctl show github-runner-o-r-1.service -p NRestarts --value)
  s5_temp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_temp")
  s5_vartmp=$(stat -c '%F:%U:%G:%a' "$RDIR/_work/_var-tmp")
  echo "STAGE5_CRASH_RECOVERY runner=$s5_runner NRestarts=$s5_restarts _temp=$s5_temp _vartmp=$s5_vartmp"
  [ "$s5_runner" = "active" ] || fail "expected runner active after crash recovery, got $s5_runner"
  [ "$s5_restarts" -ge 1 ] || fail "expected NRestarts >= 1, got $s5_restarts"
  [ "$s5_temp" = "directory:ghrunner-t:ghrunner-t:755" ] || fail "unexpected _temp after crash recovery: $s5_temp"
  [ "$s5_vartmp" = "directory:ghrunner-t:ghrunner-t:700" ] || fail "unexpected _vartmp after crash recovery: $s5_vartmp"

  systemctl stop github-runner-o-r-1.service || true
  if [ "$FAIL" -eq 0 ]; then
    echo "ALL_SYSTEMD_STAGES_OK"
  fi
  systemctl exit 0 2>/dev/null || systemctl halt -ff 2>/dev/null || true
) &

exec env LD_PRELOAD=/run/cg2shim.so "$SYSTEMD_BIN" --system --unit=default.target --log-level=err >/dev/null 2>&1
`
	require.NoError(t, os.WriteFile(driverScript, []byte(scriptBody), 0o755))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "podman", "unshare", "unshare", "-mpCf", "--mount-proc", driverScript, stageDir, shimSO, systemdBin)
	cmd.Dir = tmp
	cmd.Env = podmanEnv()
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	_ = cmd.Run() // systemctl halt -ff terminates PID 1 with non-zero wait status; ALL_SYSTEMD_STAGES_OK proves completion

	combined := stdout.String() + stderr.String()
	t.Logf("systemd PID 1 functional output:\n%s", strings.TrimSpace(combined))
	require.NotContains(t, combined, "FAIL:", combined)
	assert.Contains(t, combined, "STAGE1_MISSING_SOURCE_STATE=failed STATUS=226", combined)
	assert.Contains(t, combined, "STAGE2_IN_UNIT_PRESTART_OWNER=root:root STATE=failed", combined)
	assert.Contains(t, combined, "STAGE3_COLD_START runner=active dirs=inactive who=ghrunner-t", combined)
	assert.Contains(t, combined, "STAGE4_WARM_RESTART _temp=directory:ghrunner-t:ghrunner-t:755 _tmp=directory:ghrunner-t:ghrunner-t:755 _vartmp=directory:ghrunner-t:ghrunner-t:700 canary=640:canary-ok", combined)
	assert.Contains(t, combined, "STAGE5_CRASH_RECOVERY runner=active", combined)
	assert.Contains(t, combined, "ALL_SYSTEMD_STAGES_OK", combined)
}
