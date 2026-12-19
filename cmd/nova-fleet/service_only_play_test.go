package main

import (
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// service_only_play_test.go pins the service-only guard (the owner, 2026-12-19: crash "is service-only, like the
// virtualgo box"): every play that makes a CI runner, a sprint worker, bench tooling, a seat or a service unit refuses a
// machine of nova_service_only_hosts as its first step, so a record or a -l that reaches one fails by name instead of
// relying on the inventory groups alone; and no AI login is ever made there (ai-logins' never list).
func TestServiceOnlyMachinesAreRefusedByEveryWorkerPlay(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var all map[string]any
	require.NoError(t, yaml.Unmarshal(b, &all))
	only, _ := all["nova_service_only_hosts"].([]any)
	for _, m := range []string{"virtualgo", "uptime", "crash"} {
		assert.Contains(t, only, any(m), "nova_service_only_hosts names %s", m)
	}
	never, _ := aiLoginsDefaults(t)["nova_ai_logins_never"].([]any)
	for _, m := range only {
		assert.Contains(t, never, m, "a service-only machine is in ai-logins' never list too")
	}
	for _, name := range []string{"github-runners", "forgejo-runners", "runner-packages", "sdk-toolchain", "audit", "ci-rules",
		"nexus-bwrap-apparmor", "install", "services", "trial-assets", "trial-users", "push-guard", "seat"} {
		b, err := os.ReadFile(name + ".yml")
		require.NoError(t, err)
		var plays []map[string]any
		require.NoError(t, yaml.Unmarshal(b, &plays))
		for _, p := range plays {
			pre := mapsOf(t, p["pre_tasks"])
			ok := len(pre) > 0 && slices.Contains([]string{"service-only"}, func() string {
				r, _ := pre[0]["ansible.builtin.include_role"].(map[string]any)
				s, _ := r["name"].(string)
				return s
			}())
			assert.True(t, ok, "%s.yml play %q: its first pre_task is the service-only guard", name, p["name"])
		}
	}
}
