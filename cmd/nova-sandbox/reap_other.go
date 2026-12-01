//go:build !linux && !windows

package main

// There is no subreaper outside Linux: an orphan of the command is reparented to
// launchd and out of reach. cmd/nova-sandbox/README.md says what that means.
func becomeSubreaper() error { return nil }

func reapDescendants() ([]int, bool) { return nil, true }
