package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A node already Running with other tags is retagged through the Tailscale API (what nova-fleet up does for a node on
// the tailnet): no new key and no `tailscale up --reset`, so its name, address and connections stay. The request
// leaves from the control node, never with the key in a log, and never under --check. Without TAILSCALE_API_KEY the
// play still stops with the console command.
func TestTailscaleRoleRetagsARunningNodeThroughTheAPI(t *testing.T) {
	t.Parallel()
	const file = "roles/tailscale/tasks/main.yml"
	api := roleTask(t, file, "a running node's tags set through the Tailscale API (WOULD-RETAG under --check)")
	text := yamlText(api)
	assert.Contains(t, text, "/device/{{ ts_self.ID }}/tags")
	assert.Equal(t, "localhost", yamlText(api["delegate_to"]))
	assert.Equal(t, "true", yamlText(api["no_log"]), "the API key is never logged")
	assert.Contains(t, yamlText(api["when"]), "not ansible_check_mode", "--check sends nothing")
	assert.Contains(t, yamlText(api["when"]), "ts_retag")

	stop := roleTask(t, file, "a running node keeps its tags (with no API key, retagging is done at its console)")
	assert.Contains(t, yamlText(stop["when"]), "TAILSCALE_API_KEY")
	assert.Contains(t, yamlText(stop["when"]), "== 0")

	read := roleTask(t, file, "the node's tags, read again once the API has set them")
	assert.NotEmpty(t, yamlText(read["until"]), "the node's own view of its tags is waited for")
	rep := roleTask(t, file, "the retag, reported (WOULD-RETAG under --check, which sends nothing)")
	assert.Contains(t, yamlText(rep), "TAILNET RETAG")
	assert.Contains(t, yamlText(rep), "WOULD-RETAG")
}
