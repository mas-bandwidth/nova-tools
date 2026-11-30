//go:build linux

package main

import (
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// becomeSubreaper makes this process the parent of every orphan below it, so a process
// the command backgrounds, double-forks or setsids stays in reach of reapDescendants.
func becomeSubreaper() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

// reapDescendants SIGKILLs and reaps every process below this one and returns the pids
// that could not be killed.
func reapDescendants() []int {
	self := os.Getpid()
	return reapAll(reaper{
		list: func() []kin { return descendantsOf("/proc", self) },
		kill: killKin,
		reap: func() bool {
			var ws unix.WaitStatus
			pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			return err == nil && pid > 0
		},
		pause: func() { time.Sleep(2 * time.Millisecond) },
	})
}

// killKin sends SIGKILL through a pidfd, which names one process and never a later one
// given the same pid. The pidfd is checked to still be the process found under k.ppid
// before the signal; without pidfd_open (before 5.3) it falls back to kill(2).
func killKin(k kin) {
	fd, err := unix.PidfdOpen(k.pid, 0)
	if err != nil {
		if err == unix.ENOSYS {
			unix.Kill(k.pid, unix.SIGKILL)
		}
		return
	}
	defer unix.Close(fd)
	if parentOf(k.pid) != k.ppid {
		return // gone, and the pid reused by someone else's process
	}
	unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
}

// parentOf is pid's parent from /proc/<pid>/stat, or 0.
func parentOf(pid int) int {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	return statParent(string(b))
}
