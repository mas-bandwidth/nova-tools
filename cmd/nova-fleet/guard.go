package main

import (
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
another identity. A marked commit that adds, changes or removes a .mailmap (any depth, any case)
is refused whoever made it: a .mailmap can show one address's commits as another's; so is a
marked commit whose tree holds a .mailmap that is not a regular file (a symlink, submodule or
directory). Markers
compare as addresses do: every space gone, lower case, a line folded onto the one before it (a
line beginning with a space, tab or CR, as git's trailer parser folds) joined. Each commit is read as its raw object (git cat-file), never through git log's
re-encoding, and one whose headers do not parse, or whose encoding is not UTF-8, is refused.
The commits are git rev-list <revision>... in --repo
(default the current directory), such as origin/main..HEAD; with --pre-push, those a push sends:
stdin is the pre-push hook's "<local ref> <local sha> <remote ref> <remote sha>" lines, less what
the remote itself says it has: each old sha, and git ls-remote of the hook's URL (never the
login's refs/remotes, which it can write). The push-guard play installs
the hook (nova-fleet help push-guard).

--rules FILE (default ~/.config/nova-fleet/commit-guard, which push-guard writes), one rule a line,
# a comment; a person line, and a marker or trailer line unless ai-only or seat; each compares
without case or spaces:
  person <address>   a guarded person's commit address
  marker <text>      a message line holding <text> marks the commit (Co-Authored-By: Claude)
  trailer <key>      a message line beginning <key>: marks the commit (By, Model, Harness)
  ai-only            a login only AIs use: a guarded address is refused with no marker needed,
                     and so is any commit that changes a .mailmap
  seat <address>     the seat's own address: an author or committer under any other is refused
                     (implies ai-only; a seat may not be a guarded person)

Each refused commit is one line on stderr, then exit 1, such as:
  nova-fleet commit-guard: commit <sha> (author <name> <address>, committer <name> <address>) carries the AI marker "<line>" under a guarded address; amend it as the seat's own identity (git config user.email <the seat's address>), run: git rebase --exec 'git commit --amend --no-edit --reset-author' <sha>~1
(the ai-only and seat rules, and a .mailmap change, each name their rule in the line)
(--root for a root commit; it resets every later commit's author too; the commit at HEAD alone:
git commit --amend --no-edit --reset-author).
Otherwise COMMIT-GUARD OK commits=<n>. Exit: 0 every commit passes; 1 a commit is refused; 2 could
not run (rules missing or malformed, a bad argument, git failed).
`

// refusal is the stderr line for a commit g refuses: who made it, the rule, and how to rewrite it.
func (c guardCommit) refusal(g guardRuling) string {
	base := c.sha + "~1"
	if c.parents == "" {
		base = "--root"
	}
	who := fmt.Sprintf("nova-fleet commit-guard: commit %s (author %s <%s>, committer %s <%s>)", c.sha, c.authorName, c.authorMail, c.committerName, c.committerMail)
	amend := "amend it as the seat's own identity (git config user.email <the seat's address>), run: git rebase --exec 'git commit --amend --no-edit --reset-author' " + base
	drop := "drop the trailer: git rebase --exec 'git commit --amend' " + base + ", or git commit --amend for the commit at HEAD"
	switch {
	case g.rule == "seat":
		return fmt.Sprintf("%s is not under the seat's own address: <%s> is not a seat line of the rules (seat rule); %s", who, g.mail, amend)
	case g.rule == "mailmap" && g.marker != "":
		return fmt.Sprintf("%s carries the AI marker %q and adds, changes or removes a .mailmap, which can show one address's commits as another's (mailmap rule); leave the .mailmap to a person: take its change out of the commit", who, g.marker)
	case g.rule == "mailmap-kind" && g.marker != "":
		return fmt.Sprintf("%s carries the AI marker %q and its tree holds a .mailmap that is not a regular file (a symlink, submodule or directory), whose target can change the mailmap unseen (mailmap-kind rule); make it a regular file, or leave it to a person", who, g.marker)
	case g.rule == "mailmap-kind":
		return fmt.Sprintf("%s has a .mailmap in its tree that is not a regular file (a symlink, submodule or directory), which no commit on an ai-only login may (mailmap-kind rule); make it a regular file, or leave it to a person", who)
	case g.rule == "mailmap":
		return fmt.Sprintf("%s adds, changes or removes a .mailmap, which no commit on an ai-only login may (mailmap rule); leave the .mailmap to a person: take its change out of the commit", who)
	case g.rule == "ai-only" && g.trailer:
		return fmt.Sprintf("%s has a Co-authored-by, Signed-off-by or on-behalf-of trailer naming a guarded address, which no commit on an ai-only login may, marked or not (ai-only rule); %s", who, drop)
	case g.rule == "ai-only":
		return fmt.Sprintf("%s is under a guarded address, which no commit on an ai-only login may be, marked or not (ai-only rule); %s", who, amend)
	case g.trailer:
		return fmt.Sprintf("%s carries the AI marker %q and a Co-authored-by, Signed-off-by or on-behalf-of trailer naming a guarded address; %s", who, g.marker, drop)
	}
	return fmt.Sprintf("%s carries the AI marker %q under a guarded address; %s", who, g.marker, amend)
}

// objectName is a full SHA-1 or SHA-256 object name, as git rev-list prints one.
var objectName = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

const zeroSHA = "0000000000000000000000000000000000000000"

// prePushRevs reads the pre-push hook's stdin: the tips the push sends and the objects the remote said each ref it
// updates holds (its old shas). A deletion pushes nothing.
func prePushRevs(lines string) (tips, old []string, err error) {
	for line := range strings.SplitSeq(lines, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 {
			return nil, nil, fmt.Errorf("pre-push line %q has %d fields, want 4", line, len(f))
		}
		if strings.Trim(f[1], "0") == "" {
			continue
		}
		tips = append(tips, f[1])
		if strings.Trim(f[3], "0") != "" {
			old = append(old, f[3])
		}
	}
	return tips, old, nil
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
	var rules, repo, remote, revIn string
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
				prePush, remote = true, args[i]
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
	at := []string{"--no-replace-objects"}
	if repo != "" {
		at = append(at, "-C", repo)
	}
	if prePush {
		// What the push sends: each tip, less what the remote itself says it has (the hook's old shas, and git
		// ls-remote of the URL it pushes to), never the login's own refs/remotes, which it can write (update-ref) and
		// which a fetch from a sibling clone fills with commits no remote has.
		in, err := io.ReadAll(stdin)
		if err != nil {
			return refuse(2, "reading the pre-push lines from stdin: %v; run: nova-fleet commit-guard -h", err)
		}
		tips, old, err := prePushRevs(string(in))
		if err != nil {
			return refuse(2, "%v; run: nova-fleet commit-guard -h", err)
		}
		target := remote
		if len(revs) == 1 {
			target = revs[0] // the hook's URL
		}
		revs = nil
		if len(tips) > 0 {
			out, why, code := git(slices.Concat(at, []string{"ls-remote", "--", target}), "")
			if code != 0 {
				return refuse(2, "git ls-remote exit %d: %s; the guard asks the remote what it has before a push, run: git ls-remote %s", code, cmp.Or(oneLine(why), "(nothing on stderr)"), shellJoin([]string{target}))
			}
			have, err := remoteHas(out)
			if err != nil {
				return refuse(2, "%v; run: git ls-remote %s", err, shellJoin([]string{target}))
			}
			var b strings.Builder
			for _, sha := range append(old, have...) {
				b.WriteString("^" + sha + "\n")
			}
			revs, revIn = append([]string{"--ignore-missing", "--stdin"}, tips...), b.String()
		}
	}
	checked, refused := 0, 0
	if len(revs) > 0 {
		// The commits come from plain rev-list and are read as raw objects: no git formatting, so no re-encoding of
		// an encoding header's charset, sits between the object and the rule.
		gitOut := func(verb []string, in string) (string, bool) {
			out, why, code := git(slices.Concat(at, verb, revs), in+revIn)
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
		// The commits of the range that change a .mailmap against any parent (mailmapPathspec).
		mailmaps, why, code := git(slices.Concat(at, []string{"rev-list", "--full-history"}, revs, []string{"--", mailmapPathspec}), revIn)
		if code != 0 {
			return refuse(2, "git rev-list --full-history exit %d: %s; run: %s", code, cmp.Or(oneLine(why), "(nothing on stderr)"), shellJoin(slices.Concat([]string{"git"}, at, []string{"log", "--oneline", "--full-history"}, revs, []string{"--", mailmapPathspec})))
		}
		mailmap := map[string]bool{}
		for _, sha := range strings.Fields(mailmaps) {
			mailmap[sha] = true
		}
		shas := strings.Fields(list)
		for _, sha := range shas {
			if !objectName.MatchString(sha) {
				return refuse(2, "git rev-list printed %q, not an object name; run: git --version", sha)
			}
		}
		judge := func(c guardCommit) {
			if g := r.judge(c); g.refused() {
				fmt.Fprintln(stderr, c.refusal(g))
				refused++
			}
		}
		var pending []guardCommit // commits whose tree the rules need (needsTree), judged once git has read the trees
		if len(shas) > 0 {
			objects, why, code := git(slices.Concat(at, []string{"cat-file", "--batch"}), strings.Join(shas, "\n")+"\n")
			if code != 0 {
				return refuse(2, "git cat-file exit %d: %s; run: git --version", code, cmp.Or(oneLine(why), "(nothing on stderr)"))
			}
			if checked, err = readBatch(strings.NewReader(objects), shas, func(c guardCommit, perr error) error {
				if perr != nil {
					fmt.Fprintf(stderr, "nova-fleet commit-guard: %v; the guard reads only a well-formed UTF-8 commit, so it refuses this one\n", perr)
					refused++
				} else if c.mailmap = mailmap[c.sha]; r.needsTree(c) {
					pending = append(pending, c)
				} else {
					judge(c)
				}
				return nil
			}); err != nil {
				return refuse(2, "%v; run: git --version", err)
			}
		}
		if n := strings.TrimSpace(count); n != strconv.Itoa(checked) {
			return refuse(2, "read %d commits but git rev-list --count says %s; run: git --version", checked, n)
		}
		if len(pending) > 0 {
			if err := settleTrees(pending, func(args []string, in string) (string, error) {
				out, why, code := git(slices.Concat(at, args), in)
				if code != 0 {
					return "", fmt.Errorf("git %s exit %d: %s", args[0], code, cmp.Or(oneLine(why), "(nothing on stderr)"))
				}
				return out, nil
			}); err != nil {
				return refuse(2, "%v; run: git --version", err)
			}
			for _, c := range pending {
				judge(c)
			}
		}
	}
	if refused > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "COMMIT-GUARD OK commits=%d\n", checked)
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
