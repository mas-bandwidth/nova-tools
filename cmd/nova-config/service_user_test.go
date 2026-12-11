package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A service's user is a login name or empty, and a service with its own user names no secrets: the seat's key
// belongs to the fleet's login.
func TestServiceUserIsALoginAndTakesNoKeys(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	for _, c := range []struct{ value, want string }{
		{"Upper", `--user "Upper": want a login name`},
		{"1abc", `--user "1abc": want a login name`},
		{"a b", `--user "a b": want a login name`},
		{"x234567890123456789012345678901234", `want a login name`},
		{"root", "--user root: want an unprivileged login; a service never runs as root"},
	} {
		code, _, errs := h.run(t, "service", "set", "member-b", "--user", c.value, "--actor", "t")
		assert.Equal(t, 2, code, c.value)
		assert.Contains(t, errs, c.want, c.value)
	}
	code, _, errs := h.run(t, "service", "set", "member-b", "--user", "roadmap-robot", "--actor", "t")
	assert.NotZero(t, code, "member-b names keys")
	assert.Contains(t, errs, "service member-b runs as --user roadmap-robot and names secrets (--keys A_KEY,B_KEY)")
	h.ok(t, "service", "set", "member-b", "--keys", "", "--seat", "", "--log", "/var/log/b.log", "--actor", "t")
	code, _, errs = h.run(t, "service", "set", "member-b", "--user", "roadmap-robot", "--actor", "t")
	assert.NotZero(t, code, "member-b names a log")
	assert.Contains(t, errs, "service member-b runs as --user roadmap-robot and names --log /var/log/b.log; a service with its own user logs to the journal")
	h.ok(t, "service", "set", "member-b", "--log", "", "--user", "roadmap-robot", "--actor", "t")
	assert.Contains(t, h.ok(t, "service", "show", "member-b"), " user=roadmap-robot ")
	inv := h.ok(t, "inventory", "--host", "bench-b")
	assert.Contains(t, inv, `"user": "roadmap-robot"`)
	assert.Regexp(t, `"log": \{\s*"__ansible_unsafe": ""\s*\}`, inv, "no log file for a service with its own user: the journal")
	h.ok(t, "service", "set", "member-b", "--user", "", "--actor", "t")
	assert.Contains(t, h.ok(t, "service", "show", "member-b"), " user=- ")
}
