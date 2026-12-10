package main

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"os/exec"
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
// count when it is set), rev-list --full-history lists mailmap (those that change a .mailmap), cat-file --batch
// prints them, diff-tree --stdin prints each pair's header and the entries trees holds for its to tree, ls-remote
// prints remote. A code fails every call with err. It keeps each call's arguments, and rev-list's stdin.
type guardGit struct {
	objects   []fakeObject
	mailmap   []string
	trees     map[string]string
	remote    string
	revStdins []string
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
	case slices.Contains(args, "ls-remote"):
		out.WriteString(f.remote)
	case slices.Contains(args, "diff-tree"):
		for line := range strings.Lines(stdin) {
			out.WriteString(line + f.trees[strings.Fields(line)[1]])
		}
	case slices.Contains(args, "--stdin") && slices.Contains(args, "rev-list") && !slices.Contains(args, "--count") && !slices.Contains(args, "--full-history"):
		f.revStdins = append(f.revStdins, stdin)
		for _, o := range f.objects {
			out.WriteString(o.sha + "\n")
		}
	case slices.Contains(args, "--full-history"):
		for _, sha := range f.mailmap {
			out.WriteString(sha + "\n")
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
		slices.Concat([]string{"git"}, at, []string{"rev-list", "--full-history"}, revs, []string{"--", mailmapPathspec}),
	}
	if len(shas) > 0 {
		calls = append(calls, slices.Concat([]string{"git"}, at, []string{"cat-file", "--batch"}))
	}
	return calls
}

// plusTrees is calls and the diff-tree that reads the trees of marked commits (diffTreeArgs) at at.
func plusTrees(calls [][]string, at []string) [][]string {
	args, _ := diffTreeArgs(nil)
	return append(calls, slices.Concat([]string{"git"}, at, args))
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
	assert.Equal(t, plusTrees(guardCalls([]string{"--no-replace-objects", "-C", "/r"}, []string{"origin/main..HEAD"}, shaMarked), []string{"--no-replace-objects", "-C", "/r"}), git.calls)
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
	assert.Equal(t, plusTrees(guardCalls([]string{"--no-replace-objects"}, []string{"HEAD~2..HEAD"}, shaPlain), []string{"--no-replace-objects"}), git.calls, "no --repo: git finds the repository as a hook's would")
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
		"person a@example.com\n": "want at least one person line, and a marker or trailer line unless ai-only or seat; have 1 people, 0 markers, 0 trailers",
		"marker x\n":             "want at least one person line, and a marker or trailer line unless ai-only or seat; have 0 people, 1 markers, 0 trailers",
		"person a@example.com\nmarker x\nauthor y\n": `line 3: "author" is not person, marker, trailer, ai-only or seat`,
		"person\nmarker x\n":                         "line 1: person has no value",
	} {
		_, err := parseRules(text)
		require.Error(t, err, text)
		assert.Equal(t, want, err.Error(), text)
	}
	r, err := parseRules(guardTestRules)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"alice@example.com": true, "alice@example.org": true}, r.people)
	assert.Equal(t, []string{"co-authored-by:claude", "generatedwith[claudecode]", "co-authored-by:gpt"}, r.markers, "compared as addresses are: no spaces, lower case")
}

// A push sends each local sha, less what the remote had (its old sha) and what any remote-tracking branch reaches. A
// deletion sends nothing.
func TestPrePushRevs(t *testing.T) {
	t.Parallel()
	tips, old, err := prePushRevs("refs/heads/a " + shaMarked + " refs/heads/a " + shaParent + "\nrefs/heads/b " + shaPlain + " refs/heads/b " + zeroSHA + "\n(delete) " + zeroSHA + " refs/heads/c " + shaSeat + "\n")
	require.NoError(t, err)
	assert.Equal(t, []string{shaMarked, shaPlain}, tips)
	assert.Equal(t, []string{shaParent}, old)
	tips, old, err = prePushRevs("(delete) " + zeroSHA + " refs/heads/c " + shaSeat + "\n")
	require.NoError(t, err)
	assert.Nil(t, tips)
	assert.Nil(t, old)
	_, _, err = prePushRevs("refs/heads/a " + shaMarked + "\n")
	assert.EqualError(t, err, `pre-push line "refs/heads/a `+shaMarked+`" has 2 fields, want 4`)
}

// A push is checked against what the remote says it has: git ls-remote of the hook's URL first, then rev-list of the
// tips with the remote's objects and the old shas left out on its stdin, never --remotes. A deletion asks nothing; a
// remote that cannot be asked, or answers what the guard cannot read, refuses the push.
func TestCommitGuardPrePush(t *testing.T) {
	t.Parallel()
	shaHave := strings.Repeat("7", 40)
	git := &guardGit{objects: []fakeObject{logRecord(shaMarked, shaParent, "Alice", "alice@example.com", "Alice", "alice@example.com", markedBody)}, remote: shaHave + "\trefs/heads/main\n"}
	code, _, errs := guardRun(t, git, "refs/heads/a "+shaMarked+" refs/heads/a "+shaParent+"\n", "--pre-push", "origin", "git@example.com:o/r.git")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "commit "+shaMarked+" (author Alice <alice@example.com>")
	at := []string{"--no-replace-objects"}
	assert.Equal(t, plusTrees(append([][]string{slices.Concat([]string{"git"}, at, []string{"ls-remote", "--", "git@example.com:o/r.git"})},
		guardCalls(at, []string{"--ignore-missing", "--stdin", shaMarked}, shaMarked)...), at), git.calls)
	assert.Equal(t, []string{"^" + shaParent + "\n^" + shaHave + "\n"}, git.revStdins)
	for _, c := range git.calls {
		assert.NotContains(t, c, "--remotes")
	}

	git = &guardGit{objects: []fakeObject{logRecord(shaPlain, shaParent, "Bob", "bob@example.com", "Bob", "bob@example.com", "x\n")}}
	code, _, _ = guardRun(t, git, "refs/heads/a "+shaPlain+" refs/heads/a "+zeroSHA+"\n", "--pre-push", "origin")
	assert.Equal(t, 0, code)
	assert.Equal(t, []string{"git", "--no-replace-objects", "ls-remote", "--", "origin"}, git.calls[0], "no URL: the remote's name")

	git = &guardGit{}
	code, out, errs := guardRun(t, git, "(delete) "+zeroSHA+" refs/heads/c "+shaSeat+"\n", "--pre-push", "origin")
	assert.Equal(t, 0, code, errs)
	assert.Equal(t, "COMMIT-GUARD OK commits=0\n", out)
	assert.Empty(t, git.calls)

	git = &guardGit{remote: "not a line\n"}
	code, _, errs = guardRun(t, git, "refs/heads/a "+shaMarked+" refs/heads/a "+zeroSHA+"\n", "--pre-push", "origin")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, `git ls-remote printed "not a line"`)
	git = &guardGit{err: "fatal: could not read from remote repository\n", code: 128}
	code, _, errs = guardRun(t, git, "refs/heads/a "+shaMarked+" refs/heads/a "+zeroSHA+"\n", "--pre-push", "origin")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "git ls-remote exit 128: fatal: could not read from remote repository")
}

// The guard reads every trailer git reads (trailerDifferential, guardraw_test.go), against this machine's git
// interpret-trailers with no configuration; skipped where there is no git.
func TestGuardTrailersMatchGit(t *testing.T) {
	t.Parallel()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on this machine")
	}
	dir := t.TempDir()
	trailerDifferential(t, func(msg string) (string, error) {
		cmd := exec.Command(gitPath, "interpret-trailers", "--parse")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(msg)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.Output()
		return string(out), err
	})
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

// rawCaseRefusals are the words of the stderr line for each refusal a shared case wants.
var rawCaseRefusals = map[string]string{
	"refuse":          "under a guarded address; amend it as the seat's own identity",
	"trailer":         "trailer naming a guarded address; drop the trailer",
	"ai-only":         "is under a guarded address, which no commit on an ai-only login may be, marked or not (ai-only rule); amend it",
	"ai-only trailer": "trailer naming a guarded address, which no commit on an ai-only login may, marked or not (ai-only rule); drop the trailer",
	"seat":            "is not a seat line of the rules (seat rule); amend it as the seat's own identity",
}

// Every shared case (guardraw_test.go) through the whole verb, under its rules, its object served raw: a pass is
// COMMIT-GUARD OK, a refusal by a rule names the commit, the rule and the fix, and a header that does not parse
// names the commit and why.
func TestCommitGuardRawCases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i, c := range rawCases {
		rules := filepath.Join(dir, strconv.Itoa(i))
		require.NoError(t, os.WriteFile(rules, []byte(rawCaseRulesOf(c.rules)), 0o600))
		git := &guardGit{objects: []fakeObject{{shaMarked, c.raw}}}
		var out, errb bytes.Buffer
		code := commitGuard([]string{"--rules", rules, "HEAD"}, strings.NewReader(""), git.run, &out, &errb)
		switch c.want {
		case "pass":
			assert.Equal(t, 0, code, c.name+": "+errb.String())
			assert.Equal(t, "COMMIT-GUARD OK commits=1\n", out.String(), c.name)
		case "malformed":
			assert.Equal(t, 1, code, c.name)
			assert.Contains(t, errb.String(), "nova-fleet commit-guard: commit "+shaMarked, c.name)
			assert.Contains(t, errb.String(), "the guard reads only a well-formed UTF-8 commit", c.name)
		default:
			assert.Equal(t, 1, code, c.name)
			assert.Contains(t, errb.String(), rawCaseRefusals[c.want], c.name)
		}
	}
}

// Commits read must be as many as rev-list --count says.
func TestCommitGuardRefusesShortReads(t *testing.T) {
	t.Parallel()
	git := &guardGit{objects: []fakeObject{logRecord(shaPlain, shaParent, "Bob", "bob@example.com", "Bob", "bob@example.com", "x\n")}, count: "2"}
	code, _, errs := guardRun(t, git, "", "HEAD")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "read 1 commits but git rev-list --count says 2")
}

// A commit git lists as changing a .mailmap is refused when marked, whoever made it, naming the mailmap rule; the
// same commit unmarked passes under marker rules and is refused under ai-only rules.
func TestCommitGuardMailmap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, c := range []struct {
		name, rules, body, want string
	}{
		{"marked", guardTestRules, markedBody, "carries the AI marker \"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\" and adds, changes or removes a .mailmap"},
		{"unmarked", guardTestRules, "people\n", ""},
		{"unmarked, ai-only", "person alice@example.com\nai-only\n", "people\n", "adds, changes or removes a .mailmap, which no commit on an ai-only login may (mailmap rule)"},
	} {
		rules := filepath.Join(dir, c.name)
		require.NoError(t, os.WriteFile(rules, []byte(c.rules), 0o600))
		git := &guardGit{objects: []fakeObject{logRecord(shaSeat, shaParent, "Bench", "bench-1@example.com", "Bench", "bench-1@example.com", c.body)}, mailmap: []string{shaSeat}}
		var out, errb bytes.Buffer
		code := commitGuard([]string{"--rules", rules, "HEAD~1..HEAD"}, strings.NewReader(""), git.run, &out, &errb)
		if c.want == "" {
			assert.Equal(t, 0, code, c.name+": "+errb.String())
			continue
		}
		assert.Equal(t, 1, code, c.name)
		assert.Contains(t, errb.String(), "nova-fleet commit-guard: commit "+shaSeat, c.name)
		assert.Contains(t, errb.String(), c.want, c.name)
	}
}

// A marked commit whose tree holds a .mailmap that is not a regular file is refused, naming the mailmap-kind rule;
// unmarked it passes, and under ai-only it is refused; git is asked for the trees of those commits alone.
func TestCommitGuardMailmapKind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	link := ":000000 120000 " + strings.Repeat("0", 40) + " " + strings.Repeat("e", 40) + " A\x00.mailmap\x00"
	for _, c := range []struct {
		name, rules, body, want string
		asked                   bool
	}{
		{"marked", guardTestRules, markedBody, "carries the AI marker \"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\" and its tree holds a .mailmap that is not a regular file", true},
		{"unmarked", guardTestRules, "people\n", "", false},
		{"unmarked, ai-only", "person alice@example.com\nai-only\n", "people\n", "has a .mailmap in its tree that is not a regular file (a symlink, submodule or directory), which no commit on an ai-only login may (mailmap-kind rule)", true},
	} {
		rules := filepath.Join(dir, c.name)
		require.NoError(t, os.WriteFile(rules, []byte(c.rules), 0o600))
		git := &guardGit{objects: []fakeObject{logRecord(shaSeat, shaParent, "Bench", "bench-1@example.com", "Bench", "bench-1@example.com", c.body)},
			trees: map[string]string{"4b825dc642cb6eb9a060e54bf8d69288fbee4904": link}}
		var out, errb bytes.Buffer
		code := commitGuard([]string{"--rules", rules, "HEAD~1..HEAD"}, strings.NewReader(""), git.run, &out, &errb)
		asked := slices.ContainsFunc(git.calls, func(call []string) bool { return slices.Contains(call, "diff-tree") })
		assert.Equal(t, c.asked, asked, c.name+": git asked for the trees")
		if c.want == "" {
			assert.Equal(t, 0, code, c.name+": "+errb.String())
			continue
		}
		assert.Equal(t, 1, code, c.name)
		assert.Contains(t, errb.String(), "nova-fleet commit-guard: commit "+shaSeat, c.name)
		assert.Contains(t, errb.String(), c.want, c.name)
	}
}
