package main

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ssh-names writes into each AI's home only as the AI (home-file.sh install), after a root lstat of every part of
// every path it writes there; what root writes is a directory only root reaches. A dest under /home, a file module
// on an AI's path, or a copy as root into the home would be a write through a link the AI made (cold review of the
// 2026-12-17 drift series, finding 1).
func TestSSHNamesWritesAnAIsHomeOnlyAsTheAI(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("ssh-names.yml")
	require.NoError(t, err)
	s := string(b)
	assert.NotContains(t, s, `dest: "/home/`, "no root write into an AI's home")
	assert.NotContains(t, s, `path: "/home/{{ item }}`, "no file module on an AI's path")
	links := strings.Index(s, "- name: no link in the paths written in each AI's home (lstat, as root)")
	refuse := strings.Index(s, "- name: an AI's home holds no link this play would write through")
	stage := strings.Index(s, "- name: a directory only root reaches, for the AIs' files before they are installed")
	install := strings.Index(s, "- name: each AI's fleet config, its copy of the host keys and its ~/.ssh/config, installed as the AI")
	clean := strings.Index(s, "- name: the staging directory, removed")
	require.True(t, links > 0 && refuse > links && stage > refuse && install > stage && clean > install, "order: links %d refuse %d stage %d install %d clean %d", links, refuse, stage, install, clean)
	assert.Contains(t, s[links:refuse], "home-file.sh refuse-links {{ item | quote }}\n          .ssh .ssh/config .ssh/config.d .ssh/config.d/nova-fleet .ssh/nova-fleet.known_hosts")
	assert.Contains(t, s[install:clean], "home-file.sh install {{ item.0 | quote }}")
	for _, rel := range []string{"'.ssh/config.d/nova-fleet'", "'.ssh/nova-fleet.known_hosts'", "'.ssh/config'"} {
		assert.Contains(t, s[install:clean], rel)
	}
	assert.Contains(t, s[stage:install], `validate: "{{ ssh_names_validate }} {{ ssh_names_ai_client | quote }}"`, "every ssh client still reads it first")
}
