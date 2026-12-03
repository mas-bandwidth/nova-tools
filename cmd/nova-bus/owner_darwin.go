//go:build darwin

package main

import (
	"context"
	"os/exec"
	"syscall"
)

// machineIdentity is the machine's IOPlatformUUID and this boot's session
// uuid. Not ok when either cannot be read: then no hook here names an owner,
// and none is taken over.
func machineIdentity() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), agentLimit)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return "", false
	}
	id, ok := platformUUID(string(out))
	boot, err := syscall.Sysctl("kern.bootsessionuuid")
	if !ok || err != nil || !ownerField(boot) {
		return "", false
	}
	return id + "/" + boot, true
}
