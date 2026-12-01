//go:build linux

package main

import (
	"os"
	"strings"
	"syscall"
)

// machineIdentity is the machine's id (systemd's, or dbus's copy), this
// boot's id, and the pid namespace, which tells apart the containers of one
// host, so a hook never judges a pid from another namespace by its own. Not
// ok when any cannot be read: then no hook here names an owner, and none is
// taken over.
func machineIdentity() (string, bool) {
	id, ok := machineID("/etc/machine-id", "/var/lib/dbus/machine-id")
	if !ok {
		return "", false
	}
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	boot := strings.TrimSpace(string(b))
	if err != nil || !ownerField(boot) {
		return "", false
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil || !ownerField(ns) {
		return "", false
	}
	return id + "/" + boot + "/" + ns, true
}

// deathSignal has the child killed when the thread that started it ends,
// which for a hook is its death (Go keeps its threads).
func deathSignal(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGKILL }
