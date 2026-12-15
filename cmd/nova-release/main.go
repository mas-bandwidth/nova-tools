// Command nova-release is the one way a release reaches a GitHub repository whose home is a private
// git gate: publish pushes main fast-forward and an annotated tag after checking them, baseline and
// watch hold GitHub's refs to a ledger of what was pushed, intake brings an outside pull request
// into the gate unchanged, and app-create makes the GitHub App whose key publish uses.
package main

import (
	"cmp"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const intro = `nova-release: GitHub gets point releases from a private git gate, and nothing else.
publish pushes main fast-forward and an annotated tag once every check holds, and
records each ref it wrote in a ledger; watch mails when GitHub holds a ref the
ledger did not write; intake brings an outside pull request into the gate unchanged.
`

const longHelp = "Long help for one verb: nova-release help <verb>. The full guide: cmd/nova-release/README.md.\n"

const exits = "Exit 0 done, 1 a check refused or found something, 2 could not run. Every refusal ends with what to run next.\n"

// verbs is the help: each verb's synopsis after "nova-release ", then its notes.
var verbs = []struct{ name, synopsis, notes string }{
	{"publish", `publish <owner>/<repo> <tag> --gate <url> --ledger <file>
                     (--token-env <NAME> | --app-id <id> --app-key-env <NAME>)
                     [--forgejo <url> --forgejo-token-env <NAME>] [--notes <file>] [--intake-ledger <file>]
                     [--prerelease] [--release-by-workflow] [--wait <duration>] [--dry-run] [--github <base>]`, `
      Refuses, and writes nothing, unless every check holds: <tag> is an annotated tag on the
      gate whose commit is on the gate's main; when the tag's tree has a file under
      .forgejo/workflows/ or .github/workflows/, Forgejo's combined status for the commit is
      success with at least one status (--forgejo and --forgejo-token-env); GitHub's main is an
      ancestor of the commit (fast-forward only; an empty GitHub repository is refused); no
      line added in GitHub's main..commit matches a secret pattern; and release notes exist
      (--notes, else docs/releases/<tag>.md in the tree, else the "## <tag>" section of
      CHANGELOG.md). With --intake-ledger, every pull request brought in by intake whose head
      is in that range is credited in the notes (@login and #<pr>).
      Then it pushes <commit>:refs/heads/main and refs/tags/<tag> with --atomic and never a
      force, checks GitHub holds them, appends one ledger line per ref written, creates the
      release (or, with --release-by-workflow, waits up to --wait, default 15m, for the
      repository's own tag workflow to make it) and comments the release link on each
      credited pull request. A run after a partial one finishes what is missing and does
      not push again. The token reaches git only through a credential helper reading it
      from the environment. --app-id and --app-key-env mint a token for that one
      repository from a GitHub App key (PEM). --dry-run runs every check and writes nothing.`},
	{"baseline", "baseline <owner>/<repo> --ledger <file> [--token-env <NAME>] [--github <base>]", `
      Appends one ledger line (source baseline) for each of GitHub's refs/heads/* and
      refs/tags/* the ledger does not already hold at that sha: run once when the
      repository's home moves to the gate, so watch knows what GitHub held then.`},
	{"watch", `watch --ledger <file> --state <file> [--switched <owner>/<repo>]... [--mirrored <owner>/<repo>=<gate-url>]...
                     [--to <addr>... --from <addr> --smtp <host:port> [--smtp-user <addr> --smtp-password-env <NAME>]]
                     [--token-env <NAME>] [--github <base>]`, `
      A switched repository drifts when GitHub holds a branch or tag whose sha is not the
      ledger's newest for that ref, or none the ledger wrote, or lacks a ref the ledger
      wrote (refs/pull/* are not read). A mirrored repository is stuck when one of GitHub's
      branches or tags differs from the gate's, at the same GitHub sha, in two runs in a row
      (refs only the gate holds are ignored). Each finding prints one line and, with --to,
      is mailed once, one message per recipient, over SMTP with STARTTLS required; the
      state file remembers what was mailed, and a finding that clears and comes back is
      mailed again. The password is read only from --smtp-password-env. It never writes
      to GitHub. Exit 1 when it finds something.`},
	{"intake", `intake <owner>/<repo> <pr> --gate <url> --forgejo <url> --forgejo-token-env <NAME> --intake-ledger <file>
                     [--token-env <NAME>] [--wait <duration>] [--github <base>]`, `
      Fetches refs/pull/<pr>/head from GitHub (read only) and pushes that commit unchanged to
      the gate as refs/heads/intake/gh-<pr>, never forced: a branch there at another sha is
      refused. Then it opens a Forgejo pull request from it into main, linking the GitHub one
      and saying it lands by a merge commit only, so the contributor's commits keep their
      SHAs and GitHub marks the pull request merged at the next release push. Forgejo sees the
      branch once its sync has carried the push; the request is retried for up to --wait
      (default 10m). One line in the intake ledger records it.`},
	{"app-create", `app-create --org <org> --name <app-name> --listen 127.0.0.1:<port> [--admin] [--permission <name>=<level>]...
                     [--url <homepage>] [--wait <duration>] [--github <base>]`, `
      The GitHub App manifest flow: serves a page on --listen that sends a private app's
      manifest (no webhook) to the organization's new-app form; an owner of the organization
      opens it and confirms once. The code GitHub redirects back with is exchanged for the
      app, which prints "APP id=<id> slug=<slug> install=<url>" on stderr and writes its
      private key (PEM) to stdout, which must not be a terminal: pipe it into a secret
      store. The client and webhook secrets are discarded. Permissions: contents write,
      metadata read, issues write and workflows write (publish pushes workflow files), or
      with --admin administration write and metadata read; --permission adds or changes
      one (read, write or none). --wait (default 30m) bounds the wait for the owner.`},
}

const verbList = "publish, baseline, watch, intake, app-create and help"

// help prints the banner, or one verb's help; false when there is no such verb.
func help(w io.Writer, verb string) bool {
	if verb == "" {
		fmt.Fprint(w, intro)
		for _, v := range verbs {
			fmt.Fprintf(w, "  nova-release %s\n", strings.Join(strings.Fields(v.synopsis), " "))
		}
		fmt.Fprint(w, "  nova-release help [<verb>]\n", longHelp, "\n", exits)
		return true
	}
	for _, v := range verbs {
		if v.name == verb {
			fmt.Fprintf(w, "%s\n  nova-release %s%s\n\n%s", intro, v.synopsis, v.notes, exits)
			return true
		}
	}
	return false
}

// env is everything a verb reaches outside its arguments. Tests replace each seam.
type env struct {
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	getenv   func(string) string
	now      func() time.Time
	sleep    func(time.Duration)
	http     *http.Client
	git      gitOps
	mail     mailer
	terminal func() bool // stdout is a terminal
	listen   func(addr string) (net.Listener, error)
	random   io.Reader
	// Test-only hooks binding the code to tla/: nil in the tool.
	tracePublish func(publishStep)
	traceWatch   func(watchStep)
}

// publishStep is one ledger decision of publish: at "plan", GitHub's refs as read, the newest
// line per ref, the refs it pushes and the pending lines it writes; at "confirm", GitHub's refs
// after the push and the lines that confirm them.
type publishStep struct {
	stage   string
	targets []target
	github  map[string]string
	newest  map[string]ledgerLine
	wrote   []ledgerLine
	push    []target
}

// watchStep is one watch run's mirror and mail decisions, by finding key and recipient.
type watchStep struct {
	differBefore, differNow, stuck []string // "<repo> <ref> <github sha>"
	current, recipients            []string
	mailedBefore, tried, sent      []string // "<key>\t<recipient>"
	mailedAfter                    []string
}

func main() {
	e := &env{
		stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv,
		now: time.Now, sleep: time.Sleep, http: &http.Client{Timeout: 60 * time.Second},
		git: execGit{}, mail: smtpSend, terminal: stdoutIsTerminal, random: rand.Reader,
		listen: func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) },
	}
	os.Exit(run(os.Args[1:], e))
}

func stdoutIsTerminal() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func run(args []string, e *env) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		help(e.stdout, "")
		return 0
	}
	rest := args[1:]
	switch args[0] {
	case "publish":
		return runPublish(e, rest)
	case "baseline":
		return runBaseline(e, rest)
	case "watch":
		return runWatch(e, rest)
	case "intake":
		return runIntake(e, rest)
	case "app-create":
		return runAppCreate(e, rest)
	case "help":
		fs := flags()
		if code := parse(fs, "help", rest, e.stdout, e.stderr); code >= 0 {
			return code
		}
		verb := strings.Join(fs.Args(), " ")
		if verb == "help" {
			verb = ""
		}
		if !help(e.stdout, verb) {
			return refused(e.stderr, "help", "no verb "+verb+"; the verbs are "+verbList, "nova-release help")
		}
		return 0
	}
	say(e.stderr, "nova-release", "unknown verb "+args[0]+"; the verbs are "+verbList, "nova-release help")
	return 2
}

// say prints "<head>: <why>; run: <remedy>", one line.
func say(w io.Writer, head, why, remedy string) {
	fmt.Fprintf(w, "%s: %s; run: %s\n", head, esc(why), esc(remedy))
}

// refused prints "nova-release <verb>: <why>; run: <remedy>" and returns exit 2: the invocation
// or the setup is wrong. The remedy defaults to the verb's help.
func refused(w io.Writer, verb, why, remedy string) int {
	say(w, "nova-release "+verb, why, cmp.Or(remedy, "nova-release "+verb+" -h"))
	return 2
}

// declined prints the same line and returns exit 1: the tool ran and a check refused.
func declined(w io.Writer, verb, why, remedy string) int {
	say(w, "nova-release "+verb, why, remedy)
	return 1
}

// esc renders s on one line: control characters and bytes that are not UTF-8 are written \xNN.
func esc(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
		i += n
	}
	return b.String()
}

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// flags is a flag set that prints nothing: parse turns its errors into refusals.
func flags() *flag.FlagSet {
	fs := flag.NewFlagSet("nova-release", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	return fs
}

var (
	undefined = regexp.MustCompile(`^flag provided but not defined: -+(.*)$`)
	noValue   = regexp.MustCompile(`^flag needs an argument: -+(.*)$`)
	badValue  = regexp.MustCompile(`^invalid (?:boolean )?value (".*") for (?:flag )?-+([^:]*):`)
)

// parse parses args for the verb: flags and positionals in any order (fs.Args holds the
// positionals). It returns -1 to go on, or the exit code to return: 0 after printing the verb's
// help for -h or --help, 2 after a refusal.
func parse(fs *flag.FlagSet, verb string, args []string, stdout, stderr io.Writer) int {
	pos, err := []string(nil), error(nil)
	for len(args) > 0 && err == nil {
		if args[0] == "-" || !strings.HasPrefix(args[0], "-") {
			pos, args = append(pos, args[0]), args[1:]
			continue
		}
		err = fs.Parse(args)
		if rest := fs.Args(); err == nil && len(rest) < len(args) && args[len(args)-len(rest)-1] == "--" {
			pos = append(pos, rest...)
			break
		}
		args = fs.Args()
	}
	if errors.Is(err, flag.ErrHelp) {
		help(stdout, verb)
		return 0
	}
	if err == nil {
		err = fs.Parse(append([]string{"--"}, pos...))
	}
	if err == nil {
		return -1
	}
	why := err.Error()
	if m := undefined.FindStringSubmatch(why); m != nil {
		why = "unknown flag --" + m[1] + " for " + verb
	} else if m := noValue.FindStringSubmatch(why); m != nil {
		why = "--" + m[1] + " needs a value"
	} else if m := badValue.FindStringSubmatch(why); m != nil {
		why = "--" + m[2] + " does not take " + m[1]
		if f := fs.Lookup(m[2]); f != nil {
			why += ": it wants " + f.Usage
		}
	}
	return refused(stderr, verb, why, "")
}

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	tagName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+/-]*$`)
	prNumber = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	shaHex   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// validRepo reports whether s is <owner>/<repo> with neither part a dot path.
func validRepo(s string) bool {
	if !repoName.MatchString(s) {
		return false
	}
	owner, name, _ := strings.Cut(s, "/")
	return owner != "." && owner != ".." && name != "." && name != ".."
}

// validTag reports whether s is a tag name git accepts and this tool can put in a refspec.
func validTag(s string) bool {
	return tagName.MatchString(s) && !strings.Contains(s, "..") && !strings.Contains(s, "//") &&
		!strings.HasSuffix(s, "/") && !strings.HasSuffix(s, ".lock") && !strings.Contains(s, "@{")
}

// githubAPI is the REST base for a GitHub web base: api.github.com for github.com, else the
// GitHub Enterprise path.
func githubAPI(base string) string {
	base = strings.TrimSuffix(base, "/")
	if base == "https://github.com" {
		return "https://api.github.com"
	}
	return base + "/api/v3"
}

// githubGit is the git URL of a repository under a GitHub web base.
func githubGit(base, repo string) string {
	return strings.TrimSuffix(base, "/") + "/" + repo + ".git"
}

// secretFrom reads a secret from the environment variable a flag names; the value is never printed.
func secretFrom(e *env, flagName, name string) (string, error) {
	if !envName.MatchString(name) {
		return "", fmt.Errorf("%s %q is not an environment variable name", flagName, name)
	}
	v := e.getenv(name)
	if v == "" {
		return "", fmt.Errorf("%s names %s, which is not set or empty", flagName, name)
	}
	return v, nil
}

// waitFlag parses a --wait value: a Go duration, positive.
func waitFlag(s string) (time.Duration, bool) {
	d, err := time.ParseDuration(s)
	return d, err == nil && d > 0
}

// quote shell-quotes s for a remedy line when it holds anything but safe characters.
func quote(s string) string {
	if s != "" && regexp.MustCompile(`^[A-Za-z0-9_./:=@+,-]+$`).MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// short is the first 12 characters of a sha, for messages; the full sha is in the ledger.
func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return cmp.Or(sha, "-")
}
