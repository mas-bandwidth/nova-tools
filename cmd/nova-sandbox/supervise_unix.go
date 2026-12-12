//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// supervise runs the hidden child and returns its status. The child stays in this
// process group, so a terminal read is not stopped. SIGINT, SIGTERM, SIGHUP and
// SIGQUIT are forwarded to the child's pid. On Linux, procAttr sets Pdeathsig so
// the command dies with the waiter, and the waiter is a child subreaper: when the
// command exits, every process it left behind is killed and reaped before the waiter
// returns, and one that cannot be killed is a refusal. Neither exists on other systems.
// hook, when set, is the --net-allow relay (netns_linux.go): it puts the child in its own
// namespaces, says why a start the kernel refused is refused, and relays while it runs;
// its done closes what it holds once the command and every process it left are gone.
func supervise(args []string, env []string, hook childHook, stderr io.Writer) int {
	self, err := os.Executable()
	if err != nil {
		return report(stderr, "", []refusal{refuse("sandbox_failed", "this binary could not be found: %v", err)})
	}
	cmd := exec.Command(self, append([]string{applyVerb}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = os.Stdin, os.Stdout, os.Stderr, env
	cmd.SysProcAttr = procAttr()
	if hook != nil {
		hook.prepare(cmd)
		defer hook.done()
	}
	if err := becomeSubreaper(); err != nil {
		return report(stderr, "", []refusal{refuse("sandbox_failed", "this process could not become the reaper of the command's processes: %v", err)})
	}
	if err = cmd.Start(); err != nil {
		if hook != nil {
			return report(stderr, "", []refusal{hook.startFailed(err)})
		}
		return report(stderr, "", []refusal{refuse("sandbox_failed", "the command could not be started: %v", err)})
	}
	if hook != nil {
		hook.started(stderr)
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case s := <-sigs:
				// Through the pidfd, so never to a reused pid; ErrProcessDone is a command already waited for.
				if err := cmd.Process.Signal(s); err != nil && !errors.Is(err, os.ErrProcessDone) {
					fmt.Fprintf(stderr, "nova-sandbox: %v could not be forwarded to the command: %v\n", s, err)
				}
			case <-done:
				return
			}
		}
	}()
	err = cmd.Wait()
	// The command's pid is reaped and may be reused: forwarding stops. The signals stay
	// caught until the reaping is over, so a second Ctrl-C does not end the waiter halfway.
	close(done)
	<-stopped
	left, clean := reapDescendants()
	signal.Stop(sigs)
	if !clean {
		return report(stderr, "", []refusal{refuse("survivors", "processes the command started outlived it and could not be killed (%d named): %v", len(left), left)})
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			n := int(ws.Signal())
			fmt.Fprintln(stderr, signalText(n))
			return 128 + n
		}
		return ee.ExitCode()
	}
	if err != nil {
		return report(stderr, "", []refusal{refuse("sandbox_failed", "the command could not be started: %v", err)})
	}
	return 0
}
