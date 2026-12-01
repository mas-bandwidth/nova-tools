package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const rootsUsage = `nova-sandbox roots: print the system roots a wall grants on this host.

  nova-sandbox roots [--system-roots default|minimal]

One line per grant, <path> ro|rw, then shm=host|none. ro is read, list and run; rw
also writes (a device file, or /dev/shm). A path this host lacks is not printed, and
the literal links macOS grants by name (/, /etc, /tmp, /var) are not listed. shm=host
is the host's /dev/shm, shared by every wall; shm=none is none at all. The default is
--system-roots default. It runs nothing and applies no wall.

Exit: 0 printed; 2 the invocation is malformed.
`

// roots is the roots verb.
func roots(args []string, stdout, stderr io.Writer) int {
	minimal := false
	switch {
	case len(args) == 1 && isHelp(args[0]):
		fmt.Fprint(stdout, rootsUsage)
		return 0
	case len(args) == 2 && args[0] == "--system-roots" && (args[1] == "default" || args[1] == "minimal"):
		minimal = args[1] == "minimal"
	case len(args) > 0:
		return malformed(stderr, "roots", fmt.Sprintf("roots takes --system-roots default|minimal and got %s", strings.Join(args, " ")))
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	fmt.Fprint(stdout, rootsText(runtime.GOOS, minimal, resolverDirOf("/etc/resolv.conf"), developerDir("/var/db/xcode_select_link", systemRoots(runtime.GOOS, minimal)), exists))
	return 0
}

// rootsText is what roots prints for goos. Linux reads it off the ruleset a wall
// would apply; macOS lists the profile's roots, devDir, and the two writable devices.
// sandbox-exec allows no ipc-posix-shm, so a macOS wall has no shared memory.
func rootsText(goos string, minimal bool, resolverDir string, devDir []string, exists func(string) bool) string {
	var b strings.Builder
	line := func(p, access string) {
		if exists(p) {
			fmt.Fprintf(&b, "%s %s\n", p, access)
		}
	}
	shm := "none"
	if goos == "darwin" {
		for _, r := range append(systemRoots(goos, minimal), devDir...) {
			line(r, "ro")
		}
		line("/dev/null", "rw")
		line("/dev/tty", "rw")
	} else {
		var granted []string
		for _, r := range buildRuleset(&wall{minimalRoots: minimal}, maxABI, resolverDir).rules {
			access := "rw"
			if r.mask == readMask {
				access = "ro"
			}
			line(r.path, access)
			granted = append(granted, r.path)
		}
		if underAny("/dev/shm", granted) {
			shm = "host"
		}
	}
	return b.String() + "shm=" + shm + "\n"
}
