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
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// ipcChildArg makes the test binary the IPC probe: it creates and at once removes a
// SysV shm segment, message queue and semaphore set and a POSIX message queue, and
// prints one name=result pair for each.
const ipcChildArg = "nova-sandbox-test-ipc"

func init() {
	if len(os.Args) == 2 && os.Args[1] == ipcChildArg {
		os.Exit(ipcChild())
	}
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
	name, _ := unix.BytePtrFromString(fmt.Sprintf("nova-sandbox-test-%d", os.Getpid())) // ignored: no NUL in it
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
	run := func(extra ...string) string {
		args := append(extra, "--write", job, "--read", filepath.Dir(child), "--env", "NOVA_TEST_MQ", "--", child, ipcChildArg)
		cmd := exec.Command(bin(t), args...)
		cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin", "HOME=" + job, "NOVA_TEST_MQ=" + q}, job
		out, err := cmd.Output()
		require.NoError(t, err)
		return strings.TrimSpace(string(out))
	}
	// The default wall: SysV IPC is open, and the message queue filesystem is outside
	// every Landlock grant, so making or opening a POSIX queue is already EACCES.
	assert.Equal(t, "shmget=ok msgget=ok semget=ok mq_open=EACCES mq_existing=EACCES", run(), "control")
	want := "shmget=EPERM msgget=EPERM semget=EPERM mq_open=EPERM mq_existing=EPERM"
	assert.Equal(t, want, run("--system-roots", "minimal"))
	assert.Equal(t, want, run("--system-roots", "minimal", "--net-deny"))
	assert.Equal(t, want, run("--system-roots", "minimal", "--net-deny", "--net-allow", "localhost:1"))
}
