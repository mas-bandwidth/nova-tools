package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const guardHelp = `nova-fleet commit-guard [--rules FILE] [--repo DIR] <revision>...
nova-fleet commit-guard [--rules FILE] [--repo DIR] --pre-push <remote> [<url>]

Refuse a commit whose author or committer address is a guarded person's and whose message carries
an AI marker: an AI made it under that person's identity; a Co-authored-by trailer naming a
guarded person counts too. The person's own unmarked commits pass, as does every commit under
another identity. Each commit is read as its raw object (git cat-file), never through git log's
re-encoding, and one whose headers do not parse, or whose encoding is not UTF-8, is refused.
The commits are git rev-list <revision>... in --repo
(default the current directory), such as origin/main..HEAD; with --pre-push, those a push sends:
stdin is the pre-push hook's "<local ref> <local sha> <remote ref> <remote sha>" lines, less what
the remote's old sha or any remote-tracking branch reaches. The push-guard play installs
the hook (nova-fleet help push-guard).

--rules FILE (default ~/.config/nova-fleet/commit-guard, which push-guard writes), one rule a line,
# a comment, at least one of each kind; both compare without case:
  person <address>   a guarded person's commit address
  marker <text>      a message line holding <text> marks the commit (Co-Authored-By: Claude)

Each refused commit is one line on stderr, then exit 1:
  nova-fleet commit-guard: commit <sha> (author <name> <address>, committer <name> <address>) carries the AI marker "<line>" under a guarded address; amend it as the seat's own identity (git config user.email <the seat's address>), run: git rebase --exec 'git commit --amend --no-edit --reset-author' <sha>~1
(--root for a root commit; it resets every later commit's author too; the commit at HEAD alone:
git commit --amend --no-edit --reset-author).
Otherwise COMMIT-GUARD OK commits=<n>. Exit: 0 every commit passes; 1 a commit is refused; 2 could
not run (rules missing or malformed, a bad argument, git failed).
`

// guardRules are the guarded addresses (lower case) and the AI markers (lower case) of a rules file.
type guardRules struct {
	people  map[string]bool
	markers []string
}

// parseRules reads a rules file's text: person and marker lines, comments and blank lines.
func parseRules(text string) (guardRules, error) {
	r := guardRules{people: map[string]bool{}}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, value, _ := strings.Cut(line, " ")
		value = strings.ToLower(strings.TrimSpace(value))
		switch {
		case value == "":
			return r, fmt.Errorf("line %d: %s has no value", i+1, kind)
		case kind == "person":
			r.people[value] = true
		case kind == "marker":
			r.markers = append(r.markers, value)
		default:
			return r, fmt.Errorf("line %d: %q is neither person nor marker", i+1, kind)
		}
	}
	if len(r.people) == 0 || len(r.markers) == 0 {
		return r, fmt.Errorf("want at least one person and one marker line, have %d and %d", len(r.people), len(r.markers))
	}
	return r, nil
}

// guardCommit is one commit as its raw object names it: the identities' bytes as stored, never re-encoded.
type guardCommit struct {
	sha, parents, authorName, authorMail, committerName, committerMail, body string
	coauthors                                                                []string
	// malformed is why the commit's headers do not parse, refusing it; "" when they do.
	malformed string
	// coauthorOnly is set on a refused commit whose guarded address is in a Co-authored-by trailer alone.
	coauthorOnly bool
}

// parseRawCommit reads a commit object's bytes as git cat-file prints them. git log's %ae and %B re-encode a commit
// from its encoding header to UTF-8 first, so a commit made under i18n.commitEncoding=IBM037 shows an empty %ae
// while its raw author line names the guarded address; read raw, the guard sees what GitHub and every ASCII reader
// see. A commit is refused, never passed, when its headers do not parse: no or more than one author, committer or
// encoding line, an ident not of the form "name <mail> seconds +zone", a NUL in the headers, or an encoding the guard
// cannot read as bytes (anything but UTF-8).
func parseRawCommit(sha string, raw []byte) (guardCommit, error) {
	c := guardCommit{sha: sha}
	head, body, _ := bytes.Cut(raw, []byte("\n\n")) // ignored: a commit without a message has no blank line
	c.body = string(body)
	if bytes.IndexByte(head, 0) >= 0 {
		return c, fmt.Errorf("commit %s has a NUL in its headers", sha)
	}
	var parents []string
	seen := map[string]int{}
	last := ""
	for line := range strings.SplitSeq(strings.TrimSuffix(string(head), "\n"), "\n") {
		if strings.HasPrefix(line, " ") {
			// A continuation (gpgsig, mergetag): only of a header the guard does not read.
			switch last {
			case "", "tree", "parent", "author", "committer", "encoding":
				return c, fmt.Errorf("commit %s has a continuation line after %q", sha, last)
			}
			continue
		}
		key, value, ok := strings.Cut(line, " ")
		if !ok || key == "" {
			return c, fmt.Errorf("commit %s has a header line without a value", sha)
		}
		last = key
		seen[key]++
		var err error
		switch key {
		case "parent":
			parents = append(parents, value)
		case "author":
			c.authorName, c.authorMail, err = parseIdent(value)
		case "committer":
			c.committerName, c.committerMail, err = parseIdent(value)
		case "encoding":
			if v := strings.ToLower(value); v != "utf-8" && v != "utf8" {
				err = fmt.Errorf("encoding %q, which the guard does not read", value)
			}
		}
		if err != nil {
			return c, fmt.Errorf("commit %s: %w", sha, err)
		}
	}
	for _, key := range []string{"tree", "author", "committer"} {
		if seen[key] != 1 {
			return c, fmt.Errorf("commit %s has %d %s lines, want 1", sha, seen[key], key)
		}
	}
	if seen["encoding"] > 1 {
		return c, fmt.Errorf("commit %s has %d encoding lines", sha, seen["encoding"])
	}
	c.parents = strings.Join(parents, " ")
	for line := range strings.SplitSeq(c.body, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "co-authored-by") {
			continue
		}
		if _, mail, err := parseIdent(strings.TrimSpace(value) + " 0 +0000"); err == nil {
			c.coauthors = append(c.coauthors, mail)
		} else if i, j := strings.IndexByte(value, '<'), strings.LastIndexByte(value, '>'); i >= 0 && j > i {
			// A trailer git would not accept as an ident still names whoever sits between its outer brackets.
			c.coauthors = append(c.coauthors, strings.TrimSpace(value[i+1:j]))
		}
	}
	return c, nil
}

// identRest is what follows the mail in an author or committer line: seconds since the epoch and the zone.
var identRest = regexp.MustCompile(`^> [0-9]+ [+-][0-9]{4}$`)

// parseIdent splits "name <mail> seconds +zone", with exactly one < and one >, as git fsck --strict wants it.
func parseIdent(v string) (name, mail string, err error) {
	lt, gt := strings.IndexByte(v, '<'), strings.IndexByte(v, '>')
	if lt < 0 || gt < lt || strings.Count(v, "<") != 1 || strings.Count(v, ">") != 1 || !identRest.MatchString(v[gt:]) {
		return "", "", errors.New("an ident that is not \"name <mail> seconds +zone\"")
	}
	return strings.TrimSpace(v[:lt]), v[lt+1 : gt], nil
}

// parseBatch reads git cat-file --batch output for shas, in order: "<sha> commit <size>\n<bytes>\n" each. A
// commit whose headers do not parse comes back with malformed set; output that is not what was asked for is an error.
func parseBatch(shas []string, out []byte) ([]guardCommit, error) {
	commits := make([]guardCommit, 0, len(shas))
	for _, sha := range shas {
		line, rest, ok := bytes.Cut(out, []byte("\n"))
		f := strings.Fields(string(line))
		if !ok || len(f) != 3 || f[0] != sha || f[1] != "commit" {
			return nil, fmt.Errorf("git cat-file did not print commit %s", sha)
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("git cat-file printed a bad size for commit %s", sha)
		}
		c, err := parseRawCommit(sha, rest[:size])
		if err != nil {
			c = guardCommit{sha: sha, malformed: err.Error()}
		}
		commits = append(commits, c)
		out = rest[size+1:]
	}
	if len(out) != 0 {
		return nil, errors.New("git cat-file printed more than the commits asked for")
	}
	return commits, nil
}

// judge is the marker line that refuses c under r, or "" when c passes.
// The identities read are the author, the committer and every Co-authored-by trailer.
func (r guardRules) judge(c guardCommit) string {
	if !r.people[strings.ToLower(c.authorMail)] && !r.people[strings.ToLower(c.committerMail)] && !r.guardedCoauthor(c) {
		return ""
	}
	for line := range strings.SplitSeq(c.body, "\n") {
		low := strings.ToLower(line)
		for _, m := range r.markers {
			if strings.Contains(low, m) {
				return strings.TrimSpace(line)
			}
		}
	}
	return ""
}

// guardedCoauthor says whether a Co-authored-by trailer of c names a guarded address.
func (r guardRules) guardedCoauthor(c guardCommit) bool {
	return slices.ContainsFunc(c.coauthors, func(m string) bool { return r.people[strings.ToLower(m)] })
}

// refusal is the stderr line for a refused commit: who made it, the marker, and the rebase that rewrites it.
func (c guardCommit) refusal(marker string) string {
	base := c.sha + "~1"
	if c.parents == "" {
		base = "--root"
	}
	if c.coauthorOnly {
		return fmt.Sprintf("nova-fleet commit-guard: commit %s (author %s <%s>, committer %s <%s>) carries the AI marker %q and a Co-authored-by trailer naming a guarded address; "+
			"drop the trailer: git rebase --exec 'git commit --amend' %s, or git commit --amend for the commit at HEAD",
			c.sha, c.authorName, c.authorMail, c.committerName, c.committerMail, marker, base)
	}
	return fmt.Sprintf("nova-fleet commit-guard: commit %s (author %s <%s>, committer %s <%s>) carries the AI marker %q under a guarded address; "+
		"amend it as the seat's own identity (git config user.email <the seat's address>), run: git rebase --exec 'git commit --amend --no-edit --reset-author' %s",
		c.sha, c.authorName, c.authorMail, c.committerName, c.committerMail, marker, base)
}

// objectName is a full SHA-1 or SHA-256 object name, as git rev-list prints one.
var objectName = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

const zeroSHA = "0000000000000000000000000000000000000000"

// prePushRevs turns the pre-push hook's stdin into git rev-list arguments: every pushed sha, less what the remote had
// (each old sha) and what any remote-tracking branch reaches, so a push to a URL or a remote never fetched does not
// check history already published elsewhere. A deletion pushes nothing; none left is nil.
func prePushRevs(lines string) ([]string, error) {
	var want, have []string
	for line := range strings.SplitSeq(lines, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 {
			return nil, fmt.Errorf("pre-push line %q has %d fields, want 4", line, len(f))
		}
		local, old := f[1], f[3]
		if strings.Trim(local, "0") == "" {
			continue
		}
		want = append(want, local)
		if strings.Trim(old, "0") != "" {
			have = append(have, "^"+old)
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	revs := append([]string{"--ignore-missing"}, want...)
	revs = append(revs, have...)
	return append(revs, "--not", "--remotes"), nil
}

// gitFunc runs git with args and stdin to its end: its stdout, stderr and exit code (127 when it could not start).
type gitFunc func(args []string, stdin string) (string, string, int)

// runGit is gitFunc on this machine's git, in the caller's environment as a hook's git would run.
func runGit(args []string, stdin string) (string, string, int) {
	cmd := exec.Command("git", args...)
	var o, e strings.Builder
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &o, &e
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		return o.String(), e.String(), max(ee.ExitCode(), 1)
	case err != nil:
		return o.String(), err.Error(), 127
	}
	return o.String(), e.String(), 0
}

func runCommitGuard(args []string, stdout, stderr io.Writer) int {
	return commitGuard(args, os.Stdin, runGit, stdout, stderr)
}

// commitGuard is the verb with its seams: the hook's stdin and the runner git goes through.
func commitGuard(args []string, stdin io.Reader, git gitFunc, stdout, stderr io.Writer) int {
	refuse := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "nova-fleet commit-guard: %s\n", fmt.Sprintf(format, a...))
		return code
	}
	var rules, repo string
	var revs []string
	prePush := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-h", "--help":
			fmt.Fprint(stdout, guardHelp)
			return 0
		case "--rules", "--repo", "--pre-push":
			if i+1 >= len(args) || args[i+1] == "" {
				return refuse(2, "%s wants a value; run: nova-fleet commit-guard -h", a)
			}
			i++
			switch a {
			case "--rules":
				rules = args[i]
			case "--repo":
				repo = args[i]
			default:
				prePush = true
			}
		default:
			if strings.HasPrefix(a, "-") {
				return refuse(2, "unknown flag %s; run: nova-fleet commit-guard -h", a)
			}
			revs = append(revs, a)
		}
	}
	switch {
	case prePush && len(revs) > 1:
		return refuse(2, "--pre-push takes the hook's <remote> [<url>], not revisions (%s); run: nova-fleet commit-guard -h", strings.Join(revs[1:], " "))
	case !prePush && len(revs) == 0:
		return refuse(2, "want a revision such as origin/main..HEAD, or --pre-push <remote>; run: nova-fleet commit-guard -h")
	}
	if rules == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return refuse(2, "no home directory for the default rules (%v); run: nova-fleet commit-guard --rules <file> ...", err)
		}
		rules = filepath.Join(home, ".config", "nova-fleet", "commit-guard")
	}
	text, err := os.ReadFile(rules)
	if err != nil {
		return refuse(2, "the rules cannot be read (%v); the push-guard play writes them, run: nova-fleet help push-guard", err)
	}
	r, err := parseRules(string(text))
	if err != nil {
		return refuse(2, "rules %s: %v; run: nova-fleet commit-guard -h", rules, err)
	}
	if prePush {
		in, err := io.ReadAll(stdin)
		if err != nil {
			return refuse(2, "reading the pre-push lines from stdin: %v; run: nova-fleet commit-guard -h", err)
		}
		if revs, err = prePushRevs(string(in)); err != nil {
			return refuse(2, "%v; run: nova-fleet commit-guard -h", err)
		}
	}
	var commits []guardCommit
	if len(revs) > 0 {
		at := []string{"--no-replace-objects"}
		if repo != "" {
			at = append(at, "-C", repo)
		}
		// The commits come from plain rev-list and are read as raw objects: no git formatting, so no re-encoding of
		// an encoding header's charset, sits between the object and the rule.
		gitOut := func(verb []string, in string) (string, bool) {
			out, why, code := git(slices.Concat(at, verb, revs), in)
			if code != 0 {
				refuse(2, "git %s exit %d: %s; run: %s", verb[0], code, cmp.Or(oneLine(why), "(nothing on stderr)"), shellJoin(slices.Concat([]string{"git"}, at, []string{"log", "--oneline"}, revs)))
			}
			return out, code == 0
		}
		list, ok := gitOut([]string{"rev-list"}, "")
		if !ok {
			return 2
		}
		count, ok := gitOut([]string{"rev-list", "--count"}, "")
		if !ok {
			return 2
		}
		shas := strings.Fields(list)
		for _, sha := range shas {
			if !objectName.MatchString(sha) {
				return refuse(2, "git rev-list printed %q, not an object name; run: git --version", sha)
			}
		}
		if len(shas) > 0 {
			objects, why, code := git(slices.Concat(at, []string{"cat-file", "--batch"}), strings.Join(shas, "\n")+"\n")
			if code != 0 {
				return refuse(2, "git cat-file exit %d: %s; run: git --version", code, cmp.Or(oneLine(why), "(nothing on stderr)"))
			}
			if commits, err = parseBatch(shas, []byte(objects)); err != nil {
				return refuse(2, "%v; run: git --version", err)
			}
		}
		if n := strings.TrimSpace(count); n != strconv.Itoa(len(commits)) {
			return refuse(2, "read %d commits but git rev-list --count says %s; run: git --version", len(commits), n)
		}
	}
	refused := 0
	for _, c := range commits {
		if c.malformed != "" {
			fmt.Fprintf(stderr, "nova-fleet commit-guard: %s; the guard reads only a well-formed UTF-8 commit, so it refuses this one\n", c.malformed)
			refused++
		} else if m := r.judge(c); m != "" {
			c.coauthorOnly = !r.people[strings.ToLower(c.authorMail)] && !r.people[strings.ToLower(c.committerMail)]
			fmt.Fprintln(stderr, c.refusal(m))
			refused++
		}
	}
	if refused > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "COMMIT-GUARD OK commits=%d\n", len(commits))
	return 0
}

// shellJoin is argv as one pasteable shell line: a word of plain characters as it is, any other single-quoted.
func shellJoin(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.Trim(a, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:@^~+,") == "" {
			words[i] = a
		} else {
			words[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}
