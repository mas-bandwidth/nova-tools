package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// owner is the hook process a presence value names after its session,
// "<machine>\t<pid>\t<group>", so a hook on the same machine can tell that the
// hook holding its name has ended, and every child it started with it, and
// take the name at once instead of waiting out the key's TTL
// (tla/Presence.tla TakeOver). A value without them (a hook from before this,
// a machine whose identity cannot be read, a hook with no process group) is
// never taken over: it is waited out, as before.
//
// Everything here rests on the owner check being right: two hooks share a
// machine only when they share a kernel, so a pid of one names the same
// process for the other. The host name is not enough (two hosts may share
// it, and every Linux host's first pid namespace has the same inode), so the
// machine is the machine's id and this boot's (machineIdentity).
type owner struct {
	machine string             // the machine's id, this boot's, and the pid namespace where there is one
	pid     int                // this process
	group   int                // the process group this hook's children join (startGroup)
	alive   func(pid int) bool // whether a process of this machine runs; for -pgid, whether that group has a member
}

// hookOwner is the owner a hook names: this machine, this process, and a new
// process group for its children, which stop ends. Without the machine's
// identity or a group it names none, and no other hook ever takes it over.
func hookOwner() (owner, func()) {
	o := owner{pid: os.Getpid(), alive: processAlive}
	id, ok := machineIdentity()
	if !ok || !ownerField(id) {
		return o, func() {}
	}
	pgid, stop, err := startGroup()
	if err != nil {
		return o, func() {}
	}
	o.machine, o.group = id, pgid
	return o, stop
}

// ownerField is a part of a machine's identity a presence value can carry.
func ownerField(s string) bool {
	return s != "" && !strings.ContainsAny(s, "\t\n\r ")
}

// suffix is what a presence value carries after the session: nothing when the
// machine or the group is unknown, so no other hook ever takes it over.
func (o owner) suffix() string {
	if o.machine == "" || o.pid <= 0 || o.group <= 0 {
		return ""
	}
	return fmt.Sprintf("\t%s\t%d\t%d", o.machine, o.pid, o.group)
}

// heldBy is the machine, pid and process group a presence value names, if it
// names them.
func heldBy(held string) (machine string, pid, group int, ok bool) {
	f := strings.Split(held, "\t")
	if len(f) != 5 || f[2] == "" {
		return "", 0, 0, false
	}
	pid, err := strconv.Atoi(f[3])
	if err != nil || pid <= 0 {
		return "", 0, 0, false
	}
	group, err = strconv.Atoi(f[4])
	if err != nil || group <= 0 {
		return "", 0, 0, false
	}
	return f[2], pid, group, true
}

// dead reports whether held names a hook on this machine, in another process
// than this one, that is no longer running and whose process group has no
// member left (a child it started, --exec or codex queue, may outlive a hook
// that was killed): its key is stale and may be taken at once. Anything else
// (another machine, no owner named, this process, a process or a child still
// running, or a pid or group id since reused) is not dead, and is waited out.
func (o owner) dead(held string) bool {
	machine, pid, group, ok := heldBy(held)
	if !ok || o.machine == "" || o.alive == nil || machine != o.machine || pid == o.pid {
		return false
	}
	return !o.alive(pid) && !o.alive(-group)
}

// machineID is the machine's id from the first of files that holds one
// (Linux: /etc/machine-id, then dbus's copy).
func machineID(files ...string) (string, bool) {
	for _, name := range files {
		b, err := os.ReadFile(name)
		if id := strings.TrimSpace(string(b)); err == nil && ownerField(id) {
			return id, true
		}
	}
	return "", false
}

// platformUUID is the IOPlatformUUID line of ioreg's IOPlatformExpertDevice.
func platformUUID(ioreg string) (string, bool) {
	for _, l := range strings.Split(ioreg, "\n") {
		if _, v, ok := strings.Cut(l, `"IOPlatformUUID" = "`); ok {
			id, _, closed := strings.Cut(v, `"`)
			return id, closed && ownerField(id)
		}
	}
	return "", false
}
