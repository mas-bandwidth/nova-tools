//go:build !unix

package main

import (
	"errors"
	"os/exec"
)

// processAlive cannot tell off unix, so every owner is taken to be running and
// its key is waited out.
func processAlive(int) bool { return true }

// startGroup has no process groups to start off unix: the hook names no owner.
func startGroup() (int, func(), error) { return 0, nil, errors.New("no process groups") }

func joinGroup(*exec.Cmd) {}
