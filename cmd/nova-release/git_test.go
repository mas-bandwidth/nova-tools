package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePatchReadsEachCommitsAddedLines(t *testing.T) {
	t.Parallel()
	patch := "\x01" + c2 + "\n" +
		"\n" +
		"diff --git a/main.go b/main.go\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/main.go\n" +
		"+++ b/main.go\n" +
		"@@ -3,0 +4,2 @@ func main() {\n" +
		"+\tfmt.Println(1)\n" +
		"++++ not a header: an added line\n" +
		"@@ -9 +11 @@\n" +
		"-old\n" +
		"+new\n" +
		"\\ No newline at end of file\n" +
		"diff --git a/logo.png b/logo.png\n" +
		"Binary files a/logo.png and b/logo.png differ\n" +
		"diff --git a/gone.txt b/gone.txt\n" +
		"deleted file mode 100644\n" +
		"--- a/gone.txt\n" +
		"+++ /dev/null\n" +
		"@@ -1 +0,0 @@\n" +
		"-bye\n" +
		"diff --git \"a/tab\\there.txt\" \"b/tab\\there.txt\"\n" +
		"new file mode 100644\n" +
		"--- /dev/null\n" +
		"+++ \"b/tab\\there.txt\"\n" +
		"@@ -0,0 +1 @@\n" +
		"+hello\n" +
		"\x01" + c3 + "\n" +
		"\n" +
		"diff --cc merged.txt\n" +
		"index 1,2..3\n" +
		"--- a/merged.txt\n" +
		"+++ b/merged.txt\n" +
		"@@@ -1,2 -1,2 +1,3 @@@\n" +
		"  same\n" +
		"- from one\n" +
		" -from two\n" +
		"++resolved by hand\n" +
		" +kept from one\n"
	assert.Equal(t, []addedLine{
		{c2, "main.go", 4, "\tfmt.Println(1)"},
		{c2, "main.go", 5, "+++ not a header: an added line"},
		{c2, "main.go", 11, "new"},
		{c2, "tab\there.txt", 1, "hello"},
		{c3, "merged.txt", 2, "resolved by hand"},
		{c3, "merged.txt", 3, "kept from one"},
	}, parsePatch([]byte(patch)))
}

func TestParseLsRemote(t *testing.T) {
	t.Parallel()
	refs, err := parseLsRemote([]byte(c1 + "\trefs/heads/main\n" + t1 + "\trefs/tags/v1.0.0\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"refs/heads/main": c1, "refs/tags/v1.0.0": t1}, refs)
	refs, err = parseLsRemote(nil)
	require.NoError(t, err)
	assert.Empty(t, refs)
	_, err = parseLsRemote([]byte("warning: something\n"))
	assert.Error(t, err)
}
