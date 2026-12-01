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

// reapDescendants is reapAll on this host's processes, below this one.
func reapDescendants() ([]int, bool) {
	self := os.Getpid()
	return reapAll(reaper{
		list: func() []kin { return descendantsOf("/proc", self) },
		kill: killKin,
		reap: func() bool {
			for {
				pid, err := unix.Wait4(-1, nil, unix.WNOHANG, nil)
				if err == unix.ECHILD {
					return true
				} else if err != unix.EINTR && (err != nil || pid == 0) {
					return false // a child still running, or a wait4 failure: another round
				}
			}
		},
		pause: func() { time.Sleep(2 * time.Millisecond) },
	})
}

// killKin sends SIGKILL through a pidfd, which names one process and never a later one
// given the same pid, checked to still be the process found under k.ppid first.
func killKin(k kin) {
	fd, err := unix.PidfdOpen(k.pid, 0)
	if err != nil {
		return // ignored: gone already
	}
	defer unix.Close(fd) // ignored: a pidfd's close cannot fail in a way that matters here
	if parentOf(k.pid) != k.ppid {
		return // gone, and the pid reused by someone else's process
	}
	_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0) // ignored: it exited since; the next round sees
}

// parentOf is pid's parent from /proc/<pid>/stat, or 0.
func parentOf(pid int) int {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	return statParent(string(b))
}
