//go:build linux

package main

import "os"

// pidNamespace tells apart the pid namespaces of one host, so a hook never
// judges a pid from another namespace (a container) by its own: two hooks
// share an owner's machine only in the same namespace. Not ok when it cannot
// be read: then no hook here names an owner, and none is taken over.
func pidNamespace() (string, bool) {
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return "", false
	}
	return "/" + ns, true
}
