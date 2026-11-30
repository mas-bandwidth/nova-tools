//go:build unix

package main

import (
	"errors"
	"syscall"
)

// processAlive is whether pid names a running process: signal 0 finds it, or
// finds one that is not ours to signal (still running).
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
