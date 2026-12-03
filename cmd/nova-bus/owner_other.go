//go:build !linux && !darwin

package main

// machineIdentity is unknown here: no hook names an owner, and none is taken
// over.
func machineIdentity() (string, bool) { return "", false }
