package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wslFleet is a host distro (win-a, interop on) and its guest (win-a-ci, interop off) on one Windows: one address.
func wslFleet(t *testing.T) *harness {
	h := newHarness()
	h.ok(t, "machine", "add", "win-a", "--user", "nova", "--roles", "", "--address", "win-a.tail", "--os", "linux", "--actor", "t")
	h.ok(t, "machine", "add", "win-a-ci", "--user", "nova", "--roles", "", "--address", "win-a.tail", "--os", "linux",
		"--runner_scopes", "https://github.com/o/r=2:wsl2", "--wsl_host", "win-a:2022", "--actor", "t")
	return h
}

// TestWslHostInventory: a guest is reached at its host's address on its own port, names its host; the host lists its
// guests (name, login, port) for the keepalive and watchdog; a machine with neither carries neither.
func TestWslHostInventory(t *testing.T) {
	t.Parallel()
	h := wslFleet(t)
	assert.Contains(t, h.ok(t, "machine", "show", "win-a-ci"), " wsl_host=win-a:2022 ")
	_, out, _ := h.run(t, "inventory", "--host", "win-a-ci")
	flat := strings.Join(strings.Fields(out), "")
	assert.Contains(t, flat, `"ansible_host":"win-a.tail"`)
	assert.Contains(t, flat, `"ansible_port":2022`)
	assert.Contains(t, flat, `"nova_wsl_host":"win-a"`)
	assert.NotContains(t, flat, "nova_wsl_guests")
	_, out, _ = h.run(t, "inventory", "--host", "win-a")
	flat = strings.Join(strings.Fields(out), "")
	assert.Contains(t, flat, `"nova_wsl_guests":[{"name":"win-a-ci","user":"nova","port":2022}]`)
	assert.NotContains(t, flat, "ansible_port")
	assert.NotContains(t, flat, "nova_wsl_host")
	_, out, _ = h.run(t, "inventory", "--list")
	assert.Contains(t, out, `"runner": {`+"\n"+`    "hosts": [`+"\n"+`      "win-a-ci"`, "the guest is a runner, its host is not")
}

func TestWslHostCanonical(t *testing.T) {
	t.Parallel()
	f := kinds["machine"].findField("wsl_host")
	for in, want := range map[string]string{"": "", " ": "", "win-a:2022": "win-a:2022", " win-a:1 ": "win-a:1", "a:65535": "a:65535"} {
		got, err := f.canonical(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"win-a", "win-a:", ":2022", "win-a:22", "win-a:0", "win-a:65536", "win-a:02022", "Win-A:2022", "win-a:2022:1", "win-a:-1", "win-a:+2022"} {
		_, err := f.canonical(bad)
		assert.Error(t, err, bad)
	}
}

// TestWslHostRefusals: a guest names a real machine that is not itself a guest, has its host's address and a port no
// other guest of the host has, and sets no Windows runners (interop is off).
func TestWslHostRefusals(t *testing.T) {
	t.Parallel()
	code, _, errs := newHarness().run(t, "machine", "add", "m", "--user", "nova", "--wsl_host", "m:2022", "--actor", "t")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "wsl_host names the machine itself")
	h := wslFleet(t)
	code, _, errs = h.run(t, "machine", "set", "win-a-ci", "--windows_runners", "https://github.com/o/r=1", "--actor", "t")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "has interop off, so it sets no Windows runners")

	for _, c := range []struct{ field, value, want string }{
		{"wsl_host", "nope:2022", "wsl_host names nope, which is no machine row"},
		{"address", "other.tail", "a WSL guest has its host's address"},
		{"os", "windows", "are both os linux"},
	} {
		h := wslFleet(t)
		h.ok(t, "machine", "set", "win-a-ci", "--"+c.field, c.value, "--actor", "t")
		code, _, errs := h.run(t, "inventory")
		assert.Equal(t, 1, code, c.field)
		assert.Contains(t, errs, c.want, c.field)
		assert.Contains(t, errs, "run: nova-config machine set win-a-ci", c.field)
	}

	h = wslFleet(t)
	h.ok(t, "machine", "add", "win-a-ci2", "--user", "nova", "--roles", "", "--address", "win-a.tail", "--os", "linux", "--wsl_host", "win-a:2022", "--actor", "t")
	code, _, errs = h.run(t, "inventory")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "port 2022 is guest win-a-ci's on win-a already")

	h = wslFleet(t)
	h.ok(t, "machine", "add", "win-b", "--user", "nova", "--roles", "", "--address", "win-a.tail", "--os", "linux", "--wsl_host", "win-a-ci:2023", "--actor", "t")
	code, _, errs = h.run(t, "inventory")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "wsl_host names win-a-ci, itself a WSL guest")
}
