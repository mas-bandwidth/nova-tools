package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// auth says which credential a git command may use. nil leaves the operator's git configuration
// alone (the gate, reached as the operator); a non-nil auth clears every configured credential
// helper and, when token is set, adds one that reads the token from the environment, so the
// token is never on a command line, in a file or in a URL.
type auth struct{ token string }

// tokenVar is the environment variable the credential helper reads; only the git child has it.
const tokenVar = "NOVA_RELEASE_GIT_TOKEN"

// credentialHelper answers git's "get" with the token from tokenVar and ignores "store" and
// "erase", so nothing is kept anywhere.
const credentialHelper = `!f() { test "$1" = get || return 0; echo username=x-access-token; echo "password=$` + tokenVar + `"; }; f`

// gitOps reaches remotes and makes scratch repositories; execGit runs git, tests use a fake.
type gitOps interface {
	// lsRemote returns a remote's branches and tags, unpeeled: ref -> sha.
	lsRemote(url string, a *auth) (map[string]string, error)
	// scratch makes an empty bare repository to fetch into; close removes it.
	scratch() (scratchRepo, error)
}

// scratchRepo is a disposable bare repository holding what a run fetched.
type scratchRepo interface {
	fetch(url string, a *auth, refspecs ...string) error
	push(url string, a *auth, atomic bool, refspecs ...string) error
	// resolve returns the object a revision names, or "" when there is none.
	resolve(rev string) (string, error)
	// objectType returns "commit", "tag", ... or "" when the object is not here.
	objectType(rev string) (string, error)
	isAncestor(ancestor, descendant string) (bool, error)
	// files lists the files under dirs in a commit's tree.
	files(commit string, dirs ...string) ([]string, error)
	// read returns a file of a commit's tree; false when it has none.
	read(commit, path string) ([]byte, bool, error)
	// added returns every line added by each commit in base..commit.
	added(base, commit string) ([]addedLine, error)
	// touches reports whether a commit in base..commit changes a path under dir.
	touches(base, commit, dir string) (bool, error)
	close() error
}

// addedLine is one line a commit added, with its line number in that commit's file.
type addedLine struct {
	commit, file string
	line         int
	text         string
}

// execGit runs the git on PATH, in the environment env (the process's own when nil).
type execGit struct{ env []string }

func (g execGit) environ() []string {
	if g.env == nil {
		return os.Environ()
	}
	return g.env
}

// gitArgs is a git command line: credential configuration first when a is set.
func gitArgs(a *auth, args ...string) []string {
	pre := []string{"-c", "core.quotePath=false"}
	if a != nil {
		pre = append(pre, "-c", "credential.helper=")
		if a.token != "" {
			pre = append(pre, "-c", "credential.helper="+credentialHelper)
		}
	}
	return append(pre, args...)
}

// gitEnv is the git child's environment: the caller's, without a token variable it may hold,
// no terminal prompt, C messages, and the token in tokenVar when a carries one.
func gitEnv(base []string, a *auth) []string {
	var out []string
	for _, kv := range base {
		if !strings.HasPrefix(kv, tokenVar+"=") && !strings.HasPrefix(kv, "GIT_DIR=") && !strings.HasPrefix(kv, "GIT_WORK_TREE=") {
			out = append(out, kv)
		}
	}
	out = append(out, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if a != nil && a.token != "" {
		out = append(out, tokenVar+"="+a.token)
	}
	return out
}

// gitError is a failed git command: its words (never the environment) and its last stderr line.
type gitError struct {
	args []string
	msg  string
	code int
}

func (e *gitError) Error() string {
	return fmt.Sprintf("git %s: %s", strings.Join(e.args, " "), e.msg)
}

func (g execGit) run(dir string, a *auth, args ...string) ([]byte, error) {
	cmd := exec.Command("git", gitArgs(a, args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnv(g.environ(), a)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		ge := &gitError{args: args, msg: lastLine(se.String()), code: -1}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ge.code = ee.ExitCode()
		}
		if ge.msg == "" {
			ge.msg = err.Error()
		}
		return so.Bytes(), ge
	}
	return so.Bytes(), nil
}

// lastLine is the last non-empty line of s, trimmed.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func (g execGit) lsRemote(url string, a *auth) (map[string]string, error) {
	out, err := g.run("", a, "ls-remote", "--refs", url, "refs/heads/*", "refs/tags/*")
	if err != nil {
		return nil, err
	}
	return parseLsRemote(out)
}

// parseLsRemote reads "<sha>\t<ref>" lines.
func parseLsRemote(out []byte) (map[string]string, error) {
	refs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l == "" {
			continue
		}
		sha, ref, ok := strings.Cut(l, "\t")
		if !ok || !shaHex.MatchString(sha) || !strings.HasPrefix(ref, "refs/") {
			return nil, fmt.Errorf("git ls-remote printed %q, not <sha><TAB><ref>", l)
		}
		refs[ref] = sha
	}
	return refs, nil
}

type execScratch struct {
	g   execGit
	dir string
}

func (g execGit) scratch() (scratchRepo, error) {
	dir, err := os.MkdirTemp("", "nova-release-")
	if err != nil {
		return nil, err
	}
	if _, err := g.run(dir, nil, "init", "-q", "--bare"); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return execScratch{g, dir}, nil
}

func (s execScratch) close() error { return os.RemoveAll(s.dir) }

func (s execScratch) fetch(url string, a *auth, refspecs ...string) error {
	_, err := s.g.run(s.dir, a, append([]string{"fetch", "-q", "--no-tags", "--no-write-fetch-head", url}, refspecs...)...)
	return err
}

func (s execScratch) push(url string, a *auth, atomic bool, refspecs ...string) error {
	args := []string{"push", "-q", "--porcelain"}
	if atomic {
		args = append(args, "--atomic")
	}
	_, err := s.g.run(s.dir, a, append(append(args, url), refspecs...)...)
	return err
}

func (s execScratch) resolve(rev string) (string, error) {
	out, err := s.g.run(s.dir, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", rev)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return "", nil
	}
	return strings.TrimSpace(string(out)), err
}

func (s execScratch) objectType(rev string) (string, error) {
	// A full sha resolves to itself whether or not the object is here; peeling it needs the object.
	sha, err := s.resolve(rev + "^{object}")
	if err != nil || sha == "" {
		return "", err
	}
	out, err := s.g.run(s.dir, nil, "cat-file", "-t", sha)
	return strings.TrimSpace(string(out)), err
}

func (s execScratch) isAncestor(ancestor, descendant string) (bool, error) {
	_, err := s.g.run(s.dir, nil, "merge-base", "--is-ancestor", ancestor, descendant)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return false, nil
	}
	return err == nil, err
}

func (s execScratch) files(commit string, dirs ...string) ([]string, error) {
	out, err := s.g.run(s.dir, nil, append([]string{"ls-tree", "-r", "--name-only", "-z", commit, "--"}, dirs...)...)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

func (s execScratch) read(commit, path string) ([]byte, bool, error) {
	files, err := s.files(commit, path)
	if err != nil || len(files) != 1 || files[0] != path {
		return nil, false, err
	}
	out, err := s.g.run(s.dir, nil, "cat-file", "blob", commit+":"+path)
	return out, err == nil, err
}

func (s execScratch) added(base, commit string) ([]addedLine, error) {
	out, err := s.g.run(s.dir, nil, "log", "--no-color", "--no-ext-diff", "--no-renames", "--no-textconv", "-p",
		"--unified=0", "--diff-merges=dense-combined", "--format=%x01%H", base+".."+commit)
	if err != nil {
		return nil, err
	}
	return parsePatch(out), nil
}

func (s execScratch) touches(base, commit, dir string) (bool, error) {
	out, err := s.g.run(s.dir, nil, "log", "--format=%H", base+".."+commit, "--", dir)
	return strings.TrimSpace(string(out)) != "", err
}

// parsePatch reads git log -p output, each commit introduced by "\x01<sha>", and returns the
// lines each commit added. A merge's dense combined diff counts a line as added when it is in
// the result and some column says added; binary files have no lines.
func parsePatch(out []byte) []addedLine {
	var lines []addedLine
	commit, file, cols, next, header := "", "", 1, 0, false
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "\x01"):
			commit, file, header = l[1:], "", false
		case strings.HasPrefix(l, "diff --git ") || strings.HasPrefix(l, "diff --cc ") || strings.HasPrefix(l, "diff --combined "):
			file, header = "", true
		case header && strings.HasPrefix(l, "+++ "):
			file = patchPath(l[4:])
		case strings.HasPrefix(l, "@@"):
			header = false
			at := len(l) - len(strings.TrimLeft(l, "@"))
			cols, next = at-1, 0
			for _, f := range strings.Fields(l)[1:] {
				if strings.HasPrefix(f, "+") {
					n, _, _ := strings.Cut(f[1:], ",")
					next, _ = strconv.Atoi(n) // ignored: a header git wrote; 0 numbers lines from 0
					break
				}
			}
		case header || file == "" || len(l) < cols || strings.HasPrefix(l, `\`):
		default:
			prefix := l[:cols]
			if strings.Contains(prefix, "-") {
				continue // a line of a parent that is not in the result
			}
			if strings.Contains(prefix, "+") {
				lines = append(lines, addedLine{commit: commit, file: file, line: next, text: l[cols:]})
			}
			next++
		}
	}
	return lines
}

// patchPath is the path of a "+++ " header: "b/<path>", quoted when git quotes it, or "" for
// /dev/null.
func patchPath(p string) string {
	if strings.HasPrefix(p, `"`) {
		if u, err := strconv.Unquote(p); err == nil {
			p = u
		}
	}
	if p == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(p, "b/")
}
