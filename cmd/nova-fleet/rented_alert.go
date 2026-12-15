package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/smtp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// alertEvery is how often one finding is mailed while it lasts.
const alertEvery = 6 * time.Hour

// alertEntry is one finding as mailed: its line, when it was first seen and last mailed.
type alertEntry struct {
	Line   string    `json:"line"`
	First  time.Time `json:"first"`
	Mailed time.Time `json:"mailed"`
}

// alertState is what the alerts remember between runs, by finding key.
type alertState struct {
	Findings map[string]alertEntry `json:"findings"`
}

// alertPlan is what this run mails as at: each finding new or last mailed alertEvery ago or more (due), and each
// finding of the last run gone now (cleared); next is the state once both are mailed.
func alertPlan(st alertState, fs []finding, at time.Time) (dueNow []finding, cleared []alertEntry, next alertState) {
	next = alertState{Findings: map[string]alertEntry{}}
	for _, f := range fs {
		e, seen := st.Findings[f.Key]
		if !seen {
			e = alertEntry{First: at}
		}
		e.Line = f.Line
		if !seen || at.Sub(e.Mailed) >= alertEvery {
			dueNow = append(dueNow, f)
			e.Mailed = at
		}
		next.Findings[f.Key] = e
	}
	keys := make([]string, 0, len(st.Findings))
	for k := range st.Findings {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if _, ok := next.Findings[k]; !ok {
			cleared = append(cleared, st.Findings[k])
		}
	}
	return dueNow, cleared, next
}

// alertMails are the mails of one run: the findings due and the events in one, the cleared in another.
func alertMails(what string, dueNow []finding, events []string, cleared []alertEntry, at time.Time) (out [][2]string) {
	foot := fmt.Sprintf("\n--\nnova-fleet rented %s at %s. A finding is mailed again every %s while it lasts, and a CLEARED mail follows once it is gone. Renew a box: nova-fleet rented renew <name> --until <time> --why <reason>.\n", what, at.UTC().Format(time.RFC3339), alertEvery)
	if len(dueNow)+len(events) > 0 {
		var b strings.Builder
		for _, e := range events {
			b.WriteString(e + "\n")
		}
		for _, f := range dueNow {
			b.WriteString(f.Line + "\n")
		}
		subj := fmt.Sprintf("RENTED %s: %d finding(s)", strings.ToUpper(what), len(dueNow))
		if len(events) > 0 {
			subj += fmt.Sprintf(", %d returned", len(events))
		}
		out = append(out, [2]string{subj, b.String() + foot})
	}
	if len(cleared) > 0 {
		var b strings.Builder
		for _, e := range cleared {
			fmt.Fprintf(&b, "CLEARED (first seen %s): %s\n", e.First.UTC().Format(time.RFC3339), e.Line)
		}
		out = append(out, [2]string{fmt.Sprintf("RENTED %s CLEARED: %d finding(s) resolved", strings.ToUpper(what), len(cleared)), b.String() + foot})
	}
	return out
}

func readAlertState(path string) (alertState, error) {
	st := alertState{Findings: map[string]alertEntry{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s is not the alert state (%v)", path, err)
	}
	if st.Findings == nil {
		st.Findings = map[string]alertEntry{}
	}
	return st, nil
}

func writeAlertState(path string, st alertState) error {
	raw, _ := json.MarshalIndent(st, "", "  ") // ignored: the state always encodes
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rented-alert-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// mailMessage is one plain-text mail with its headers.
func mailMessage(from string, to []string, subject, body string, at time.Time, id string) []byte {
	host := from[strings.LastIndex(from, "@")+1:]
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n",
		from, strings.Join(to, ", "), subject, at.UTC().Format(time.RFC1123Z), id, host)
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"))
	return []byte(b.String())
}

// sendMail submits one mail at addr (host:port) with STARTTLS, which it requires, logging in as from.
func sendMail(addr, from, password string, to []string, msg []byte) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", addr, 30*time.Second)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Minute)) // ignored: a fresh connection takes a deadline; the session's wall clock, never a test's
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); !ok {
		return fmt.Errorf("%s offers no STARTTLS; no mail is sent in the clear", addr)
	}
	if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
		return err
	}
	if err := c.Auth(smtp.PlainAuth("", from, password, host)); err != nil {
		return fmt.Errorf("login as %s: %v", from, err)
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, t := range to {
		if err := c.Rcpt(t); err != nil {
			return fmt.Errorf("recipient %s: %v", t, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func messageID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b) // ignored: crypto/rand never fails on the platforms built
	return hex.EncodeToString(b)
}
