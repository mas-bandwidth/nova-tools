package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The health role reads the nexus jobs' disk use on Linux and macOS (before the Mac include and Linux's end_host), read
// only, as root (each AI's ~/.nexus-jobs is 0700), under --check too, and a report that cannot run never fails the host.
func TestHealthRoleReportsTheNexusJobsOnEveryMachine(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/health/tasks/main.yml")
	require.NoError(t, err)
	var tasks []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &tasks))
	report, at, mac := -1, -1, -1
	for i, task := range tasks {
		switch {
		case task["name"] == "the nexus jobs' disk use (nova_health_jobs_report)":
			report = i
		case task["ansible.builtin.include_tasks"] == "darwin.yml":
			mac = i
		case task["ansible.builtin.meta"] == "end_host" && at < 0:
			at = i
		}
	}
	require.GreaterOrEqual(t, report, 0, "the report task")
	assert.Less(t, report, mac, "before the Mac's own tasks")
	assert.Less(t, report, at, "before Linux only from here")
	task := tasks[report]
	assert.Equal(t, "nova-jobs-report", task["ansible.builtin.script"].(map[string]any)["cmd"])
	assert.Equal(t, true, task["become"])
	assert.Equal(t, false, task["check_mode"])
	assert.Equal(t, false, task["changed_when"])
	assert.Equal(t, false, task["failed_when"])
	assert.Equal(t, "nova_health_jobs_report | bool", task["when"])

	d, err := os.ReadFile("roles/health/defaults/main.yml")
	require.NoError(t, err)
	var defaults map[string]any
	require.NoError(t, yaml.Unmarshal(d, &defaults))
	assert.Equal(t, true, defaults["nova_health_jobs_report"])
	assert.Equal(t, 1073741824, defaults["nova_health_jobs_out_cap"], "nexus's own cap on a job's out file")
	assert.Equal(t, 5, defaults["nova_health_jobs_top"])
}
