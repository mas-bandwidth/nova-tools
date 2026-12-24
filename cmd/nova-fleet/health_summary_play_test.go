package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// health.yml ends with the summary step, untagged (a --tags run never writes a partial summary); the step writes only
// with both variables set and no --limit, under --check too, 0640, on the summary host, once.
func TestHealthPlayEndsWithTheSummaryForTheDash(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("health.yml")
	require.NoError(t, err)
	var plays []struct {
		PostTasks []map[string]any `yaml:"post_tasks"`
	}
	require.NoError(t, yaml.Unmarshal(b, &plays))
	// the second play is the managed group's journal cap and site builds proposal (roles/health/tasks/managed.yml), with no
	// post_tasks: the first play's bus page still ends the workers' run
	require.Len(t, plays, 2)
	assert.Empty(t, plays[1].PostTasks)
	post := plays[0].PostTasks
	require.NotEmpty(t, post)
	require.GreaterOrEqual(t, len(post), 3)
	// the bus page is last, so the summary before it is written whatever the bus found; the bus read is before both
	page, last, read := post[len(post)-1], post[len(post)-2], post[len(post)-3]
	assert.Equal(t, map[string]any{"name": "health", "tasks_from": "bus_page"}, page["ansible.builtin.include_role"])
	assert.Equal(t, map[string]any{"name": "health", "tasks_from": "bus"}, read["ansible.builtin.include_role"])
	assert.Equal(t, map[string]any{"name": "health", "tasks_from": "summary"}, last["ansible.builtin.include_role"])
	assert.NotContains(t, last, "tags", "untagged: only a whole run writes the summary")

	s, err := os.ReadFile("roles/health/tasks/summary.yml")
	require.NoError(t, err)
	var top []map[string]any
	require.NoError(t, yaml.Unmarshal(s, &top))
	require.Len(t, top, 1, "one block, every task under its guard")
	assert.Equal(t, []any{
		"nova_health_summary_host | default('') | length > 0",
		"nova_health_summary_path | default('') | length > 0",
		"ansible_limit is not defined",
	}, top[0]["when"])
	var write map[string]any
	for _, task := range top[0]["block"].([]any) {
		if m := task.(map[string]any); m["ansible.builtin.copy"] != nil {
			write = m
		}
	}
	require.NotNil(t, write, "the summary is written with copy (a temp file, then a rename)")
	assert.Equal(t, false, write["check_mode"], "written under --check too")
	assert.Equal(t, true, write["run_once"])
	assert.Equal(t, "{{ nova_health_summary_host | default('localhost', true) }}", write["delegate_to"],
		"the dash host, with a fallback so the skipped step never templates an empty delegate_to")
	assert.Equal(t, "0640", write["ansible.builtin.copy"].(map[string]any)["mode"])

	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	for _, v := range []string{"\nnova_health_summary_host: \"\"\n", "\nnova_health_summary_path: \"\"\n"} {
		assert.True(t, strings.Contains(string(d), v), "off by default: %q", v)
	}
}
