package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

// The ledger is a TSV file, one line per ref written to GitHub:
//
//	<UTC time RFC 3339>\t<owner>/<repo>\t<ref>\t<sha>\t<source>
//
// source is "baseline" or "publish <tag>". The intake ledger is a TSV file, one line per pull
// request brought in:
//
//	<UTC time RFC 3339>\t<owner>/<repo>\t<pr>\t<login>\t<head sha>
//
// Both are append-only. A line that does not parse is refused, never skipped: a ledger the
// watch cannot read is a guard that cannot see.

type ledgerLine struct {
	at                     time.Time
	repo, ref, sha, source string
}

type intakeLine struct {
	at         time.Time
	repo       string
	pr         int
	login, sha string
}

// ledgerError is a malformed line, by file and line number.
type ledgerError struct {
	path string
	line int
	why  string
}

func (e *ledgerError) Error() string {
	return fmt.Sprintf("%s line %d is malformed (%s); a ledger is appended by nova-release only", e.path, e.line, e.why)
}

// remedy shows the line.
func (e *ledgerError) remedy() string {
	return fmt.Sprintf("sed -n '%dp' %s", e.line, quote(e.path))
}

// readTSV reads a ledger file's lines split on tabs. A missing file is no lines; missing reports
// whether it was missing.
func readTSV(path string, fields int, check func(f []string) string) (rows [][]string, missing bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	text := string(b)
	if text != "" && !strings.HasSuffix(text, "\n") {
		n := strings.Count(text, "\n") + 1
		return nil, false, &ledgerError{path, n, "the last line has no line end: a write was cut short"}
	}
	for i, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if text == "" {
			break
		}
		f := strings.Split(l, "\t")
		why := ""
		if len(f) != fields {
			why = fmt.Sprintf("%d fields, want %d", len(f), fields)
		} else if _, err := time.Parse(time.RFC3339, f[0]); err != nil || !strings.HasSuffix(f[0], "Z") {
			why = "the time is not RFC 3339 UTC"
		} else if !validRepo(f[1]) {
			why = "the repository is not <owner>/<repo>"
		} else {
			why = check(f)
		}
		if why != "" {
			return nil, false, &ledgerError{path, i + 1, why}
		}
		rows = append(rows, f)
	}
	return rows, false, nil
}

func readLedger(path string) ([]ledgerLine, bool, error) {
	rows, missing, err := readTSV(path, 5, func(f []string) string {
		switch {
		case !strings.HasPrefix(f[2], "refs/heads/") && !strings.HasPrefix(f[2], "refs/tags/"):
			return "the ref is not under refs/heads/ or refs/tags/"
		case !shaHex.MatchString(f[3]):
			return "the sha is not 40 or 64 hex digits"
		case f[4] != "baseline" && !(strings.HasPrefix(f[4], "publish ") && validTag(strings.TrimPrefix(f[4], "publish "))):
			return "the source is not baseline or publish <tag>"
		}
		return ""
	})
	var lines []ledgerLine
	for _, f := range rows {
		at, _ := time.Parse(time.RFC3339, f[0]) // ignored: readTSV checked it
		lines = append(lines, ledgerLine{at, f[1], f[2], f[3], f[4]})
	}
	return lines, missing, err
}

func readIntake(path string) ([]intakeLine, error) {
	rows, _, err := readTSV(path, 5, func(f []string) string {
		switch {
		case !prNumber.MatchString(f[2]):
			return "the pull request number is not a positive integer"
		case f[3] == "" || strings.ContainsAny(f[3], " @#"):
			return "the login is empty or holds a blank, @ or #"
		case !shaHex.MatchString(f[4]):
			return "the head sha is not 40 or 64 hex digits"
		}
		return ""
	})
	var lines []intakeLine
	for _, f := range rows {
		at, _ := time.Parse(time.RFC3339, f[0]) // ignored: readTSV checked it
		pr, _ := strconv.Atoi(f[2])             // ignored: readTSV checked it
		lines = append(lines, intakeLine{at, f[1], pr, f[3], f[4]})
	}
	return lines, err
}

// newest is the ledger's last line for a repository's ref.
func newest(lines []ledgerLine, repo, ref string) (ledgerLine, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i].repo == repo && lines[i].ref == ref {
			return lines[i], true
		}
	}
	return ledgerLine{}, false
}

// known is each ref of a repository at the sha of its newest ledger line.
func known(lines []ledgerLine, repo string) map[string]string {
	out := map[string]string{}
	for _, l := range lines {
		if l.repo == repo {
			out[l.ref] = l.sha
		}
	}
	return out
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// appendLines appends whole lines in one write and syncs them.
func appendLines(path string, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func appendLedger(path string, lines []ledgerLine) error {
	var out []string
	for _, l := range lines {
		out = append(out, strings.Join([]string{stamp(l.at), l.repo, l.ref, l.sha, l.source}, "\t"))
	}
	return appendLines(path, out)
}

func appendIntake(path string, l intakeLine) error {
	return appendLines(path, []string{strings.Join([]string{stamp(l.at), l.repo, strconv.Itoa(l.pr), l.login, l.sha}, "\t")})
}
