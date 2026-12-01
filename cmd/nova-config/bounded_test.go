package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A list names an environment's size, never its values: a fleet's machine
// list inlined every runner_env (~3 KB a bench), more than an AI's tool
// result holds. show prints every key.
func TestListCutsAnEnvironmentToItsSize(t *testing.T) {
	t.Parallel()
	k := kinds["machine"]
	r := Row{Name: "vision", F: map[string]string{"user": "glenn", "runner_env": `{"A":"1","B":"2","PATH":"/usr/bin"}`}}
	list := rowLine(k, r, true)
	assert.Contains(t, list, `runner_env="3 keys (run: nova-config machine show vision)"`)
	assert.NotContains(t, list, "/usr/bin")
	show := rowLine(k, r, false)
	assert.Contains(t, show, `runner_env={"A":"1","B":"2","PATH":"/usr/bin"}`)
	r.F["runner_env"] = "{}"
	assert.Contains(t, rowLine(k, r, true), "runner_env={}", "an empty environment prints as itself")
}

// A set's change to an environment is one line per key it changes, so a
// one-key change to a runner_env is one line, not the object twice.
func TestHistoryNamesOnlyTheChangedKeys(t *testing.T) {
	t.Parallel()
	k := kinds["machine"]
	before := map[string]string{"runner_env": `{"A":"1","B":"2","GONE":"x"}`, "note": "n"}
	after := map[string]string{"runner_env": `{"A":"1","B":"3","NEW":"y"}`, "note": "n"}
	got := strings.Join(changeLines(k, "set", before, after), "\n")
	assert.Equal(t, `  runner_env.B: "2" -> "3"
  runner_env.GONE: "x" -> null
  runner_env.NEW: null -> "y"`, got)
	assert.NotContains(t, got, `"A"`)
	// an add still prints the whole object, and a side that is not an env
	// object prints as before
	assert.Contains(t, strings.Join(changeLines(k, "add", nil, after), "\n"), `runner_env: {"A":"1","B":"3","NEW":"y"}`)
	bad := strings.Join(changeLines(k, "set", map[string]string{"runner_env": "not json"}, after), "\n")
	assert.Contains(t, bad, `runner_env: "not json" -> {"A":"1","B":"3","NEW":"y"}`)
	// "" and {} both read as no keys: the change still shows, whole
	empty := strings.Join(changeLines(k, "set", map[string]string{"runner_env": ""}, map[string]string{"runner_env": "{}"}), "\n")
	assert.Contains(t, empty, "runner_env:")
}
