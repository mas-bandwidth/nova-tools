package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// owner is the hook process a presence value names after its session,
// "<machine>\t<pid>", so a hook on the same machine can tell that the hook
// holding its name has ended and take the name at once instead of waiting out
// the key's TTL (tla/Presence.tla TakeOver). A value without them (a hook from
// before this, or a machine with no name) is never taken over: it is waited
// out, as before.
type owner struct {
	machine string             // the host name, with the pid namespace where there is one
	pid     int                // this process
	alive   func(pid int) bool // whether a process of this machine is running
}

// thisProcess is the owner of the hooks this process runs.
func thisProcess() owner {
	host, _ := os.Hostname() // ignored: "" names no machine, so no hook here is taken over
	ns, ok := pidNamespace()
	if host == "" || !ok || strings.ContainsAny(host, "\t\n\r ") {
		return owner{pid: os.Getpid(), alive: processAlive}
	}
	return owner{machine: host + ns, pid: os.Getpid(), alive: processAlive}
}

// suffix is what a presence value carries after the session: nothing when the
// machine has no name, so no other hook ever takes it over.
func (o owner) suffix() string {
	if o.machine == "" || o.pid <= 0 {
		return ""
	}
	return fmt.Sprintf("\t%s\t%d", o.machine, o.pid)
}

// heldBy is the machine and pid a presence value names, if it names them.
func heldBy(held string) (machine string, pid int, ok bool) {
	f := strings.Split(held, "\t")
	if len(f) != 4 || f[2] == "" {
		return "", 0, false
	}
	pid, err := strconv.Atoi(f[3])
	if err != nil || pid <= 0 {
		return "", 0, false
	}
	return f[2], pid, true
}

// dead reports whether held names a hook on this machine, in another process
// than this one, that is no longer running: its key is stale and may be taken
// at once. Anything else (another machine, no owner named, this process, a
// process still running, or a pid since reused) is not dead, and is waited out.
func (o owner) dead(held string) bool {
	machine, pid, ok := heldBy(held)
	if !ok || o.machine == "" || o.alive == nil || machine != o.machine || pid == o.pid {
		return false
	}
	return !o.alive(pid)
}
