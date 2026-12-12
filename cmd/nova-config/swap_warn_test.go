package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSwapWarnPctInventory: a machine's swap_warn_pct reaches its inventory as the health play's
// nova_health_swap_warn_pct; a machine without one carries none (the play's default, the disk's threshold, holds);
// default unsets it; over 100 and negative are refused.
func TestSwapWarnPctInventory(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.ok(t, "machine", "add", "build-a", "--user", "nova", "--swap_warn_pct", "100", "--actor", "t")
	h.ok(t, "machine", "add", "build-b", "--user", "nova", "--actor", "t")
	assert.Contains(t, h.ok(t, "machine", "show", "build-a"), " swap_warn_pct=100 ")
	assert.Contains(t, h.ok(t, "machine", "show", "build-b"), " swap_warn_pct=- ")
	flat := func(host string) string {
		_, out, _ := h.run(t, "inventory", "--host", host)
		return strings.Join(strings.Fields(out), "")
	}
	assert.Contains(t, flat("build-a"), `"nova_health_swap_warn_pct":100`)
	assert.NotContains(t, flat("build-b"), "nova_health_swap_warn_pct")
	h.ok(t, "machine", "set", "build-a", "--swap_warn_pct", "default", "--actor", "t")
	assert.NotContains(t, flat("build-a"), "nova_health_swap_warn_pct")
	for _, bad := range []string{"101", "-1", "ninety"} {
		code, _, errs := h.run(t, "machine", "set", "build-b", "--swap_warn_pct", bad, "--actor", "t")
		assert.NotEqual(t, 0, code, bad)
		assert.Contains(t, errs, "swap_warn_pct", bad)
	}
}
