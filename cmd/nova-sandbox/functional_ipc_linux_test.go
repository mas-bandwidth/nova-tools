//go:build functional && linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// ipcChildArg makes the test binary the IPC probe: it creates and at once removes a
// SysV shm segment, message queue and semaphore set and a POSIX message queue, and
// prints one name=result pair for each.
const ipcChildArg = "nova-sandbox-test-ipc"

// metaChildArg makes the test binary the keyring and metadata probe: it adds a key
// to the uid's user keyring (and unlinks it), sets the mode (plain and with a special
// bit), owner, an xattr and the times of $NOVA_TEST_FILE, a file it may only read, and
// the mode of $NOVA_TEST_WDIR, a directory in its --write, and prints name=result pairs.
const metaChildArg = "nova-sandbox-test-meta"

func init() {
	if len(os.Args) == 2 && os.Args[1] == ipcChildArg {
		os.Exit(ipcChild())
	}
	if len(os.Args) == 2 && os.Args[1] == metaChildArg {
		os.Exit(metaChild())
	}
}

func metaChild() int {
	res := func(err error) string {
		if err != nil {
			return unix.ErrnoName(err.(syscall.Errno))
		}
		return "ok"
	}
	var out []string
	id, err := unix.AddKey("user", os.Getenv("NOVA_TEST_KEY"), []byte("x"), unix.KEY_SPEC_USER_KEYRING)
	if err == nil {
		unix.KeyctlInt(unix.KEYCTL_UNLINK, id, unix.KEY_SPEC_USER_KEYRING, 0, 0)
	}
	out = append(out, "add_key="+res(err))
	_, err = unix.KeyctlInt(unix.KEYCTL_GET_KEYRING_ID, unix.KEY_SPEC_USER_KEYRING, 0, 0, 0)
	out = append(out, "keyctl="+res(err))
	f := os.Getenv("NOVA_TEST_FILE")
	out = append(out, "chmod="+res(unix.Fchmodat(unix.AT_FDCWD, f, 0o604, 0)))
	out = append(out, "chmod_setuid="+res(unix.Fchmodat(unix.AT_FDCWD, f, 0o4700, 0)))
	out = append(out, "chown="+res(unix.Fchownat(unix.AT_FDCWD, f, os.Getuid(), os.Getgid(), 0)))
	out = append(out, "setxattr="+res(unix.Setxattr(f, "user.nova-sandbox-test", []byte("x"), 0)))
	out = append(out, "removexattr="+res(unix.Removexattr(f, "user.nova-sandbox-test")))
	ts := []unix.Timespec{unix.NsecToTimespec(1e9), unix.NsecToTimespec(1e9)}
	out = append(out, "utimensat="+res(unix.UtimesNanoAt(unix.AT_FDCWD, f, ts, 0)))
	if fd, err := unix.Open(f, unix.O_RDONLY|unix.O_CLOEXEC, 0); err != nil {
		out = append(out, "open="+res(err))
	} else {
		out = append(out, "fchmod_setgid="+res(unix.Fchmod(fd, 0o2700)))
		out = append(out, "fchmod="+res(unix.Fchmod(fd, 0o600)))
		unix.Close(fd)
	}
	w := os.Getenv("NOVA_TEST_WDIR")
	out = append(out, "w_chmod="+res(unix.Fchmodat(unix.AT_FDCWD, w, 0o755, 0)))
	out = append(out, "w_sticky="+res(unix.Fchmodat(unix.AT_FDCWD, w, 0o1777, 0)))
	fmt.Println(strings.Join(out, " "))
	return 0
}

func ipcChild() int {
	const creat = unix.IPC_CREAT | 0o600
	res := func(err error) string {
		if err != nil {
			return unix.ErrnoName(err.(syscall.Errno))
		}
		return "ok"
	}
	var out []string
	id, _, e := unix.Syscall(unix.SYS_SHMGET, unix.IPC_PRIVATE, 4096, creat)
	if e == 0 {
		unix.Syscall(unix.SYS_SHMCTL, id, unix.IPC_RMID, 0)
	}
	out = append(out, "shmget="+res(errOf(e)))
	id, _, e = unix.Syscall(unix.SYS_MSGGET, unix.IPC_PRIVATE, creat, 0)
	if e == 0 {
		unix.Syscall(unix.SYS_MSGCTL, id, unix.IPC_RMID, 0)
	}
	out = append(out, "msgget="+res(errOf(e)))
	id, _, e = unix.Syscall(unix.SYS_SEMGET, unix.IPC_PRIVATE, 1, creat)
	if e == 0 {
		unix.Syscall6(unix.SYS_SEMCTL, id, 0, unix.IPC_RMID, 0, 0, 0)
	}
	out = append(out, "semget="+res(errOf(e)))
	name, _ := unix.BytePtrFromString(os.Getenv("NOVA_TEST_MQ_NEW")) // ignored: no NUL in it
	fd, _, e := unix.Syscall6(unix.SYS_MQ_OPEN, uintptr(unsafe.Pointer(name)), unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC, 0o600, 0, 0, 0)
	if e == 0 {
		unix.Close(int(fd))
		unix.Syscall(unix.SYS_MQ_UNLINK, uintptr(unsafe.Pointer(name)), 0, 0)
	}
	out = append(out, "mq_open="+res(errOf(e)))
	if q := os.Getenv("NOVA_TEST_MQ"); q != "" { // a queue made outside the wall
		existing, _ := unix.BytePtrFromString(q) // ignored: no NUL in it
		fd, _, e = unix.Syscall6(unix.SYS_MQ_OPEN, uintptr(unsafe.Pointer(existing)), unix.O_RDWR|unix.O_CLOEXEC, 0, 0, 0, 0)
		if e == 0 {
			unix.Close(int(fd))
		}
		out = append(out, "mq_existing="+res(errOf(e)))
	}
	fmt.Println(strings.Join(out, " "))
	return 0
}

func errOf(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

// Under --system-roots minimal the seccomp filter refuses SysV IPC and POSIX message
// queues with EPERM: they are named by key or number, never by a path Landlock fences,
// so two walls of one uid could otherwise share a segment or a queue. The default wall
// still makes them, which is the control.
func TestFunctionalMinimalWallsRefuseSysVAndMqueue(t *testing.T) {
	t.Parallel()
	job, _ := scratch(t)
	// A queue made outside the wall, as an earlier wall would have if it could.
	q := fmt.Sprintf("nova-sandbox-test-outside-%d", os.Getpid())
	qp, err := unix.BytePtrFromString(q)
	require.NoError(t, err)
	fd, _, e := unix.Syscall6(unix.SYS_MQ_OPEN, uintptr(unsafe.Pointer(qp)), unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC, 0o600, 0, 0, 0)
	require.Zero(t, e, "mq_open outside the wall")
	require.NoError(t, unix.Close(int(fd)))
	t.Cleanup(func() { unix.Syscall(unix.SYS_MQ_UNLINK, uintptr(unsafe.Pointer(qp)), 0, 0) })
	// The name the probe creates, unlinked here: whether that finds a queue is whether
	// the wall left one behind.
	fresh := fmt.Sprintf("nova-sandbox-test-new-%d", os.Getpid())
	fp, err := unix.BytePtrFromString(fresh)
	require.NoError(t, err)
	unlink := func() syscall.Errno {
		_, _, e := unix.Syscall(unix.SYS_MQ_UNLINK, uintptr(unsafe.Pointer(fp)), 0, 0)
		return e
	}
	t.Cleanup(func() { unlink() })
	run := func(extra ...string) string {
		args := append(extra, "--write", job, "--read", filepath.Dir(child), "--env", "NOVA_TEST_MQ", "--env", "NOVA_TEST_MQ_NEW", "--", child, ipcChildArg)
		cmd := exec.Command(bin(t), args...)
		cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin", "HOME=" + job, "NOVA_TEST_MQ=" + q, "NOVA_TEST_MQ_NEW=" + fresh}, job
		out, err := cmd.Output()
		require.NoError(t, err)
		return strings.TrimSpace(string(out))
	}
	// The default wall: SysV IPC is open. Opening a POSIX queue is EACCES, as the
	// mqueue filesystem is under no grant, but O_CREAT has made the queue by then: the
	// name outlives the wall, so names alone can carry data from one wall to the next.
	assert.Equal(t, "shmget=ok msgget=ok semget=ok mq_open=EACCES mq_existing=EACCES", run(), "control")
	assert.Equal(t, syscall.Errno(0), unlink(), "the default wall left its queue behind")
	want := "shmget=EPERM msgget=EPERM semget=EPERM mq_open=EPERM mq_existing=EPERM"
	extras := [][]string{{}, {"--net-deny"}}
	if relayRefused(t) { // functional_test.go's relayNotRun proves that refusal
		t.Log("not run here: the minimal wall under --net-allow: --net-allow is refused on this host")
	} else {
		extras = append(extras, []string{"--net-deny", "--net-allow", "localhost:1"})
	}
	for _, extra := range extras {
		assert.Equal(t, want, run(append([]string{"--system-roots", "minimal"}, extra...)...), extra)
		assert.Equal(t, syscall.ENOENT, unlink(), "a minimal wall makes no queue: %v", extra)
	}
}

// Under --system-roots minimal the keyring calls, chown and xattr changes, and a mode
// with setuid, setgid or sticky are EPERM: Landlock checks none of them, so one wall
// could leave them on a file the next reads. A plain chmod and every time change are
// allowed (linkers, CMake and NuGet chmod their output, installers set times), so a
// minimal wall can still change a --read file's mode bits and times: that channel is
// open and the README says so. The default wall can do all of it, which is the
// control; the test puts the file and keyring back after every run.
func TestFunctionalMinimalWallsRefuseKeysOwnersXattrsAndSpecialModes(t *testing.T) {
	t.Parallel()
	job, shared := scratch(t)
	file := filepath.Join(shared, "data")
	require.NoError(t, os.WriteFile(file, []byte("d"), 0o644))
	wdir := filepath.Join(job, "out")
	require.NoError(t, os.Mkdir(wdir, 0o700))
	key := fmt.Sprintf("nova-sandbox-test-%d", os.Getpid())
	unkey := func() {
		if id, err := unix.KeyctlSearch(unix.KEY_SPEC_USER_KEYRING, "user", key, 0); err == nil {
			unix.KeyctlInt(unix.KEYCTL_UNLINK, id, unix.KEY_SPEC_USER_KEYRING, 0, 0)
		}
	}
	t.Cleanup(unkey)
	if err := unix.Setxattr(file, "user.probe", []byte("x"), 0); err != nil {
		t.Skipf("no user xattrs on %s: %v", shared, err)
	}
	require.NoError(t, unix.Removexattr(file, "user.probe"))
	restore := func() {
		unkey()
		require.NoError(t, os.Chmod(file, 0o644))
		require.NoError(t, os.Chmod(wdir, 0o700))
		require.NoError(t, os.Chtimes(file, time.Now(), time.Now()))
	}
	run := func(extra ...string) string {
		defer restore()
		args := append(extra, "--write", job, "--read", shared, "--read", filepath.Dir(child),
			"--env", "NOVA_TEST_FILE", "--env", "NOVA_TEST_WDIR", "--env", "NOVA_TEST_KEY", "--", child, metaChildArg)
		cmd := exec.Command(bin(t), args...)
		cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin", "HOME=" + job, "NOVA_TEST_FILE=" + file, "NOVA_TEST_WDIR=" + wdir, "NOVA_TEST_KEY=" + key}, job
		out, err := cmd.Output()
		require.NoError(t, err)
		var st, wst unix.Stat_t
		require.NoError(t, unix.Stat(file, &st))
		require.NoError(t, unix.Stat(wdir, &wst))
		n, _ := unix.Listxattr(file, nil) // ignored: an error lists nothing
		return fmt.Sprintf("%s | file=%o mtime=%d xattrs=%d wdir=%o", strings.TrimSpace(string(out)), st.Mode&0o7777, st.Mtim.Sec, n, wst.Mode&0o7777)
	}
	assert.Equal(t, "add_key=ok keyctl=ok chmod=ok chmod_setuid=ok chown=ok setxattr=ok removexattr=ok utimensat=ok fchmod_setgid=ok fchmod=ok w_chmod=ok w_sticky=ok"+
		" | file=600 mtime=1 xattrs=0 wdir=1777", run(), "control")
	want := "add_key=EPERM keyctl=EPERM chmod=ok chmod_setuid=EPERM chown=EPERM setxattr=EPERM removexattr=EPERM utimensat=ok fchmod_setgid=EPERM fchmod=ok w_chmod=ok w_sticky=EPERM" +
		" | file=600 mtime=1 xattrs=0 wdir=755"
	for _, extra := range [][]string{{}, {"--net-deny"}} {
		assert.Equal(t, want, run(append([]string{"--system-roots", "minimal"}, extra...)...), extra)
	}
	_, err := unix.KeyctlSearch(unix.KEY_SPEC_USER_KEYRING, "user", key, 0)
	assert.Error(t, err, "no wall left a key behind")
}
