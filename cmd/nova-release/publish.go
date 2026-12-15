package main

import (
	"crypto/rsa"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

type publishOpts struct {
	repo, tag, gate, ledger, intake, notes, github string
	forgejo, forgejoTokenEnv                       string
	tokenEnv, appID, appKeyEnv                     string
	prerelease, byWorkflow, dryRun                 bool
	wait                                           time.Duration
	rerun                                          string // this command line, to finish a run that stopped part way
}

// pollEvery is how often a wait asks again (a guess: GitHub and Forgejo answer in seconds, and
// a workflow or a sync takes a minute or more).
const pollEvery = 15 * time.Second

// commandLine is "nova-release <verb> <args...>", shell-quoted: a remedy that repeats the run.
// Arguments name environment variables, never their values.
func commandLine(verb string, args []string) string {
	words := []string{"nova-release", verb}
	for _, a := range args {
		words = append(words, quote(a))
	}
	return strings.Join(words, " ")
}

func runPublish(e *env, args []string) int {
	const verb = "publish"
	o := publishOpts{rerun: commandLine(verb, args)}
	fs := flags()
	fs.StringVar(&o.gate, "gate", "", "the gate's git URL")
	fs.StringVar(&o.ledger, "ledger", "", "the ledger file")
	fs.StringVar(&o.intake, "intake-ledger", "", "the intake ledger file")
	fs.StringVar(&o.notes, "notes", "", "a release notes file")
	fs.StringVar(&o.forgejo, "forgejo", "", "Forgejo's base URL")
	fs.StringVar(&o.forgejoTokenEnv, "forgejo-token-env", "", "an environment variable name")
	fs.StringVar(&o.tokenEnv, "token-env", "", "an environment variable name")
	fs.StringVar(&o.appID, "app-id", "", "a GitHub App id")
	fs.StringVar(&o.appKeyEnv, "app-key-env", "", "an environment variable name")
	fs.StringVar(&o.github, "github", "https://github.com", "GitHub's base URL")
	fs.BoolVar(&o.prerelease, "prerelease", false, "true or false")
	fs.BoolVar(&o.byWorkflow, "release-by-workflow", false, "true or false")
	fs.BoolVar(&o.dryRun, "dry-run", false, "true or false")
	wait := fs.String("wait", "15m", "a duration such as 15m")
	if code := parse(fs, verb, args, e.stdout, e.stderr); code >= 0 {
		return code
	}
	pos := fs.Args()
	var missing []string
	if len(pos) < 1 {
		missing = append(missing, "<owner>/<repo>")
	}
	if len(pos) < 2 {
		missing = append(missing, "<tag>")
	}
	if o.gate == "" {
		missing = append(missing, "--gate")
	}
	if o.ledger == "" {
		missing = append(missing, "--ledger")
	}
	if o.tokenEnv == "" && o.appID == "" && o.appKeyEnv == "" {
		missing = append(missing, "a GitHub writer (--token-env, or --app-id with --app-key-env)")
	}
	if len(missing) > 0 {
		return refused(e.stderr, verb, "missing "+strings.Join(missing, ", "), "")
	}
	var ok bool
	o.wait, ok = waitFlag(*wait)
	switch {
	case len(pos) > 2:
		return refused(e.stderr, verb, "takes <owner>/<repo> <tag>; "+quote(pos[2])+" is one argument too many", "")
	case !validRepo(pos[0]):
		return refused(e.stderr, verb, quote(pos[0])+" is not <owner>/<repo>", "")
	case !validTag(pos[1]):
		return refused(e.stderr, verb, quote(pos[1])+" is not a tag name", "")
	case o.tokenEnv != "" && (o.appID != "" || o.appKeyEnv != ""):
		return refused(e.stderr, verb, "give --token-env, or --app-id with --app-key-env, not both", "")
	case o.tokenEnv == "" && (o.appID == "" || o.appKeyEnv == ""):
		return refused(e.stderr, verb, "--app-id and --app-key-env go together", "")
	case (o.forgejo == "") != (o.forgejoTokenEnv == ""):
		return refused(e.stderr, verb, "--forgejo and --forgejo-token-env go together", "")
	case !ok:
		return refused(e.stderr, verb, "--wait "+quote(*wait)+" is not a positive duration such as 15m", "")
	}
	o.repo, o.tag = pos[0], pos[1]
	return (&publisher{e: e, o: o}).run()
}

type publisher struct {
	e *env
	o publishOpts
}

// credit is a pull request brought in by intake whose head is in the release range.
type credit struct {
	pr    int
	login string
}

func (p *publisher) out(format string, a ...any) { fmt.Fprintf(p.e.stdout, format+"\n", a...) }

func (p *publisher) refuse(why, remedy string) int {
	return refused(p.e.stderr, "publish", why, remedy)
}

func (p *publisher) decline(why, remedy string) int {
	return declined(p.e.stderr, "publish", why, remedy)
}

func (p *publisher) run() int {
	e, o := p.e, p.o
	ledger, _, err := readLedger(o.ledger)
	if le, ok := err.(*ledgerError); ok {
		return p.refuse(le.Error(), le.remedy())
	} else if err != nil {
		return p.refuse("reading the ledger: "+err.Error(), "ls -l "+quote(o.ledger))
	}
	var intake []intakeLine
	if o.intake != "" {
		intake, err = readIntake(o.intake)
		if le, ok := err.(*ledgerError); ok {
			return p.refuse(le.Error(), le.remedy())
		} else if err != nil {
			return p.refuse("reading the intake ledger: "+err.Error(), "ls -l "+quote(o.intake))
		}
	}
	var notes []byte
	if o.notes != "" {
		if notes, err = os.ReadFile(o.notes); err != nil {
			return p.refuse("reading --notes: "+err.Error(), "ls -l "+quote(o.notes))
		}
	}
	var token, fjToken string
	var key *rsa.PrivateKey
	if o.tokenEnv != "" {
		token, err = secretFrom(e, "--token-env", o.tokenEnv)
	} else {
		var pemText string
		if pemText, err = secretFrom(e, "--app-key-env", o.appKeyEnv); err == nil {
			if key, err = parseKey(pemText); err != nil {
				err = fmt.Errorf("the GitHub App key in %s is not usable: %v", o.appKeyEnv, err)
			}
		}
	}
	if err == nil && o.forgejo != "" {
		fjToken, err = secretFrom(e, "--forgejo-token-env", o.forgejoTokenEnv)
	}
	if err != nil {
		return p.refuse(err.Error(), "")
	}

	// a. An annotated tag on the gate, on the gate's main.
	gateRefs, err := e.git.lsRemote(o.gate, nil)
	if err != nil {
		return p.refuse("reading the gate: "+err.Error(), "git ls-remote "+quote(o.gate))
	}
	if gateRefs["refs/heads/main"] == "" {
		return p.decline("the gate has no main", "git ls-remote "+quote(o.gate)+" refs/heads/main")
	}
	if gateRefs["refs/tags/"+o.tag] == "" {
		return p.decline("the gate has no tag "+o.tag, "git ls-remote --tags "+quote(o.gate))
	}
	repo, err := e.git.scratch()
	if err != nil {
		return p.refuse("making a scratch repository: "+err.Error(), "")
	}
	defer repo.close()
	if err := repo.fetch(o.gate, nil, "refs/heads/main:refs/gate/main", "refs/tags/"+o.tag+":refs/tags/"+o.tag); err != nil {
		return p.refuse("fetching from the gate: "+err.Error(), "git ls-remote "+quote(o.gate))
	}
	typ, err := repo.objectType("refs/tags/" + o.tag)
	if err != nil {
		return p.refuse("reading the tag: "+err.Error(), "")
	}
	tagObj, err1 := repo.resolve("refs/tags/" + o.tag)
	commit, err2 := repo.resolve("refs/tags/" + o.tag + "^{commit}")
	gateMain, err3 := repo.resolve("refs/gate/main")
	if err := firstErr(err1, err2, err3); err != nil || commit == "" || gateMain == "" {
		return p.refuse(fmt.Sprintf("resolving %s and main: %v", o.tag, err), "git ls-remote "+quote(o.gate))
	}
	if typ != "tag" {
		return p.decline(fmt.Sprintf("%s on the gate is a lightweight tag (it names commit %s); a release tag is annotated", o.tag, short(commit)),
			fmt.Sprintf("git tag --force --annotate --message %s %s %s, then push it to the gate", quote(o.tag), quote(o.tag), commit))
	}
	if on, err := repo.isAncestor(commit, gateMain); err != nil {
		return p.refuse("checking the tag is on main: "+err.Error(), "")
	} else if !on {
		return p.decline(fmt.Sprintf("%s (commit %s) is not on the gate's main (%s)", o.tag, short(commit), short(gateMain)),
			fmt.Sprintf("git merge-base --is-ancestor %s %s", commit, gateMain))
	}

	// b. CI, when the tree defines any.
	if code := p.checkCI(repo, commit, fjToken); code >= 0 {
		return code
	}

	// c. GitHub's main fast-forwards to the commit.
	readToken := token
	if key != nil {
		if readToken, err = installationToken(e, o.github, o.appID, key, o.repo, map[string]string{"contents": "read"}); err != nil {
			return p.refuse("minting a read token for "+o.repo+": "+err.Error(), "")
		}
	}
	ghURL := githubGit(o.github, o.repo)
	ghRefs, err := e.git.lsRemote(ghURL, &auth{readToken})
	if err != nil {
		return p.refuse("reading GitHub: "+err.Error(), "git ls-remote "+quote(ghURL))
	}
	if len(ghRefs) == 0 {
		return p.decline("GitHub's "+o.repo+" is empty; publish only fast-forwards a main GitHub already has", "git ls-remote "+quote(ghURL))
	}
	ghMain := ghRefs["refs/heads/main"]
	if ghMain == "" {
		return p.decline("GitHub's "+o.repo+" has no main; publish only fast-forwards a main GitHub already has", "git ls-remote "+quote(ghURL))
	}
	ghTag, tagThere := ghRefs["refs/tags/"+o.tag]
	if tagThere && ghTag != tagObj {
		return p.decline(fmt.Sprintf("GitHub holds %s at %s, not the gate's %s; a published tag is never moved", o.tag, short(ghTag), short(tagObj)),
			"git ls-remote "+quote(ghURL)+" refs/tags/"+o.tag)
	}
	if ghMain != commit {
		t, err := repo.objectType(ghMain)
		ff := false
		if err == nil && t == "commit" {
			ff, err = repo.isAncestor(ghMain, commit)
		}
		if err != nil {
			return p.refuse("checking the fast-forward: "+err.Error(), "")
		}
		if !ff {
			return p.decline(fmt.Sprintf("GitHub's main (%s) is not an ancestor of %s (%s): publish only fast-forwards and never forces", short(ghMain), o.tag, short(commit)),
				fmt.Sprintf("git fetch %s main && git log --oneline %s..FETCH_HEAD", quote(ghURL), commit))
		}
	}
	base, err := p.rangeBase(repo, ledger, ghMain, commit)
	if err != nil {
		return p.decline(err.Error(), "grep refs/heads/main "+quote(o.ledger))
	}

	// d. No secret in a line added in the range.
	if base != commit {
		lines, err := repo.added(base, commit)
		if err != nil {
			return p.refuse("reading the lines added in "+short(base)+".."+short(commit)+": "+err.Error(), "")
		}
		if found := scan(lines); len(found) > 0 {
			for _, f := range found {
				p.out("SECRET commit=%s file=%s line=%d pattern=%s", f.commit, quote(f.file), f.line, f.pattern)
			}
			return p.decline(fmt.Sprintf("the secret scan matched %d added lines in %s..%s (listed above, without their text); nothing was pushed", len(found), short(base), short(commit)),
				fmt.Sprintf("git show %s -- %s", found[0].commit, quote(found[0].file)))
		}
	}

	// e. Notes, crediting each pull request brought in.
	from := o.notes
	if notes == nil {
		if notes, from, err = p.treeNotes(repo, commit); err != nil {
			return p.refuse("reading the notes in the tree: "+err.Error(), "")
		}
		if notes == nil {
			return p.decline(fmt.Sprintf("no release notes for %s: no --notes, no docs/releases/%s.md in the tree and no \"## %s\" section in CHANGELOG.md", o.tag, o.tag, o.tag), "nova-release help publish")
		}
	}
	credits, err := p.credits(repo, intake, base, commit)
	if err != nil {
		return p.refuse("checking the intake ledger against the range: "+err.Error(), "")
	}
	var uncredited []string
	for _, c := range credits {
		if !mentions(string(notes), "@"+c.login) || !mentions(string(notes), fmt.Sprintf("#%d", c.pr)) {
			uncredited = append(uncredited, fmt.Sprintf("@%s #%d", c.login, c.pr))
		}
	}
	if len(uncredited) > 0 {
		return p.decline(fmt.Sprintf("the notes (%s) do not credit %s, brought in by intake and in this release; name each @login and #<pr>", from, strings.Join(uncredited, ", ")),
			"grep -n "+quote("@"+credits[0].login)+" "+quote(from))
	}
	p.out("NOTES from=%s credits=%d", quote(from), len(credits))

	var refspecs []string
	if ghMain != commit {
		refspecs = append(refspecs, commit+":refs/heads/main")
	}
	if !tagThere {
		refspecs = append(refspecs, "refs/tags/"+o.tag+":refs/tags/"+o.tag)
	}
	p.out("MAIN old=%s new=%s", ghMain, commit)
	if o.dryRun {
		p.out("DRY-RUN push=%s release=%s comments=%d", quote(cmpOr(strings.Join(refspecs, " "), "none")),
			map[bool]string{true: "by-workflow", false: "create"}[o.byWorkflow], len(credits))
		p.out("PUBLISH DRY-RUN OK repo=%s tag=%s sha=%s", o.repo, o.tag, commit)
		return 0
	}

	writeToken := token
	if key != nil {
		perms := map[string]string{"contents": "write"}
		if base != commit {
			if wf, err := repo.touches(base, commit, ".github/workflows"); err != nil {
				return p.refuse("reading which paths the range changes: "+err.Error(), "")
			} else if wf {
				perms["workflows"] = "write" // GitHub refuses a push that changes a workflow file without it
			}
		}
		if len(credits) > 0 {
			perms["issues"] = "write"
		}
		if writeToken, err = installationToken(e, o.github, o.appID, key, o.repo, perms); err != nil {
			return p.refuse("minting a write token for "+o.repo+": "+err.Error(), "")
		}
	}
	targets := []target{{"refs/heads/main", commit}, {"refs/tags/" + o.tag, tagObj}}
	var push []target
	for _, t := range targets {
		if ghRefs[t.ref] != t.sha {
			push = append(push, t)
		}
	}
	intent := intentLines(ledger, o.repo, o.tag, push, e.now())
	p.trace("plan", targets, ghRefs, ledger, intent, push)
	if err := appendLedger(o.ledger, intent); err != nil {
		return p.refuse("writing the ledger's pending lines: "+err.Error()+"; nothing was pushed", "ls -l "+quote(o.ledger))
	}
	ledger = append(ledger, intent...)
	p.out("LEDGER pending=%d file=%s", len(intent), quote(o.ledger))
	if len(refspecs) > 0 {
		if err := repo.push(ghURL, &auth{writeToken}, true, refspecs...); err != nil {
			return p.decline("GitHub refused the push: "+err.Error()+"; GitHub is unchanged, and the ledger's pending lines are reused by the next run", "git ls-remote "+quote(ghURL)+" refs/heads/main refs/tags/"+o.tag)
		}
		p.out("PUSHED %s", strings.Join(refspecs, " "))
	} else {
		p.out("PUSHED none: GitHub holds main at %s and %s already", short(commit), o.tag)
	}
	after, err := e.git.lsRemote(ghURL, &auth{writeToken})
	if err != nil {
		return p.refuse("reading GitHub after the push: "+err.Error()+"; run publish again to finish", o.rerun)
	}
	if after["refs/heads/main"] != commit || after["refs/tags/"+o.tag] != tagObj {
		return p.decline(fmt.Sprintf("after the push GitHub shows main %s and %s %s, not %s and %s", short(after["refs/heads/main"]), o.tag, short(after["refs/tags/"+o.tag]), short(commit), short(tagObj)),
			"git ls-remote "+quote(ghURL)+" refs/heads/main refs/tags/"+o.tag)
	}
	wrote := confirmLines(ledger, o.repo, o.tag, targets, after, e.now())
	p.trace("confirm", targets, after, ledger, wrote, nil)
	if err := appendLedger(o.ledger, wrote); err != nil {
		return p.refuse("GitHub holds the push, but the ledger's confirmation was not written: "+err.Error()+"; run publish again to write it", o.rerun)
	}
	p.out("LEDGER confirmed=%d file=%s", len(wrote), quote(o.ledger))

	gh := newGitHub(e, o.github, writeToken)
	url, code := p.release(gh, notes)
	if code >= 0 {
		return code
	}
	for _, c := range credits {
		if code := p.comment(gh, c, url); code >= 0 {
			return code
		}
	}
	p.out("PUBLISH OK repo=%s tag=%s sha=%s release=%s", o.repo, o.tag, commit, url)
	return 0
}

// trace hands a test the ledger decision just made; nil outside tests.
func (p *publisher) trace(stage string, targets []target, github map[string]string, ledger, wrote []ledgerLine, push []target) {
	if p.e.tracePublish == nil {
		return
	}
	step := publishStep{stage: stage, github: map[string]string{}, newest: map[string]ledgerLine{}, wrote: wrote, push: push, targets: targets}
	for _, t := range targets {
		step.github[t.ref] = github[t.ref]
		if n, ok := newest(ledger, p.o.repo, t.ref); ok {
			step.newest[t.ref] = n
		}
	}
	p.e.tracePublish(step)
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// checkCI returns -1 when CI passes or the tree defines none, else the exit code.
func (p *publisher) checkCI(repo scratchRepo, commit, fjToken string) int {
	o := p.o
	wf, err := repo.files(commit, ".forgejo/workflows", ".github/workflows")
	if err != nil {
		return p.refuse("listing the tree's workflows: "+err.Error(), "")
	}
	if len(wf) == 0 {
		p.out("CI none: the tree at %s defines no workflow (no file under .forgejo/workflows/ or .github/workflows/)", o.tag)
		return -1
	}
	if o.forgejo == "" {
		return p.refuse(fmt.Sprintf("the tree at %s defines workflows (%s), so its CI must be green on Forgejo: give --forgejo and --forgejo-token-env", o.tag, wf[0]), "")
	}
	fjRepo, ok := forgejoRepo(o.gate)
	if !ok {
		return p.refuse("the gate URL "+quote(o.gate)+" does not end in <owner>/<repo>, so its Forgejo repository is unknown", "")
	}
	var st struct {
		State      string
		TotalCount int `json:"total_count"`
		Statuses   []struct{ Context, Status string }
	}
	path := "/repos/" + fjRepo + "/commits/" + commit + "/status"
	if _, err := newForgejo(p.e, o.forgejo, fjToken).call("GET", path, nil, &st); err != nil {
		return p.refuse("reading Forgejo's status: "+err.Error(), "")
	}
	n := max(st.TotalCount, len(st.Statuses))
	if st.State != "success" || n == 0 {
		return p.decline(fmt.Sprintf("Forgejo's combined status for %s is %q with %d statuses; a release needs success with at least one", short(commit), st.State, n),
			fmt.Sprintf("curl -sH \"Authorization: token $%s\" %s", o.forgejoTokenEnv, quote(strings.TrimSuffix(o.forgejo, "/")+"/api/v1"+path)))
	}
	p.out("CI success sha=%s statuses=%d", short(commit), n)
	return -1
}

// rangeBase is the commit the release range starts after. Before a push it is GitHub's main.
// When GitHub's main is the commit already, it is where main was before: the ledger's line for
// main before this tag's, when this run finishes one that pushed; the ledger's newest main when
// the push landed and the ledger line did not; the commit itself (an empty range) when main
// reached it in an earlier release.
func (p *publisher) rangeBase(repo scratchRepo, ledger []ledgerLine, ghMain, commit string) (string, error) {
	if ghMain != commit {
		return ghMain, nil
	}
	var mains []ledgerLine
	for _, l := range ledger {
		if l.repo == p.o.repo && l.ref == "refs/heads/main" && !isPending(l.source) {
			mains = append(mains, l)
		}
	}
	base := commit
	switch n := len(mains); {
	case n == 0:
	case mains[n-1].sha != commit:
		base = mains[n-1].sha
	case mains[n-1].source == "publish "+p.o.tag:
		for i := n - 2; i >= 0; i-- {
			if mains[i].sha != commit {
				base = mains[i].sha
				break
			}
		}
	}
	if base == commit {
		return base, nil
	}
	t, err := repo.objectType(base)
	ok := false
	if err == nil && t == "commit" {
		ok, err = repo.isAncestor(base, commit)
	}
	if err != nil || !ok {
		return "", fmt.Errorf("GitHub's main is %s already, and the ledger's main before it (%s) is not an ancestor of it; the release range is unknown", short(commit), short(base))
	}
	return base, nil
}

// treeNotes reads docs/releases/<tag>.md, else the tag's section of CHANGELOG.md.
func (p *publisher) treeNotes(repo scratchRepo, commit string) ([]byte, string, error) {
	path := "docs/releases/" + p.o.tag + ".md"
	if b, ok, err := repo.read(commit, path); err != nil || ok {
		return b, path, err
	}
	b, ok, err := repo.read(commit, "CHANGELOG.md")
	if err != nil || !ok {
		return nil, "", err
	}
	if sec := changelogSection(string(b), p.o.tag); sec != "" {
		return []byte(sec), "CHANGELOG.md", nil
	}
	return nil, "", nil
}

// changelogSection is the text under "## <tag>" or "## [<tag>]" (also without a leading v), up
// to the next "## " heading; "" when there is none or it is empty.
func changelogSection(text, tag string) string {
	names := []string{tag}
	if strings.HasPrefix(tag, "v") {
		names = append(names, tag[1:])
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		rest, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), "## ")
		if !ok {
			continue
		}
		match := false
		for _, n := range names {
			match = match || rest == n || strings.HasPrefix(rest, n+" ") || strings.HasPrefix(rest, "["+n+"]")
		}
		if !match {
			continue
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(lines[j], "## ") {
				end = j
				break
			}
		}
		return strings.TrimSpace(strings.Join(lines[i+1:end], "\n"))
	}
	return ""
}

// credits are the intake ledger's pull requests of this repository whose head is in base..commit,
// by number, each with its latest line.
func (p *publisher) credits(repo scratchRepo, intake []intakeLine, base, commit string) ([]credit, error) {
	byPR := map[int]credit{}
	if base == commit {
		return nil, nil
	}
	for _, l := range intake {
		if l.repo != p.o.repo {
			continue
		}
		t, err := repo.objectType(l.sha)
		if err != nil {
			return nil, err
		}
		if t != "commit" {
			continue // not on the gate's main: not merged
		}
		in, err := repo.isAncestor(l.sha, commit)
		if err != nil {
			return nil, err
		}
		before, err := repo.isAncestor(l.sha, base)
		if err != nil {
			return nil, err
		}
		if in && !before {
			byPR[l.pr] = credit{l.pr, l.login}
		}
	}
	var out []credit
	for _, c := range byPR {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pr < out[j].pr })
	return out, nil
}

type ghRelease struct {
	HTMLURL string `json:"html_url"`
}

// release finds or makes the GitHub release; it returns the release's URL and -1, or an exit code.
func (p *publisher) release(gh *forge, notes []byte) (string, int) {
	e, o := p.e, p.o
	path := "/repos/" + o.repo + "/releases/tags/" + o.tag
	var rel ghRelease
	status, err := gh.call("GET", path, nil, &rel)
	if err == nil {
		p.out("RELEASE exists url=%s", rel.HTMLURL)
		return rel.HTMLURL, -1
	}
	if status != 404 {
		return "", p.refuse("reading the release: "+err.Error()+"; run publish again to finish", o.rerun)
	}
	if o.byWorkflow {
		deadline := e.now().Add(o.wait)
		p.out("WAITING for the tag workflow to make the release %s (up to %s)", o.tag, o.wait)
		start := e.now()
		for {
			left := deadline.Sub(e.now())
			if left <= 0 {
				return "", p.decline(fmt.Sprintf("the tag workflow made no release %s within %s; main and the tag are pushed and in the ledger", o.tag, o.wait), o.rerun)
			}
			e.sleep(min(pollEvery, left))
			status, err = gh.call("GET", path, nil, &rel)
			if err == nil {
				p.out("RELEASE by-workflow url=%s waited=%s", rel.HTMLURL, e.now().Sub(start).Round(time.Second))
				return rel.HTMLURL, -1
			}
			if status != 404 {
				return "", p.refuse("reading the release: "+err.Error()+"; run publish again to finish", o.rerun)
			}
		}
	}
	body := map[string]any{"tag_name": o.tag, "name": o.tag, "body": string(notes), "prerelease": o.prerelease, "draft": false}
	if _, err := gh.call("POST", "/repos/"+o.repo+"/releases", body, &rel); err != nil {
		return "", p.refuse("creating the release: "+err.Error()+"; run publish again to finish", o.rerun)
	}
	p.out("RELEASE created url=%s", rel.HTMLURL)
	return rel.HTMLURL, -1
}

// comment posts the release link on a credited pull request, once: a comment that holds the
// link already is left alone.
func (p *publisher) comment(gh *forge, c credit, url string) int {
	base := fmt.Sprintf("/repos/%s/issues/%d/comments", p.o.repo, c.pr)
	for page := 1; ; page++ {
		var got []struct{ Body string }
		if _, err := gh.call("GET", fmt.Sprintf("%s?per_page=100&page=%d", base, page), nil, &got); err != nil {
			return p.refuse(fmt.Sprintf("reading the comments of #%d: %v; run publish again to finish", c.pr, err), p.o.rerun)
		}
		for _, g := range got {
			if strings.Contains(g.Body, url) {
				p.out("COMMENTED pr=#%d already", c.pr)
				return -1
			}
		}
		if len(got) < 100 {
			break
		}
	}
	body := fmt.Sprintf("Released in %s: %s\n\nThank you, @%s.", p.o.tag, url, c.login)
	if _, err := gh.call("POST", base, map[string]string{"body": body}, nil); err != nil {
		return p.refuse(fmt.Sprintf("commenting on #%d: %v; run publish again to finish", c.pr, err), p.o.rerun)
	}
	p.out("COMMENTED pr=#%d", c.pr)
	return -1
}
