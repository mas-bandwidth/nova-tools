//go:build unix && !linux

package main

import "syscall"

// deathSignal: only Linux kills a child with its parent. Elsewhere a child
// of a killed hook runs on, and its process group holds the name.
func deathSignal(*syscall.SysProcAttr) {}
