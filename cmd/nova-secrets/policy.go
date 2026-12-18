package main

// policy checks every seat's names against a grant policy, from the plaintext keys alone (no key, no sops, no value):
// the over-grant check a store runs before a grant is pushed, and on a schedule after. A name a rule does not let a
// seat hold, and a name no rule names, is a finding. Deny by default: a new secret needs a rule before any seat holds it.

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
)

// policyRule is one policy line: the names it covers and the seats that may hold them.
type policyRule struct {
	line  int
	names string   // a path.Match pattern over names
	seats []string // path.Match patterns over seats; "-" alone: no seat
}

// parsePolicy reads "NAME-PATTERN SEAT-PATTERN[,SEAT-PATTERN...]" lines; # starts a comment. The first rule whose
// name pattern matches a name decides it.
func parsePolicy(data []byte) ([]policyRule, error) {
	var rules []policyRule
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return nil, bad("policy line %d: want NAME-PATTERN SEAT-PATTERN[,SEAT-PATTERN...], got %d fields", n, len(f))
		}
		r := policyRule{line: n, names: f[0]}
		if _, err := path.Match(f[0], ""); err != nil {
			return nil, bad("policy line %d: name pattern %q: %v", n, f[0], err)
		}
		if f[1] != "-" {
			for _, s := range strings.Split(f[1], ",") {
				if _, err := path.Match(s, ""); err != nil || s == "" {
					return nil, bad("policy line %d: seat pattern %q is not a pattern", n, s)
				}
				r.seats = append(r.seats, s)
			}
		}
		rules = append(rules, r)
	}
	if err := sc.Err(); err != nil {
		return nil, bad("policy: %v", err)
	}
	if len(rules) == 0 {
		return nil, bad("policy has no rules")
	}
	return rules, nil
}

// policyVerdict is "" when the policy lets seat hold name, else why not.
func policyVerdict(rules []policyRule, seat, name string) string {
	for _, r := range rules {
		if ok, _ := path.Match(r.names, name); !ok {
			continue
		}
		if slices.ContainsFunc(r.seats, func(p string) bool { ok, _ := path.Match(p, seat); return ok }) {
			return ""
		}
		return fmt.Sprintf("over-grant rule=%d", r.line)
	}
	return "unlisted"
}

// policy is the verb: nova-secrets policy --store <dir> --policy <file>.
func (t tool) policy(args []string) error {
	o, _, err := t.parse("policy", args, 0, false)
	if err != nil {
		return err
	}
	if o.policy == "" {
		return bad("missing --policy <file> (no default; the current directory is never assumed)")
	}
	data, err := os.ReadFile(o.policy)
	if err != nil {
		return refuse("policy %s: %v", o.policy, err)
	}
	rules, err := parsePolicy(data)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(o.store)
	if err != nil {
		return deny("no-store", "store %s: %v", o.store, err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".yaml") && !strings.HasPrefix(e.Name(), ".") {
			files = append(files, e.Name())
		}
	}
	slices.Sort(files)
	seats, held, findings := map[string]bool{}, 0, 0
	for _, file := range files {
		seat := strings.TrimSuffix(strings.TrimSuffix(file, ".yaml"), ".grants")
		if !seatName.MatchString(seat) {
			continue
		}
		names, err := plainNames(o, file)
		if err != nil {
			return err
		}
		seats[seat] = true
		for _, name := range names {
			held++
			if why := policyVerdict(rules, seat, name); why != "" {
				findings++
				fmt.Fprintf(t.stdout, "SECRETS POLICY FINDING seat=%s name=%s file=%s %s\n", seat, name, file, why)
			}
		}
	}
	if findings > 0 {
		return deny("over-grant", "%d of %d held name(s) are not allowed by %s", findings, held, o.policy)
	}
	fmt.Fprintf(t.stderr, "SECRETS POLICY OK seats=%d names=%d\n", len(seats), held)
	return nil
}
