package main

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// guard_test.go holds commit-guard to its rule on raw commit objects from a fake runner: no git runs here.
// guard_functional_test.go runs it on real repositories and through a real pre-push hook.

const guardTestRules = `# the guarded person and the markers
person alice@example.com
person Alice@Example.ORG
marker Co-Authored-By: Claude
marker Generated with [Claude Code]
marker co-authored-by: gpt
`

// fakeObject is one commit as the fake git holds it: its name and its raw object bytes.
type fakeObject struct{ sha, raw string }

// logRecord is a well-formed commit object with these parents, identities and message.
func logRecord(sha, parents, an, ae, cn, ce, body string) fakeObject {
	raw := "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\n"
	for _, p := range strings.Fields(parents) {
		raw += "parent " + p + "\n"
	}
	raw += "author " + an + " <" + ae + "> 1 +0000\ncommitter " + cn + " <" + ce + "> 1 +0000\n\n" + body
	return fakeObject{sha, raw}
}

const (
	shaMarked  = "1111111111111111111111111111111111111111"
	shaPlain   = "2222222222222222222222222222222222222222"
	shaSeat    = "3333333333333333333333333333333333333333"
	shaParent  = "9999999999999999999999999999999999999999"
	markedBody = "fleet: add a package\n\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n"
)

// guardGit is a repository of objects, newest first: rev-list lists them, rev-list --count counts them (or says
// count when it is set), cat-file --batch prints them. A code fails every call with err. It keeps each call's
// arguments.
type guardGit struct {
	objects   []fakeObject
	count     string
	err       string
	code      int
	calls     [][]string
	catStdins []string
}

func (f *guardGit) run(args []string, stdin string) (string, string, int) {
	f.calls = append(f.calls, append([]string{"git"}, args...))
	if f.code != 0 {
		return "", f.err, f.code
	}
	var out strings.Builder
	switch {
	case slices.Contains(args, "cat-file"):
		f.catStdins = append(f.catStdins, stdin)
		for _, sha := range strings.Fields(stdin) {
			for _, o := range f.objects {
				if o.sha == sha {
					fmt.Fprintf(&out, "%s commit %d\n%s\n", sha, len(o.raw), o.raw)
				}
			}
		}
	case slices.Contains(args, "--count"):
		fmt.Fprintf(&out, "%s\n", cmp.Or(f.count, strconv.Itoa(len(f.objects))))
	default:
		for _, o := range f.objects {
			out.WriteString(o.sha + "\n")
		}
	}
	return out.String(), "", 0
}

// guardCalls are the calls commit-guard makes on revs at at (the --no-replace-objects and -C prefix) for shas.
func guardCalls(at, revs []string, shas ...string) [][]string {
	calls := [][]string{
		slices.Concat([]string{"git"}, at, []string{"rev-list"}, revs),
		slices.Concat([]string{"git"}, at, []string{"rev-list", "--count"}, revs),
	}
	if len(shas) > 0 {
		calls = append(calls, slices.Concat([]string{"git"}, at, []string{"cat-file", "--batch"}))
	}
	return calls
}

func guardRun(t *testing.T, git *guardGit, stdin string, args ...string) (int, string, string) {
	t.Helper()
	rules := filepath.Join(t.TempDir(), "rules")
	require.NoError(t, os.WriteFile(rules, []byte(guardTestRules), 0o600))
	var out, errb bytes.Buffer
	code := commitGuard(append([]string{"--rules", rules}, args...), strings.NewReader(stdin), git.run, &out, &errb)
	return code, out.String(), errb.String()
}

// The negative control: a commit under the guarded address with an AI marker is refused, naming the commit, its
// author, the marker line and the rebase that rewrites it; the person's own plain commit and an AI-marked commit
// under the seat's own address pass.
func TestCommitGuardRefusesOnlyTheMarkedGuardedCommit(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{logRecord(shaMarked, shaPlain, "Alice", "alice@example.com", "Alice", "alice@example.com", markedBody),
		logRecord(shaPlain, shaSeat, "Alice", "alice@example.com", "Alice", "alice@example.com", "docs: a typo\n"),
		logRecord(shaSeat, shaParent, "bench-1", "bench-1@example.com", "bench-1", "bench-1@example.com", markedBody)}}
	code, out, errs := guardRun(t, git, "", "--repo", "/r", "origin/main..HEAD")
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.Equal(t, "nova-fleet commit-guard: commit "+shaMarked+" (author Alice <alice@example.com>, committer Alice <alice@example.com>) "+
		`carries the AI marker "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>" under a guarded address; `+
		"amend it as the seat's own identity (git config user.email <the seat's address>), run: git rebase --exec 'git commit --amend --no-edit --reset-author' "+shaMarked+"~1\n", errs)
	assert.Equal(t, guardCalls([]string{"--no-replace-objects", "-C", "/r"}, []string{"origin/main..HEAD"}, shaMarked), git.calls)
	assert.Equal(t, []string{shaMarked + "\n" + shaPlain + "\n" + shaSeat + "\n"}, git.catStdins)
}

func TestCommitGuardPassesPlainAndOtherIdentities(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{logRecord(shaPlain, shaSeat, "Alice", "alice@example.com", "Alice", "alice@example.com", "docs: a typo\n\nCo-Authored-By: Bob <bob@example.com>\n"),
		logRecord(shaSeat, shaParent, "bench-1", "bench-1@example.com", "GitHub", "noreply@github.com", markedBody)}}
	code, out, errs := guardRun(t, git, "", "HEAD~2..HEAD")
	assert.Equal(t, 0, code, errs)
	assert.Equal(t, "COMMIT-GUARD OK commits=2\n", out)
	assert.Empty(t, errs)
	assert.Equal(t, guardCalls([]string{"--no-replace-objects"}, []string{"HEAD~2..HEAD"}, shaPlain), git.calls, "no --repo: git finds the repository as a hook's would")
}

// The address may be the committer's alone, either address and the marker match without case, a marker may sit
// anywhere on its line, and a root commit's rebase is --root.
func TestCommitGuardCommitterCaseAndRoot(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{logRecord(shaMarked, "", "bench-1", "bench-1@example.com", "Alice", "ALICE@example.org", "init\n\n🤖 generated with [claude code](https://claude.com/claude-code)\n")}}
	code, _, errs := guardRun(t, git, "", "HEAD")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "(author bench-1 <bench-1@example.com>, committer Alice <ALICE@example.org>)")
	assert.Contains(t, errs, `carries the AI marker "🤖 generated with [claude code](https://claude.com/claude-code)"`)
	assert.True(t, strings.HasSuffix(errs, "--reset-author' --root\n"), errs)
}

func TestCommitGuardRulesRefused(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"person a@example.com\n": "want at least one person and one marker line, have 1 and 0",
		"marker x\n":             "want at least one person and one marker line, have 0 and 1",
		"person a@example.com\nmarker x\nauthor y\n": `line 3: "author" is neither person nor marker`,
		"person\nmarker x\n":                         "line 1: person has no value",
	} {
		_, err := parseRules(text)
		require.Error(t, err, text)
		assert.Equal(t, want, err.Error(), text)
	}
	r, err := parseRules(guardTestRules)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"alice@example.com": true, "alice@example.org": true}, r.people)
	assert.Equal(t, []string{"co-authored-by: claude", "generated with [claude code]", "co-authored-by: gpt"}, r.markers)
}

// A push sends each local sha, less what the remote had (its old sha) and what any remote-tracking branch reaches. A
// deletion sends nothing.
func TestPrePushRevs(t *testing.T) {
	t.Parallel()
	revs, err := prePushRevs("refs/heads/a " + shaMarked + " refs/heads/a " + shaParent + "\nrefs/heads/b " + shaPlain + " refs/heads/b " + zeroSHA + "\n(delete) " + zeroSHA + " refs/heads/c " + shaSeat + "\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"--ignore-missing", shaMarked, shaPlain, "^" + shaParent, "--not", "--remotes"}, revs)
	revs, err = prePushRevs("(delete) " + zeroSHA + " refs/heads/c " + shaSeat + "\n")
	require.NoError(t, err)
	assert.Nil(t, revs)
	_, err = prePushRevs("refs/heads/a " + shaMarked + "\n")
	assert.EqualError(t, err, `pre-push line "refs/heads/a `+shaMarked+`" has 2 fields, want 4`)
}

// --pre-push reads git's lines from stdin and logs what they send; a push of deletions alone runs no git.
func TestCommitGuardPrePush(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{logRecord(shaMarked, shaParent, "Alice", "alice@example.com", "Alice", "alice@example.com", markedBody)}}
	code, _, errs := guardRun(t, git, "refs/heads/a "+shaMarked+" refs/heads/a "+zeroSHA+"\n", "--pre-push", "origin", "git@example.com:o/r.git")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "commit "+shaMarked+" (author Alice <alice@example.com>")
	assert.Equal(t, guardCalls([]string{"--no-replace-objects"}, []string{"--ignore-missing", shaMarked, "--not", "--remotes"}, shaMarked), git.calls)

	git = &guardGit{}
	code, out, errs := guardRun(t, git, "(delete) "+zeroSHA+" refs/heads/c "+shaSeat+"\n", "--pre-push", "origin")
	assert.Equal(t, 0, code, errs)
	assert.Equal(t, "COMMIT-GUARD OK commits=0\n", out)
	assert.Empty(t, git.calls)
}

func TestCommitGuardRefusesItsInvocation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "nova-fleet commit-guard: want a revision such as origin/main..HEAD, or --pre-push <remote>; run: nova-fleet commit-guard -h\n"},
		{[]string{"--all"}, "nova-fleet commit-guard: unknown flag --all; run: nova-fleet commit-guard -h\n"},
		{[]string{"--pre-push"}, "nova-fleet commit-guard: --pre-push wants a value; run: nova-fleet commit-guard -h\n"},
		{[]string{"--pre-push", "origin", "url", "HEAD"}, "nova-fleet commit-guard: --pre-push takes the hook's <remote> [<url>], not revisions (HEAD); run: nova-fleet commit-guard -h\n"},
	} {
		git := &guardGit{}
		code, out, errs := guardRun(t, git, "", c.args...)
		assert.Equal(t, 2, code, c.args)
		assert.Empty(t, out)
		assert.Equal(t, c.want, errs, c.args)
		assert.Empty(t, git.calls)
	}
	var out, errb bytes.Buffer
	missing := filepath.Join(t.TempDir(), "none")
	assert.Equal(t, 2, commitGuard([]string{"--rules", missing, "HEAD"}, strings.NewReader(""), (&guardGit{}).run, &out, &errb))
	assert.Contains(t, errb.String(), "nova-fleet commit-guard: the rules cannot be read (open "+missing+": ")
	assert.True(t, strings.HasSuffix(errb.String(), "; the push-guard play writes them, run: nova-fleet help push-guard\n"), errb.String())
}

// A git that fails is exit 2 with its own words and the log line to run by hand.
func TestCommitGuardGitFails(t *testing.T) {
	t.Parallel()
	git := &guardGit{err: "fatal: ambiguous argument 'nope': unknown revision\n", code: 128}
	code, _, errs := guardRun(t, git, "", "--repo", "/a b", "nope")
	assert.Equal(t, 2, code)
	assert.Equal(t, "nova-fleet commit-guard: git rev-list exit 128: fatal: ambiguous argument 'nope': unknown revision; run: git --no-replace-objects -C '/a b' log --oneline nope\n", errs)
}

// rawObject is a commit object with the given identity headers, byte for byte, and the marked message.
func rawObject(sha, idents string) fakeObject {
	return fakeObject{sha, "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent " + shaParent + "\n" + idents + "\n" + markedBody}
}

// The headers are read as stored: an IBM037 commit (git log's %ae came back empty for it), a second author or
// committer line, an ident with two mails, a second encoding line, no author, and an author continued onto the next
// line are each refused, with the commit named; a UTF-8 encoding header and a gpgsig continuation are read.
func TestCommitGuardRefusesMalformedHeaders(t *testing.T) {
	t.Parallel()
	for name, idents := range map[string]string{
		"IBM037":              "author Alice <alice@example.com> 1 +0000\ncommitter Alice <alice@example.com> 1 +0000\nencoding IBM037\n",
		"duplicate author":    "author Alice <alice@example.com> 1 +0000\nauthor Bot <bot@example.com> 1 +0000\ncommitter Bot <bot@example.com> 1 +0000\n",
		"duplicate committer": "author Bot <bot@example.com> 1 +0000\ncommitter Alice <alice@example.com> 1 +0000\ncommitter Bot <bot@example.com> 1 +0000\n",
		"two mails":           "author Bot <bot@example.com> <alice@example.com> 1 +0000\ncommitter Bot <bot@example.com> 1 +0000\n",
		"duplicate encoding":  "author Alice <alice@example.com> 1 +0000\ncommitter Alice <alice@example.com> 1 +0000\nencoding IBM037\nencoding UTF-8\n",
		"no author":           "committer Bot <bot@example.com> 1 +0000\n",
		"continued author":    "author Bot <bot@example.com> 1 +0000\n alice@example.com\ncommitter Bot <bot@example.com> 1 +0000\n",
		"NUL":                 "author Bot <bot@example.com> 1 +0000\ncommitter Bot <bot@example.com\x00> 1 +0000\n",
	} {
		git := &guardGit{objects: []fakeObject{rawObject(shaMarked, idents)}}
		code, out, errs := guardRun(t, git, "", "HEAD")
		assert.Equal(t, 1, code, name)
		assert.Empty(t, out, name)
		assert.Contains(t, errs, "nova-fleet commit-guard: commit "+shaMarked, name)
		assert.Contains(t, errs, "the guard reads only a well-formed UTF-8 commit", name)
	}
	git := &guardGit{objects: []fakeObject{rawObject(shaSeat, "author Bot <bot@example.com> 1 +0000\ncommitter Bot <bot@example.com> 1 +0000\nencoding utf-8\ngpgsig -----BEGIN SSH SIGNATURE-----\n U1NIU0lH\n \n -----END SSH SIGNATURE-----\n")}}
	code, out, errs := guardRun(t, git, "", "HEAD")
	assert.Equal(t, 0, code, errs)
	assert.Equal(t, "COMMIT-GUARD OK commits=1\n", out)
}

// A Co-authored-by trailer naming a guarded address puts that person's identity on a marked commit under a seat's
// address; a trailer naming another passes.
func TestCommitGuardRefusesGuardedCoauthor(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{
		logRecord(shaMarked, shaParent, "bench-1", "bench-1@example.com", "bench-1", "bench-1@example.com", markedBody+"Co-authored-by: Alice <ALICE@example.com>\n"),
		logRecord(shaSeat, shaParent, "bench-1", "bench-1@example.com", "bench-1", "bench-1@example.com", markedBody+"Co-authored-by: Bob <bob@example.com>\n"),
	}}
	code, _, errs := guardRun(t, git, "", "HEAD")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "nova-fleet commit-guard: commit "+shaMarked+" (author bench-1 <bench-1@example.com>")
	assert.Contains(t, errs, "a Co-authored-by trailer naming a guarded address; drop the trailer")
	assert.NotContains(t, errs, shaSeat)
}

// Commits read must be as many as rev-list --count says, and cat-file's output exactly what was asked for.
func TestCommitGuardRefusesShortReads(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{logRecord(shaPlain, shaParent, "Bob", "bob@example.com", "Bob", "bob@example.com", "x\n")}, count: "2"}
	code, _, errs := guardRun(t, git, "", "HEAD")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "read 1 commits but git rev-list --count says 2")

	a, b := shaPlain, shaSeat
	obj := "tree " + a + "\nauthor A <a@x> 1 +0000\ncommitter A <a@x> 1 +0000\n\nm\n"
	one := fmt.Sprintf("%s commit %d\n%s\n", a, len(obj), obj)
	cs, err := parseBatch([]string{a}, []byte(one))
	require.NoError(t, err)
	assert.Equal(t, "a@x", cs[0].authorMail)
	for name, c := range map[string]struct {
		shas []string
		out  string
	}{
		"short":       {[]string{a, b}, one},
		"other order": {[]string{b}, one},
		"missing":     {[]string{a}, a + " missing\n"},
		"bad size":    {[]string{a}, fmt.Sprintf("%s commit %d\n%s\n", a, len(obj)+5, obj)},
		"extra":       {[]string{a}, one + one},
		"not commit":  {[]string{a}, fmt.Sprintf("%s blob %d\n%s\n", a, len(obj), obj)},
	} {
		_, err := parseBatch(c.shas, []byte(c.out))
		assert.Error(t, err, name)
	}
}
