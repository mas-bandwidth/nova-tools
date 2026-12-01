//go:build unix

package main

import (
	"errors"
	"os/exec"
	"sync/atomic"
	"syscall"
)

// processAlive is whether pid names a running process (-pgid: a process
// group with a member): signal 0 finds it, or finds one that is not ours to
// signal (still running).
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// childGroup is the process group every child of this process's hook joins
// (joinGroup); 0 before the hook has one.
var childGroup atomic.Int64

// startGroup starts the process group a hook's children join, its id named
// in the presence value, so a hook that would take the name over can tell
// that every child of a killed hook has ended (owner.dead). Its leader is a
// shell that waits on its stdin. stop writes it a line once the hook's
// children are done, and the leader ends, leaving alone what a command left
// running. At this process's death the kernel closes its stdin with no line,
// and the leader kills the whole group, itself last: a child of a killed hook
// runs on for milliseconds, not for its own length or past the key's TTL. It
// ignores the signals a terminal or a careless kill would send, and has no
// death signal: it must outlive this process to kill the group.
func startGroup() (int, func(), error) {
	cmd := exec.Command("/bin/sh", "-c", `trap "" HUP INT TERM; read -r _ || kill -KILL 0`, "nova-bus-group")
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, nil, err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 0, nil, err
	}
	pgid := cmd.Process.Pid
	childGroup.Store(int64(pgid))
	return pgid, func() {
		childGroup.Store(0)
		_, _ = in.Write([]byte("\n")) // ignored: a leader already gone has nothing left to end
		_ = in.Close()                // ignored: the leader ends at the line
		_ = cmd.Wait()                // ignored: the leader's exit says nothing about the hook
	}, nil
}

// joinGroup puts cmd in the hook's process group, if it has one, and on
// Linux has the kernel kill it when this process dies, even if the group's
// leader is gone: a child left running by a killed hook would otherwise run
// on beside the hook that takes its name.
func joinGroup(cmd *exec.Cmd) {
	if g := childGroup.Load(); g > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: int(g)}
		deathSignal(cmd.SysProcAttr)
	}
}
