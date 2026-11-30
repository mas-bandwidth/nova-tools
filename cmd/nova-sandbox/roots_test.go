package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func always(string) bool { return true }

func TestRootsTextLinux(t *testing.T) {
	t.Parallel()
	assert.Equal(t, `/usr ro
/bin ro
/sbin ro
/lib ro
/lib64 ro
/etc ro
/run/systemd/resolve ro
/opt ro
/dev ro
/proc ro
/dev/null rw
/dev/tty rw
/dev/shm rw
shm=host
`, rootsText("linux", false, "", nil, always), "the default, unchanged: the host's /dev/shm")
	assert.Equal(t, `/usr ro
/bin ro
/sbin ro
/lib ro
/lib64 ro
/etc ro
/run/systemd/resolve ro
/proc ro
/dev/zero ro
/dev/full ro
/dev/random ro
/dev/urandom ro
/dev/null rw
/dev/tty rw
shm=none
`, rootsText("linux", true, "", nil, always), "minimal: no /opt, /dev by device, no /dev/shm")

	got := rootsText("linux", true, "/mnt/wsl", []string{"/ignored/on/linux"}, func(p string) bool { return p != "/lib64" })
	assert.Contains(t, got, "\n/mnt/wsl ro\n", "the resolver directory is a grant")
	assert.NotContains(t, got, "/lib64", "a root this host lacks is not printed")
	assert.NotContains(t, got, "/ignored")
	assert.NotContains(t, rootsText("linux", true, "/opt/resolver", nil, always), "/opt", "minimal does not reopen /opt for the resolver")
}

func TestRootsTextDarwin(t *testing.T) {
	t.Parallel()
	dev := []string{"/Applications/Xcode.app/Contents"}
	assert.Equal(t, `/usr ro
/bin ro
/sbin ro
/opt/homebrew ro
/opt/local ro
/System ro
/Library ro
/private/etc ro
/private/var/select ro
/private/var/db/timezone ro
/dev ro
/Applications/Xcode.app/Contents ro
/dev/null rw
/dev/tty rw
shm=none
`, rootsText("darwin", false, "", dev, always), "sandbox-exec grants no ipc-posix-shm in either mode")
	assert.Equal(t, `/usr ro
/bin ro
/sbin ro
/System ro
/Library ro
/private/etc ro
/private/var/select ro
/private/var/db/timezone ro
/dev ro
/dev/null rw
/dev/tty rw
shm=none
`, rootsText("darwin", true, "/ignored", nil, always))
	assert.NotContains(t, darwinTemplate, "ipc-posix", "shm=none on macOS rests on the profile granting no POSIX IPC")
}

// Every line is "<absolute path> ro|rw", and the last is shm=host or shm=none: the
// format nova-sprint parses.
func TestRootsTextShape(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin"} {
		for _, minimal := range []bool{false, true} {
			lines := strings.Split(strings.TrimSuffix(rootsText(goos, minimal, "", nil, always), "\n"), "\n")
			last := lines[len(lines)-1]
			assert.Contains(t, []string{"shm=host", "shm=none"}, last)
			for _, l := range lines[:len(lines)-1] {
				p, access, ok := strings.Cut(l, " ")
				assert.True(t, ok && strings.HasPrefix(p, "/") && (access == "ro" || access == "rw"), "%s minimal=%v: %q", goos, minimal, l)
			}
		}
	}
}

func TestRootsVerb(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	assert.Equal(t, 0, run([]string{"help", "roots"}, &out, &errb, nil))
	assert.Equal(t, rootsUsage, out.String())
	out.Reset()
	assert.Equal(t, 0, run([]string{"roots", "-h"}, &out, &errb, nil))
	assert.Equal(t, rootsUsage, out.String())
	assert.Contains(t, usage, "nova-sandbox roots [--system-roots default|minimal]")
	for _, bad := range [][]string{{"roots", "--no-such-flag"}, {"roots", "--system-roots"}, {"roots", "--system-roots", "none"},
		{"roots", "--system-roots", "minimal", "extra"}} {
		out.Reset()
		errb.Reset()
		assert.Equal(t, 2, run(bad, &out, &errb, nil), bad)
		assert.Empty(t, out.String())
		assert.Regexp(t, `^nova-sandbox roots: .*; run: nova-sandbox roots -h\n$`, errb.String())
	}
}
