package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func runIntake(e *env, args []string) int {
	const verb = "intake"
	fs := flags()
	gate := fs.String("gate", "", "the gate's git URL")
	forgejo := fs.String("forgejo", "", "Forgejo's base URL")
	fjTokenEnv := fs.String("forgejo-token-env", "", "an environment variable name")
	intakePath := fs.String("intake-ledger", "", "the intake ledger file")
	tokenEnv := fs.String("token-env", "", "an environment variable name")
	github := fs.String("github", "https://github.com", "GitHub's base URL")
	wait := fs.String("wait", "10m", "a duration such as 10m")
	if code := parse(fs, verb, args, e.stdout, e.stderr); code >= 0 {
		return code
	}
	pos := fs.Args()
	var missing []string
	if len(pos) < 1 {
		missing = append(missing, "<owner>/<repo>")
	}
	if len(pos) < 2 {
		missing = append(missing, "<pr>")
	}
	for _, f := range []struct{ name, v string }{{"--gate", *gate}, {"--forgejo", *forgejo}, {"--forgejo-token-env", *fjTokenEnv}, {"--intake-ledger", *intakePath}} {
		if f.v == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return refused(e.stderr, verb, "missing "+strings.Join(missing, ", "), "")
	}
	waitFor, ok := waitFlag(*wait)
	switch {
	case len(pos) > 2:
		return refused(e.stderr, verb, "takes <owner>/<repo> <pr>; "+quote(pos[2])+" is one argument too many", "")
	case !validRepo(pos[0]):
		return refused(e.stderr, verb, quote(pos[0])+" is not <owner>/<repo>", "")
	case !prNumber.MatchString(pos[1]):
		return refused(e.stderr, verb, quote(pos[1])+" is not a pull request number", "")
	case !ok:
		return refused(e.stderr, verb, "--wait "+quote(*wait)+" is not a positive duration such as 10m", "")
	}
	repo := pos[0]
	pr, _ := strconv.Atoi(pos[1]) // ignored: prNumber checked it
	fjRepo, ok := forgejoRepo(*gate)
	if !ok {
		return refused(e.stderr, verb, "the gate URL "+quote(*gate)+" does not end in <owner>/<repo>, so its Forgejo repository is unknown", "")
	}
	intake, err := readIntake(*intakePath)
	if le, ok := err.(*ledgerError); ok {
		return refused(e.stderr, verb, le.Error(), le.remedy())
	} else if err != nil {
		return refused(e.stderr, verb, "reading the intake ledger: "+err.Error(), "ls -l "+quote(*intakePath))
	}
	fjToken, err := secretFrom(e, "--forgejo-token-env", *fjTokenEnv)
	if err != nil {
		return refused(e.stderr, verb, err.Error(), "")
	}
	token := ""
	if *tokenEnv != "" {
		if token, err = secretFrom(e, "--token-env", *tokenEnv); err != nil {
			return refused(e.stderr, verb, err.Error(), "")
		}
	}

	var info struct {
		Title   string
		HTMLURL string `json:"html_url"`
		User    struct{ Login string }
		Head    struct{ SHA string }
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, pr)
	if status, err := newGitHub(e, *github, token).call("GET", path, nil, &info); status == 404 {
		return declined(e.stderr, verb, fmt.Sprintf("GitHub has no pull request %s#%d", repo, pr), "nova-release help intake")
	} else if err != nil {
		return refused(e.stderr, verb, "reading the pull request: "+err.Error(), "")
	}
	login := info.User.Login
	if login == "" || strings.ContainsAny(login, " \t@#") || !shaHex.MatchString(info.Head.SHA) {
		return refused(e.stderr, verb, "GitHub's answer for the pull request has no usable author login or head sha", "")
	}
	scratch, err := e.git.scratch()
	if err != nil {
		return refused(e.stderr, verb, "making a scratch repository: "+err.Error(), "")
	}
	defer scratch.close()
	ghURL := githubGit(*github, repo)
	if err := scratch.fetch(ghURL, &auth{token}, fmt.Sprintf("refs/pull/%d/head:refs/intake/%d", pr, pr)); err != nil {
		return refused(e.stderr, verb, "fetching the pull request's head: "+err.Error(), fmt.Sprintf("git ls-remote %s refs/pull/%d/head", quote(ghURL), pr))
	}
	sha, err := scratch.resolve(fmt.Sprintf("refs/intake/%d", pr))
	if err != nil {
		return refused(e.stderr, verb, "reading the fetched head: "+err.Error(), "")
	}
	if sha != info.Head.SHA {
		return declined(e.stderr, verb, fmt.Sprintf("the pull request's head moved while it was read (API %s, fetched %s)", short(info.Head.SHA), short(sha)), commandLine(verb, args))
	}
	branch := fmt.Sprintf("intake/gh-%d", pr)
	gateRefs, err := e.git.lsRemote(*gate, nil)
	if err != nil {
		return refused(e.stderr, verb, "reading the gate: "+err.Error(), "git ls-remote "+quote(*gate))
	}
	switch have := gateRefs["refs/heads/"+branch]; have {
	case sha:
		fmt.Fprintf(e.stdout, "PUSHED none: the gate holds %s at %s already\n", branch, short(sha))
	case "":
		if err := scratch.push(*gate, nil, false, sha+":refs/heads/"+branch); err != nil {
			return declined(e.stderr, verb, "the gate refused "+branch+": "+err.Error(), "git ls-remote "+quote(*gate)+" refs/heads/"+branch)
		}
		fmt.Fprintf(e.stdout, "PUSHED %s:refs/heads/%s\n", sha, branch)
	default:
		return declined(e.stderr, verb, fmt.Sprintf("the gate holds %s at %s, not the pull request's head %s; intake never forces", branch, short(have), short(sha)),
			"git ls-remote "+quote(*gate)+" refs/heads/"+branch)
	}
	recorded := false
	for _, l := range intake {
		recorded = recorded || (l.repo == repo && l.pr == pr && l.sha == sha)
	}
	if !recorded {
		if err := appendIntake(*intakePath, intakeLine{e.now(), repo, pr, login, sha}); err != nil {
			return refused(e.stderr, verb, "writing the intake ledger: "+err.Error(), "ls -l "+quote(*intakePath))
		}
	}
	fmt.Fprintf(e.stdout, "LEDGER wrote=%d file=%s\n", map[bool]int{true: 0, false: 1}[recorded], quote(*intakePath))

	title := fmt.Sprintf("%s (from GitHub %s#%d)", info.Title, repo, pr)
	body := fmt.Sprintf("Brought in unchanged from %s by @%s (head %s).\n\n"+
		"Land it by a merge commit only, never a rebase or a squash: the contributor's commits keep their SHAs, "+
		"and GitHub marks %s#%d merged when the next release push carries them.\n", info.HTMLURL, login, sha, repo, pr)
	fj := newForgejo(e, *forgejo, fjToken)
	start := e.now()
	deadline := start.Add(waitFor)
	said := false
	for {
		var made struct {
			HTMLURL string `json:"html_url"`
		}
		status, err := fj.call("POST", "/repos/"+fjRepo+"/pulls", map[string]string{"head": branch, "base": "main", "title": title, "body": body}, &made)
		waited := e.now().Sub(start).Round(time.Second)
		switch {
		case err == nil:
			fmt.Fprintf(e.stdout, "INTAKE OK repo=%s pr=%d login=%s sha=%s branch=%s forgejo=%s waited=%s\n", repo, pr, login, sha, branch, made.HTMLURL, waited)
			return 0
		case status == 409:
			fmt.Fprintf(e.stdout, "INTAKE OK repo=%s pr=%d login=%s sha=%s branch=%s forgejo=open-already waited=%s\n", repo, pr, login, sha, branch, waited)
			return 0
		case status != 404 && status != 422:
			return refused(e.stderr, verb, "opening the Forgejo pull request: "+err.Error(), commandLine(verb, args))
		}
		left := deadline.Sub(e.now())
		if left <= 0 {
			return declined(e.stderr, verb, fmt.Sprintf("Forgejo did not see %s within %s (the sync carries gate pushes to Forgejo; last answer: %v); the branch is on the gate and in the ledger", branch, waitFor, err),
				commandLine(verb, args))
		}
		if !said {
			fmt.Fprintf(e.stdout, "WAITING for Forgejo to see %s, which its sync carries from the gate (up to %s)\n", branch, waitFor)
			said = true
		}
		e.sleep(min(pollEvery, left))
	}
}
