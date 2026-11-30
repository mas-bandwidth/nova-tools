//go:build !linux

package main

// pidNamespace is empty where a host has one pid namespace.
func pidNamespace() (string, bool) { return "", true }
