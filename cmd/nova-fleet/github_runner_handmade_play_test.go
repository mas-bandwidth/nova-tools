package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A runner made by hand before the play sits in a directory named for no <i> (mini-m5's robotgamedevelopers-inky,
// 2026-12-03): the record's retire loop finds it by its .runner and retires it under its own name.
func TestGithubRunnerRecordFindsAHandMadeRunnerByItsRegistration(t *testing.T) {
	t.Parallel()
	task := roleTask(t, "roles/github-runner/tasks/record.yml", "the registered directories on the host, whatever they are named")
	text := yamlText(task)
	assert.Contains(t, text, ".runner")
	assert.Contains(t, text, "hidden")
	strays := roleTask(t, "roles/github-runner/tasks/record.yml", "the runners on the host that the record does not want")
	assert.Contains(t, yamlText(strays), "github_runner_record_registered")
	assert.Contains(t, yamlText(strays), "reject")
}

func TestGithubRunnerRetiresAHandMadeRunnerFromItsOwnDirectory(t *testing.T) {
	t.Parallel()
	task := roleTask(t, "roles/github-runner/tasks/unix-retire.yml", "the retiring runner's names")
	assert.Contains(t, yamlText(task), "github_runner_retire_name")
}
