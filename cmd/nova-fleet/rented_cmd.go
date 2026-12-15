package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// rentedDeps are what the rented verbs reach outside themselves; unit tests give fakes.
type rentedDeps struct {
	run    cmdFunc
	cfg    string
	getenv func(string) string
	now    func() time.Time
	hc     *http.Client
	sleep  func(time.Duration)
	send   func(addr, from, password string, to []string, msg []byte) error
}

// guardFlags are the flags check and reap share: the alert mail and the regions skipped.
type guardFlags struct {
	to, from, smtp, passwordEnv, state string
	skip                               string
}

func (m *guardFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&m.to, "mail-to", "", "mail findings to these addresses, comma-separated")
	fs.StringVar(&m.from, "mail-from", "", "the address mail is sent from, and logged in as")
	fs.StringVar(&m.smtp, "smtp", "", "the submission server, host:port, with STARTTLS")
	fs.StringVar(&m.passwordEnv, "smtp-password-env", "", "the environment variable holding the login's password")
	fs.StringVar(&m.state, "state", "", "the file the alerts remember what they mailed in")
	fs.StringVar(&m.skip, "aws-skip-region", "", "AWS regions not listed, comma-separated: an enabled region whose endpoint cannot be reached")
}

// vendorsFor is the vendors with the regions m skips.
func (d rentedDeps) vendorsFor(m guardFlags) *vendors {
	v := newVendors(d.hc, d.getenv, d.now)
	v.awsSkip = map[string]bool{}
	for _, r := range strings.Split(m.skip, ",") {
		if r = strings.TrimSpace(r); r != "" {
			v.awsSkip[r] = true
		}
	}
	return v
}

func (m *guardFlags) check() error {
	if m.to == "" && m.from == "" && m.smtp == "" && m.passwordEnv == "" && m.state == "" {
		return nil
	}
	if m.to == "" || m.from == "" || m.smtp == "" || m.passwordEnv == "" || m.state == "" {
		return fmt.Errorf("--mail-to, --mail-from, --smtp, --smtp-password-env and --state go together")
	}
	return nil
}

// alert mails what is due of fs and events, and the cleared, through d.send, and then keeps the new state. Without
// --mail-to it does nothing.
func (m *guardFlags) alert(d rentedDeps, what string, fs []finding, events []string, at time.Time) error {
	if m.to == "" {
		return nil
	}
	st, err := readAlertState(m.state)
	if err != nil {
		return err
	}
	dueNow, cleared, next := alertPlan(st, fs, at)
	pw := d.getenv(m.passwordEnv)
	if pw == "" && len(dueNow)+len(events)+len(cleared) > 0 {
		return fmt.Errorf("%s is empty: no mail can be sent", m.passwordEnv)
	}
	to := strings.Split(m.to, ",")
	for _, mail := range alertMails(what, dueNow, events, cleared, at) {
		if err := d.send(m.smtp, m.from, pw, to, mailMessage(m.from, to, mail[0], mail[1], at, messageID())); err != nil {
			return fmt.Errorf("mail %q to %s through %s: %v", mail[0], m.to, m.smtp, err)
		}
	}
	return writeAlertState(m.state, next)
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("nova-fleet rented "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// records reads the rented and machine rows.
func (d rentedDeps) records() ([]rentedRow, []machineRow, error) {
	rows, err := record(d.cfg, d.run)
	if err != nil {
		return nil, nil, err
	}
	ms, err := machines(d.cfg, d.run)
	return rows, ms, err
}

// runRentedCheck is rented check: the clock's findings and the vendors' against the record.
func runRentedCheck(d rentedDeps, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("check")
	var m guardFlags
	m.bind(fs)
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "nova-fleet rented check: %s; run: nova-fleet rented -h\n", cmp.Or(errText(err), "unexpected argument "+strings.Join(fs.Args(), " ")))
		return 2
	}
	if err := m.check(); err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented check: %v; run: nova-fleet rented -h\n", err)
		return 2
	}
	rows, ms, err := d.records()
	if err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented check: the record cannot be read: %v; run: nova-config rented list\n", err)
		return 2
	}
	at := d.now().UTC()
	inv := d.vendorsFor(m).list(context.Background())
	found, lines := check(rows, ms, inv, at)
	for _, f := range found {
		fmt.Fprintln(stdout, f.Line)
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if err := m.alert(d, "check", found, nil, at); err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented check: the alert was not sent: %v; run: nova-fleet rented check (and read the lines above)\n", err)
		return 2
	}
	if len(found) > 0 {
		fmt.Fprintf(stderr, "nova-fleet rented check: %d finding(s), each a RENTED line above; run: nova-fleet rented check\n", len(found))
		return 1
	}
	return 0
}

// runRentedReap is rented reap: every record past its return_by returned, exactly what it names.
func runRentedReap(d rentedDeps, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("reap")
	var m guardFlags
	m.bind(fs)
	dry := fs.Bool("dry-run", false, "return nothing; name what would be returned")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "nova-fleet rented reap: %s; run: nova-fleet rented -h\n", cmp.Or(errText(err), "unexpected argument "+strings.Join(fs.Args(), " ")))
		return 2
	}
	if err := m.check(); err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented reap: %v; run: nova-fleet rented -h\n", err)
		return 2
	}
	rows, ms, err := d.records()
	if err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented reap: the record cannot be read: %v; run: nova-config rented list\n", err)
		return 2
	}
	at := d.now().UTC()
	v := d.vendorsFor(m)
	actor := cmp.Or(d.getenv("NOVA_ACTOR"), "nova-fleet-reap")
	rp := reaper{
		list:  func() inventory { return v.list(context.Background()) },
		act:   func(r resource) error { return v.act(context.Background(), r) },
		sleep: d.sleep, passes: reapPasses, wait: reapWait,
		closeRecord: func(r rentedRow, line string) error {
			why := "returned at its return_by " + r.ReturnBy
			for _, a := range [][]string{
				{"rented", "set", r.Name, "--provider_id", "", "--spot_request", "", "--resources", "", "--closed", line, "--actor", actor, "--reason", why},
				{"rented", "remove", r.Name, "--actor", actor, "--reason", why},
			} {
				if _, e, c := d.run(d.cfg, a, os.Environ()); c != 0 {
					return fmt.Errorf("nova-config %s %s exit %d: %s", a[0], a[1], c, cmp.Or(oneLine(e), "(nothing on stderr)"))
				}
			}
			return nil
		},
	}
	found, events, lines := rp.reap(rows, ms, at, *dry)
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	for _, e := range events {
		fmt.Fprintln(stdout, e)
	}
	for _, f := range found {
		fmt.Fprintln(stdout, f.Line)
	}
	mode := ""
	if *dry {
		mode = " dry-run"
	}
	fmt.Fprintf(stdout, "RENTED REAP due=%d returned=%d findings=%d at=%s%s\n", len(due(rows, at)), len(events), len(found), at.Format(time.RFC3339), mode)
	if err := m.alert(d, "reap", found, events, at); err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented reap: the alert was not sent: %v; run: nova-fleet rented reap --dry-run (and read the lines above)\n", err)
		return 2
	}
	if len(found) > 0 {
		fmt.Fprintf(stderr, "nova-fleet rented reap: %d finding(s), each a RENTED line above; run: nova-fleet rented reap --dry-run\n", len(found))
		return 1
	}
	return 0
}

// runRentedRenew is rented renew: a record's return_by moved later, with who and why.
func runRentedRenew(d rentedDeps, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("renew")
	until := fs.String("until", "", "the new return_by: an RFC 3339 time, or +<duration> from now (+12h)")
	why := fs.String("why", "", "why it is kept longer: one line")
	by := fs.String("by", cmp.Or(d.getenv("NOVA_ACTOR"), d.getenv("USER"), d.getenv("LOGNAME")), "who renews it")
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || name == "" || *until == "" || strings.TrimSpace(*why) == "" || *by == "" {
		fmt.Fprintf(stderr, "nova-fleet rented renew: want <name> --until <time|+duration> --why <reason> [--by <who>]; run: nova-fleet rented -h\n")
		return 2
	}
	at := d.now().UTC()
	t, err := time.Parse(time.RFC3339, *until)
	if dur, derr := time.ParseDuration(strings.TrimPrefix(*until, "+")); strings.HasPrefix(*until, "+") && derr == nil {
		t, err = at.Add(dur), nil
	}
	if err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented renew: --until %q: want an RFC 3339 time or +<duration>; run: nova-fleet rented renew %s --until +12h --why <reason>\n", *until, name)
		return 2
	}
	t = t.UTC().Truncate(time.Second)
	rows, err := record(d.cfg, d.run)
	if err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented renew: the record cannot be read: %v; run: nova-config rented list\n", err)
		return 2
	}
	var r *rentedRow
	for i := range rows {
		if rows[i].Name == name {
			r = &rows[i]
		}
	}
	switch {
	case r == nil:
		fmt.Fprintf(stderr, "nova-fleet rented renew: no rented record %s; run: nova-fleet rented\n", name)
		return 2
	case r.Standing != "":
		fmt.Fprintf(stderr, "nova-fleet rented renew: %s is standing (%s) and is returned by no clock; run: nova-config rented show %s\n", name, r.Standing, name)
		return 2
	case !t.After(at):
		fmt.Fprintf(stderr, "nova-fleet rented renew: --until %s is not after now (%s); run: nova-fleet rented renew %s --until +12h --why <reason>\n", t.Format(time.RFC3339), at.Format(time.RFC3339), name)
		return 2
	}
	renewal := fmt.Sprintf("%s at %s: %s (return_by %s -> %s)", *by, at.Format(time.RFC3339), oneLine(*why), dash(r.ReturnBy), t.Format(time.RFC3339))
	if _, e, c := d.run(d.cfg, []string{"rented", "set", name, "--return_by", t.Format(time.RFC3339), "--renewal", renewal, "--actor", *by, "--reason", "renewed: " + oneLine(*why)}, os.Environ()); c != 0 {
		fmt.Fprintf(stderr, "nova-fleet rented renew: nova-config rented set exit %d: %s; run: nova-config rented show %s\n", c, cmp.Or(oneLine(e), "(nothing on stderr)"), name)
		return 2
	}
	fmt.Fprintf(stdout, "RENTED RENEWED %s return_by=%s was=%s by=%s why=%s\n", name, t.Format(time.RFC3339), dash(r.ReturnBy), *by, quoted(oneLine(*why)))
	return 0
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
