package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A runner's directory on a Mac carries .metadata_never_index, so Spotlight's mdworker does not index the checkout and
// build trees a job writes there (mini-m5 ran 29 of them beside a load of 200, 2026-12-03).
func TestGithubRunnerKeepsSpotlightOutOfARunnerDirectoryOnAMac(t *testing.T) {
	t.Parallel()
	task := roleTask(t, "roles/github-runner/tasks/unix-runner.yml", "Spotlight leaves the runner's directory alone (macOS)")
	assert.Contains(t, yamlText(task), ".metadata_never_index")
	assert.Equal(t, "ansible_facts['system'] == 'Darwin' and not (ansible_check_mode and github_runner_made is changed)", yamlText(task["when"]))
	assert.Equal(t, "{{ github_runner_user }}", yamlText(task["become_user"]), "written as the runner login, in its own home")
}
