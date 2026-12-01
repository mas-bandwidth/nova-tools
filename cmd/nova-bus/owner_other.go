//go:build !unix

package main

// processAlive cannot tell off unix, so every owner is taken to be running and
// its key is waited out.
func processAlive(int) bool { return true }
