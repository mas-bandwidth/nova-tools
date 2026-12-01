package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScratchEnvDefaultsTheTemporaryDirectory: with no --env TMPDIR the wall's
// command gets TMPDIR and GOTMPDIR under the first --write (the wall grants no
// /tmp, where a Go build makes its work dir); a passed TMPDIR is kept and Go
// follows it; a passed GOTMPDIR is kept; no --write changes nothing.
func TestScratchEnvDefaultsTheTemporaryDirectory(t *testing.T) {
	t.Parallel()
	w := &wall{writes: []string{"/work/a", "/work/b"}}
	kept := []string{"PATH=/usr/bin", "HOME=/work/a"}
	dir := filepath.Join("/work/a", scratchName)

	env, got := scratchEnv(w, kept, nil)
	assert.Equal(t, dir, got)
	assert.Equal(t, []string{"PATH=/usr/bin", "HOME=/work/a", "TMPDIR=" + dir, "GOTMPDIR=" + dir}, env)
	assert.Equal(t, []string{"PATH=/usr/bin", "HOME=/work/a"}, kept, "kept is not changed in place")

	env, got = scratchEnv(w, append(kept, "TMPDIR=/work/b/t"), []string{"TMPDIR"})
	assert.Equal(t, "", got)
	assert.Equal(t, []string{"PATH=/usr/bin", "HOME=/work/a", "TMPDIR=/work/b/t"}, env, "Go follows a passed TMPDIR")

	env, got = scratchEnv(w, append(kept, "GOTMPDIR=/work/b/g"), []string{"GOTMPDIR"})
	assert.Equal(t, dir, got)
	assert.Equal(t, []string{"PATH=/usr/bin", "HOME=/work/a", "GOTMPDIR=/work/b/g", "TMPDIR=" + dir}, env)

	env, got = scratchEnv(&wall{reads: []string{"/r"}}, kept, nil)
	assert.Equal(t, "", got)
	assert.Equal(t, kept, env, "no --write: nothing is writable to point at")

	// the wall-apply child gets the parent's env, whose TMPDIR passedEnv drops
	// (not an --env name), and computes the same values
	child, _ := scratchEnv(w, passedEnv(env, nil), nil)
	parent, _ := scratchEnv(w, kept, nil)
	assert.Equal(t, parent, child)
}

func TestMakeScratch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, scratchName)
	require.Nil(t, makeScratch(dir))
	fi, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	assert.Nil(t, makeScratch(dir), "one there already is used")

	file := filepath.Join(root, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	r := makeScratch(file)
	require.NotNil(t, r)
	assert.Equal(t, "scratch", r.reason)
	assert.Contains(t, r.text, "pass --env TMPDIR naming a directory inside a --write")

	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(t.TempDir(), link))
	assert.NotNil(t, makeScratch(link), "a link is not the scratch directory")
}
