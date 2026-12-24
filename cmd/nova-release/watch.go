package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func runBaseline(e *env, args []string) int {
	const verb = "baseline"
	fs := flags()
	ledgerPath := fs.String("ledger", "", "the ledger file")
	tokenEnv := fs.String("token-env", "", "an environment variable name")
	github := fs.String("github", "https://github.com", "GitHub's base URL")
	if code := parse(fs, verb, args, e.stdout, e.stderr); code >= 0 {
		return code
	}
	pos := fs.Args()
	var missing []string
	if len(pos) < 1 {
		missing = append(missing, "<owner>/<repo>")
	}
	if *ledgerPath == "" {
		missing = append(missing, "--ledger")
	}
	if len(missing) > 0 {
		return refused(e.stderr, verb, "missing "+strings.Join(missing, ", "), "")
	}
	if len(pos) > 1 {
		return refused(e.stderr, verb, "takes one <owner>/<repo>; "+quote(pos[1])+" is one argument too many", "")
	}
	repo := pos[0]
	if !validRepo(repo) {
		return refused(e.stderr, verb, quote(repo)+" is not <owner>/<repo>", "")
	}
	ledger, _, err := readLedger(*ledgerPath)
	if le, ok := err.(*ledgerError); ok {
		return refused(e.stderr, verb, le.Error(), le.remedy())
	} else if err != nil {
		return refused(e.stderr, verb, "reading the ledger: "+err.Error(), "ls -l "+quote(*ledgerPath))
	}
	token := ""
	if *tokenEnv != "" {
		if token, err = secretFrom(e, "--token-env", *tokenEnv); err != nil {
			return refused(e.stderr, verb, err.Error(), "")
		}
	}
	url := githubGit(*github, repo)
	refs, err := e.git.lsRemote(url, &auth{token})
	if err != nil {
		return refused(e.stderr, verb, "reading GitHub: "+err.Error(), "git ls-remote "+quote(url))
	}
	_, have := accounted(ledger, repo)
	var wrote []ledgerLine
	for _, ref := range sortedKeys(refs) {
		if have[ref] != refs[ref] {
			wrote = append(wrote, ledgerLine{e.now(), repo, ref, refs[ref], "baseline"})
		}
	}
	if err := appendLedger(*ledgerPath, wrote); err != nil {
		return refused(e.stderr, verb, "writing the ledger: "+err.Error(), "ls -l "+quote(*ledgerPath))
	}
	fmt.Fprintf(e.stdout, "BASELINE OK repo=%s refs=%d wrote=%d file=%s\n", repo, len(refs), len(wrote), quote(*ledgerPath))
	return 0
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// watchState is what watch keeps between runs: the mirror differences it saw last run (to tell
// a lag from a stuck mirror) and each finding already mailed to each recipient.
type watchState struct {
	differ map[string]bool // "<repo> <ref> <github sha>"
	mailed map[string]bool // "<finding key>\t<recipient>"
}

// The state file is lines "differ<TAB><key>" and "mailed<TAB><key><TAB><recipient>", written whole
// and renamed into place.
func readState(path string) (watchState, error) {
	st := watchState{differ: map[string]bool{}, mailed: map[string]bool{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	for i, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if l == "" && len(b) == 0 {
			break
		}
		kind, rest, _ := strings.Cut(l, "\t")
		switch {
		case kind == "differ" && rest != "":
			st.differ[rest] = true
		case kind == "mailed" && strings.Count(rest, "\t") == 1:
			st.mailed[rest] = true
		default:
			return st, &ledgerError{path, i + 1, "not differ<TAB><key> or mailed<TAB><key><TAB><recipient>"}
		}
	}
	return st, nil
}

func writeState(path string, st watchState) error {
	var lines []string
	for k := range st.differ {
		lines = append(lines, "differ\t"+k)
	}
	for k := range st.mailed {
		lines = append(lines, "mailed\t"+k)
	}
	sort.Strings(lines)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nova-release-state-")
	if err != nil {
		return err
	}
	text := strings.Join(lines, "\n")
	if text != "" {
		text += "\n"
	}
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// alarm is one thing watch found.
type alarm struct {
	key        string // what makes it distinct: a new sha is a new finding
	line       string // the stdout line
	subject    string
	body       string
	repo, kind string
}

type mirrored struct{ repo, gate string }

func runWatch(e *env, args []string) int {
	const verb = "watch"
	fs := flags()
	ledgerPath := fs.String("ledger", "", "the ledger file")
	statePath := fs.String("state", "", "the state file")
	var switched, mirrors, to multi
	fs.Var(&switched, "switched", "<owner>/<repo>")
	fs.Var(&mirrors, "mirrored", "<owner>/<repo>=<gate-url>")
	fs.Var(&to, "to", "a mail address")
	from := fs.String("from", "", "a mail address")
	smtpAddr := fs.String("smtp", "", "<host>:<port>")
	smtpUser := fs.String("smtp-user", "", "a login")
	passEnv := fs.String("smtp-password-env", "", "an environment variable name")
	tokenEnv := fs.String("token-env", "", "an environment variable name")
	github := fs.String("github", "https://github.com", "GitHub's base URL")
	if code := parse(fs, verb, args, e.stdout, e.stderr); code >= 0 {
		return code
	}
	var missing []string
	if *ledgerPath == "" {
		missing = append(missing, "--ledger")
	}
	if *statePath == "" {
		missing = append(missing, "--state")
	}
	if len(switched)+len(mirrors) == 0 {
		missing = append(missing, "a repository (--switched or --mirrored)")
	}
	if len(to) > 0 && *smtpAddr == "" {
		missing = append(missing, "--smtp")
	}
	if len(to) > 0 && *from == "" {
		missing = append(missing, "--from")
	}
	if len(missing) > 0 {
		return refused(e.stderr, verb, "missing "+strings.Join(missing, ", "), "")
	}
	if fs.NArg() > 0 {
		return refused(e.stderr, verb, "takes no argument; "+quote(fs.Arg(0))+" is one too many", "")
	}
	for _, r := range switched {
		if !validRepo(r) {
			return refused(e.stderr, verb, "--switched "+quote(r)+" is not <owner>/<repo>", "")
		}
	}
	var mirs []mirrored
	for _, m := range mirrors {
		r, g, ok := strings.Cut(m, "=")
		if !ok || !validRepo(r) || g == "" {
			return refused(e.stderr, verb, "--mirrored "+quote(m)+" is not <owner>/<repo>=<gate-url>", "")
		}
		mirs = append(mirs, mirrored{r, g})
	}
	if len(to) == 0 && (*smtpAddr != "" || *from != "" || *smtpUser != "" || *passEnv != "") {
		return refused(e.stderr, verb, "--smtp, --from, --smtp-user and --smtp-password-env send mail to --to, and there is none", "")
	}
	if (*smtpUser == "") != (*passEnv == "") {
		return refused(e.stderr, verb, "--smtp-user and --smtp-password-env go together", "")
	}
	for _, a := range append(append([]string{}, to...), *from) {
		if a != "" && !mailAddr.MatchString(a) {
			return refused(e.stderr, verb, quote(a)+" is not a mail address", "")
		}
	}
	password, token := "", ""
	var err error
	if *passEnv != "" {
		if password, err = secretFrom(e, "--smtp-password-env", *passEnv); err != nil {
			return refused(e.stderr, verb, err.Error(), "")
		}
	}
	if *tokenEnv != "" {
		if token, err = secretFrom(e, "--token-env", *tokenEnv); err != nil {
			return refused(e.stderr, verb, err.Error(), "")
		}
	}
	ledger, missingLedger, err := readLedger(*ledgerPath)
	if le, ok := err.(*ledgerError); ok {
		return refused(e.stderr, verb, le.Error(), le.remedy())
	} else if err != nil {
		return refused(e.stderr, verb, "reading the ledger: "+err.Error(), "ls -l "+quote(*ledgerPath))
	}
	if missingLedger && len(switched) > 0 {
		return refused(e.stderr, verb, "the ledger "+quote(*ledgerPath)+" does not exist; a switched repository needs its baseline first",
			"nova-release baseline "+switched[0]+" --ledger "+quote(*ledgerPath))
	}
	st, err := readState(*statePath)
	if le, ok := err.(*ledgerError); ok {
		return refused(e.stderr, verb, strings.Replace(le.Error(), "a ledger is appended by nova-release only", "the state file is written by nova-release only", 1), le.remedy())
	} else if err != nil {
		return refused(e.stderr, verb, "reading the state file: "+err.Error(), "ls -l "+quote(*statePath))
	}

	var alarms []alarm
	var unread, unreadFix, stuckKeys, tried, sentKeys []string
	next := watchState{differ: map[string]bool{}, mailed: map[string]bool{}}
	for _, repo := range switched {
		url := githubGit(*github, repo)
		refs, err := e.git.lsRemote(url, &auth{token})
		if err != nil {
			unread, unreadFix = append(unread, repo+" on GitHub ("+err.Error()+")"), append(unreadFix, "git ls-remote "+quote(url))
			continue
		}
		knownShas, confirmed := accounted(ledger, repo)
		alarms = append(alarms, drift(repo, refs, knownShas, confirmed)...)
	}
	for _, m := range mirs {
		url := githubGit(*github, m.repo)
		gh, err := e.git.lsRemote(url, &auth{token})
		if err != nil {
			unread, unreadFix = append(unread, m.repo+" on GitHub ("+err.Error()+")"), append(unreadFix, "git ls-remote "+quote(url))
			continue
		}
		gate, err := e.git.lsRemote(m.gate, nil)
		if err != nil {
			unread, unreadFix = append(unread, m.repo+" on the gate ("+err.Error()+")"), append(unreadFix, "git ls-remote "+quote(m.gate))
			continue
		}
		for _, ref := range sortedKeys(gh) {
			if gate[ref] == gh[ref] {
				continue
			}
			k := m.repo + " " + ref + " " + gh[ref]
			next.differ[k] = true
			if st.differ[k] {
				alarms = append(alarms, stuck(m.repo, ref, gh[ref], gate[ref]))
				stuckKeys = append(stuckKeys, k)
			}
		}
	}

	var mailErrs []string
	sent := 0
	for _, a := range alarms {
		fmt.Fprintln(e.stdout, a.line)
		for _, rcpt := range to {
			k := a.key + "\t" + rcpt
			if st.mailed[k] {
				next.mailed[k] = true
				continue
			}
			tried = append(tried, k)
			msg := message(*from, rcpt, a.subject, a.body, e.now())
			if err := e.mail(outgoing{addr: *smtpAddr, user: *smtpUser, password: password, from: *from, to: rcpt, msg: msg}); err != nil {
				mailErrs = append(mailErrs, rcpt+": "+err.Error())
				continue
			}
			next.mailed[k] = true
			sentKeys = append(sentKeys, k)
			sent++
		}
	}
	if e.traceWatch != nil {
		var current []string
		for _, a := range alarms {
			current = append(current, a.key)
		}
		e.traceWatch(watchStep{differBefore: setKeys(st.differ), differNow: setKeys(next.differ), stuck: stuckKeys, current: current,
			recipients: to, mailedBefore: setKeys(st.mailed), tried: tried, sent: sentKeys, mailedAfter: setKeys(next.mailed)})
	}
	if err := writeState(*statePath, next); err != nil {
		return refused(e.stderr, verb, "writing the state file: "+err.Error()+"; a finding may be mailed again next run", "ls -l "+quote(*statePath))
	}
	fmt.Fprintf(e.stdout, "WATCH %s repos=%d findings=%d mailed=%d\n", map[bool]string{true: "FOUND", false: "OK"}[len(alarms) > 0], len(switched)+len(mirs), len(alarms), sent)
	switch {
	case len(mailErrs) > 0:
		return refused(e.stderr, verb, fmt.Sprintf("%d messages were not sent (%s); they are sent next run", len(mailErrs), strings.Join(mailErrs, "; ")), "nc -vz "+quote(hostOf(*smtpAddr))+" "+quote(portOf(*smtpAddr)))
	case len(unread) > 0:
		return refused(e.stderr, verb, "could not read "+strings.Join(unread, "; "), unreadFix[0])
	case len(alarms) > 0:
		fmt.Fprintf(e.stderr, "nova-release watch: %d findings (listed on stdout); run: nova-release help watch\n", len(alarms))
		return 1
	}
	return 0
}

func setKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func hostOf(addr string) string { h, _, _ := strings.Cut(addr, ":"); return h }

func portOf(addr string) string { _, p, _ := strings.Cut(addr, ":"); return p }

// drift is each of GitHub's branches and tags at a sha the ledger does not account for (its
// newest confirmed line's, or a pending line's after it), and each ref the ledger confirmed that
// GitHub no longer holds.
func drift(repo string, gh map[string]string, known map[string]map[string]bool, confirmed map[string]string) []alarm {
	var out []alarm
	for _, ref := range sortedKeys(gh) {
		if !strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/") {
			continue
		}
		if known[ref][gh[ref]] {
			continue
		}
		out = append(out, driftAlarm(repo, ref, gh[ref], confirmed[ref]))
	}
	for _, ref := range sortedKeys(confirmed) {
		if _, ok := gh[ref]; !ok {
			out = append(out, driftAlarm(repo, ref, "", confirmed[ref]))
		}
	}
	return out
}

func driftAlarm(repo, ref, ghSha, ledgerSha string) alarm {
	what := "GitHub holds " + ref + " at " + ghSha + ", and the ledger never wrote it"
	switch {
	case ghSha == "":
		what = "GitHub no longer holds " + ref + ", which the ledger wrote at " + ledgerSha
	case ledgerSha != "":
		what = "GitHub holds " + ref + " at " + ghSha + ", and the ledger's newest line for it is " + ledgerSha
	}
	return alarm{
		key:     "drift " + repo + " " + ref + " " + cmpOr(ghSha, "-"),
		line:    fmt.Sprintf("DRIFT repo=%s ref=%s github=%s ledger=%s", repo, ref, cmpOr(ghSha, "-"), cmpOr(ledgerSha, "-")),
		subject: "nova-release watch: DRIFT " + repo + " " + ref,
		body: what + ".\n\nOnly nova-release publish writes " + repo + " on GitHub, and it records every ref it writes. " +
			"A ref it did not write is a gap in the repository's rules, a leaked credential or a change made in GitHub's web interface.\n",
		repo: repo, kind: "drift",
	}
}

func stuck(repo, ref, ghSha, gateSha string) alarm {
	return alarm{
		key:     "stuck " + repo + " " + ref + " " + ghSha,
		line:    fmt.Sprintf("STUCK repo=%s ref=%s github=%s gate=%s", repo, ref, ghSha, cmpOr(gateSha, "-")),
		subject: "nova-release watch: STUCK " + repo + " " + ref,
		body: "GitHub holds " + ref + " at " + ghSha + " and the gate at " + cmpOr(gateSha, "nothing") + ", two runs in a row.\n\n" +
			"The pull that keeps the gate in step with GitHub has not carried this ref.\n",
		repo: repo, kind: "stuck",
	}
}
