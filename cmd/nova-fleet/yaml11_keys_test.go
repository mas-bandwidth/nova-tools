package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ansible reads YAML 1.1, where on, off, yes, no, y and n are booleans, as keys too: `{ name: x, on: true }` is a map
// with the key True, and `item.on` is undefined (the health play's guard timers, hetzner-3, 2026-12-22; a `vars: off:` the
// same day). No play, role task or default file names a key so (the text of block scalars, shell, is not YAML keys).
func TestNoYAML11BooleanKeys(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.yml")
	require.NoError(t, err)
	for _, g := range []string{"roles/*/tasks/*.yml", "roles/*/defaults/*.yml", "roles/*/handlers/*.yml", "roles/*/vars/*.yml"} {
		m, err := filepath.Glob(g)
		require.NoError(t, err)
		files = append(files, m...)
	}
	require.NotEmpty(t, files)
	key := regexp.MustCompile(`(?i)(^\s*(-\s+)?|[{,]\s*)(on|off|yes|no|y|n)\s*:(\s|$)`)
	block := regexp.MustCompile(`:\s*[|>][-+]?\s*$`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		inBlock, blockIndent := false, 0
		for i, l := range strings.Split(string(b), "\n") {
			indent := len(l) - len(strings.TrimLeft(l, " "))
			if inBlock {
				if strings.TrimSpace(l) == "" || indent > blockIndent {
					continue
				}
				inBlock = false
			}
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			assert.False(t, key.MatchString(l), "%s:%d: a YAML 1.1 boolean as a key: %s", f, i+1, strings.TrimSpace(l))
			if block.MatchString(l) {
				inBlock, blockIndent = true, indent
			}
		}
	}
}
