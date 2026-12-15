package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// resource is one thing a vendor bills for, as its listing names it. ID is the handle a rented record names it by:
// the AWS id as AWS prints it (i-, eipalloc-, vol-, snap-, ami-, sfr-, sir-), or <kind>:<id> elsewhere (server:123,
// primary_ip:456 at hetzner; server:sv_1 at latitude).
type resource struct {
	Vendor, Kind, ID, Region string
	Name, State, Public      string
	// Attached is the handle of the box it is attached to (a volume's instance, an Elastic IP's instance, a primary
	// IP's server), Assoc an Elastic IP's association id, Fleet the spot fleet or spot request an instance came from.
	Attached, Assoc, Fleet string
	// Parts are the snapshot handles an image is made of.
	Parts []string
	Since time.Time
	// Rate is what it bills an hour in Currency, when the listing says (RateKnown).
	Rate      float64
	Currency  string
	RateKnown bool
}

// inventory is what the vendors listed: every billable resource, the vendors listed (their key was given) and each
// listing that failed (vendor, and region where the vendor has regions).
type inventory struct {
	Resources []resource
	Vendors   map[string]bool
	Failed    []listFailure
}

type listFailure struct {
	Vendor, Region string
	Err            error
	// Skipped is a region left out on purpose (--aws-skip-region): unproven like a failure, a line and no finding
	Skipped bool
}

// failed is the listing failure that leaves a handle of vendor in region unproven, if any: one in that region, or in
// any region when the record names none.
func (inv inventory) failed(vendor, region string) *listFailure {
	for i, f := range inv.Failed {
		if f.Vendor == vendor && (region == "" || f.Region == "" || f.Region == region) {
			return &inv.Failed[i]
		}
	}
	return nil
}

// finding is one thing wrong: Key names it across runs (the mail of a finding goes at most once per window), Line is
// what is printed and mailed.
type finding struct {
	Key, Line string
}

// The vendors' ids for the handles a record names in provider_id: an AWS id as it is; elsewhere the server's id.
func boxHandle(r rentedRow) string {
	if r.ProviderID == "" || r.Provider == "aws" {
		return r.ProviderID
	}
	return "server:" + r.ProviderID
}

// handles are every handle a record names at its provider: its box, its spot request, its resources.
func handles(r rentedRow) []string {
	var h []string
	for _, x := range append([]string{boxHandle(r), r.SpotRequest}, strings.Split(r.Resources, ",")...) {
		if x = strings.TrimSpace(x); x != "" && !slices.Contains(h, x) {
			h = append(h, x)
		}
	}
	return h
}

// dueWarn is how long before its return_by a box is warned of, and dueLast the last warning's lead.
const (
	dueWarn = 12 * time.Hour
	dueLast = time.Hour
)

// hoursMinutes is d as 36h12m.
func hoursMinutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

// rateText is a rate an hour and a month (730 hours, the vendors' month) in its currency, or unknown.
func rateText(r resource) string {
	if !r.RateKnown {
		return "unknown"
	}
	cur := strings.ToLower(cmp.Or(r.Currency, "usd"))
	return fmt.Sprintf("%s %s/h (%s %s/mo)", rate(r.Rate), cur, usd(r.Rate*730), cur)
}

func quoted(s string) string {
	b, _ := json.Marshal(s) // ignored: a string always encodes
	return string(b)
}

// deadlines are the findings of the record's clock: a box past its return_by (how far past, what it has cost since),
// one due within dueWarn (a warning at dueWarn and again at dueLast, naming the renew command), and one with neither a
// return_by nor a standing reason.
func deadlines(rows []rentedRow, at time.Time) []finding {
	var out []finding
	for _, r := range rows {
		if r.Standing != "" {
			continue
		}
		if r.ReturnBy == "" {
			out = append(out, finding{"no-return-by/" + r.Name, fmt.Sprintf("RENTED NO-RETURN-BY %s provider=%s: it is returned by no clock; give one: nova-config rented set %s --return_by <time> (or --standing <reason>, at the person's ask)", r.Name, r.Provider, r.Name)})
			continue
		}
		due, err := time.Parse(time.RFC3339, r.ReturnBy)
		if err != nil {
			continue // nova-config refuses a return_by that is not RFC 3339
		}
		b := billOf(r, at)
		rateNow := "rate=unknown"
		if b.Rate > 0 {
			rateNow = "rate=" + rate(b.Rate) + " usd/h"
		}
		left := due.Sub(at)
		switch {
		case left <= 0:
			past := "cost_past_due=unknown"
			if b.Rate > 0 {
				past = "cost_past_due=" + usd(b.Rate*(-left).Hours())
			}
			cost := "cost=unknown"
			if b.Known {
				cost = "cost=" + usd(b.Cost)
			}
			out = append(out, finding{"past/" + r.Name + "/" + r.ReturnBy, fmt.Sprintf("RENTED PAST %s provider=%s id=%s overdue=%s return_by=%s %s %s %s purpose=%s", r.Name, r.Provider, dash(r.ProviderID), hoursMinutes(-left), r.ReturnBy, rateNow, cost, past, quoted(r.Purpose))})
		case left <= dueWarn:
			stage := "12h"
			if left <= dueLast {
				stage = "1h"
			}
			out = append(out, finding{"due" + stage + "/" + r.Name + "/" + r.ReturnBy, fmt.Sprintf("RENTED DUE %s provider=%s id=%s in=%s return_by=%s %s: it is returned then unless renewed: nova-fleet rented renew %s --until <time> --why <reason>", r.Name, r.Provider, dash(r.ProviderID), hoursMinutes(left), r.ReturnBy, rateNow, r.Name)})
		}
	}
	return out
}

// owners maps each handle to the records that name it, by vendor.
func owners(rows []rentedRow) map[string][]rentedRow {
	m := map[string][]rentedRow{}
	for _, r := range rows {
		for _, h := range handles(r) {
			m[r.Provider+"/"+h] = append(m[r.Provider+"/"+h], r)
		}
	}
	return m
}

// machineOf is the machine row a server at a vendor is: by name, or by its public address.
func machineOf(res resource, ms []machineRow) string {
	if res.Kind != "server" {
		return ""
	}
	for _, m := range ms {
		if m.Name == res.Name || (m.Public != "" && m.Public == res.Public) {
			return m.Name
		}
	}
	return ""
}

// reconcile matches what the vendors bill for with the record. A resource is accounted for when a record names it,
// when it is a fleet machine, or when it belongs to one that is (a volume attached to a named instance, an instance of
// a named spot fleet, a primary IP on a matched server, a snapshot of a named image). Anything else is an ORPHAN; a
// record's handle no vendor lists is GONE; a vendor or region that could not be listed is UNLISTED, and a record at a
// vendor with no key is UNVERIFIED. standing lists the resources standing records hold, for the reader.
func reconcile(rows []rentedRow, ms []machineRow, inv inventory) (out []finding, standing []string) {
	own := owners(rows)
	byID := map[string]resource{}
	for _, r := range inv.Resources {
		byID[r.Vendor+"/"+r.ID] = r
	}
	accounted := map[string]bool{}
	var mark func(r resource) bool
	mark = func(r resource) bool {
		k := r.Vendor + "/" + r.ID
		if v, ok := accounted[k]; ok {
			return v
		}
		accounted[k] = false // a cycle is not accounted for
		ok := len(own[k]) > 0 || machineOf(r, ms) != ""
		for _, up := range []string{r.Attached, r.Fleet} {
			if p, found := byID[r.Vendor+"/"+up]; !ok && up != "" && found && r.Kind != "eip" {
				ok = mark(p) // an Elastic IP bills alone once its instance goes: it is named itself
			} else if !ok && up != "" && !found && len(own[r.Vendor+"/"+up]) > 0 && r.Kind != "eip" {
				ok = true // its parent is named, and listed nowhere (a spot request already fulfilled)
			}
		}
		if !ok && r.Kind == "snapshot" {
			for _, img := range inv.Resources {
				if img.Vendor == r.Vendor && img.Kind == "image" && slices.Contains(img.Parts, r.ID) && mark(img) {
					ok = true
				}
			}
		}
		accounted[k] = ok
		return ok
	}
	for _, r := range inv.Resources {
		k := r.Vendor + "/" + r.ID
		if mark(r) {
			for _, o := range own[k] {
				if o.Standing != "" {
					standing = append(standing, fmt.Sprintf("RENTED STANDING %s %s %s %s region=%s rate=%s reason=%s", o.Name, r.Vendor, r.Kind, r.ID, dash(r.Region), rateText(r), quoted(o.Standing)))
				}
			}
			continue
		}
		out = append(out, finding{"orphan/" + k, fmt.Sprintf("RENTED ORPHAN %s %s %s region=%s name=%s state=%s rate=%s: no record names it; name it in its record (nova-config rented set <name> --resources <ids>) or delete it at %s", r.Vendor, r.Kind, r.ID, dash(r.Region), dash(r.Name), dash(r.State), rateText(r), r.Vendor)})
	}
	for _, f := range inv.Failed {
		if f.Skipped {
			continue
		}
		out = append(out, finding{"unlisted/" + f.Vendor + "/" + f.Region, fmt.Sprintf("RENTED UNLISTED %s region=%s: %s; nothing there is proven clean", f.Vendor, dash(f.Region), oneLine(f.Err.Error()))})
	}
	for _, r := range rows {
		if !inv.Vendors[r.Provider] {
			if len(handles(r)) > 0 {
				out = append(out, finding{"unverified/" + r.Name, fmt.Sprintf("RENTED UNVERIFIED %s provider=%s: no key for %s was given, so its handles %s are not matched; run it with the key (nova-secrets exec --only <key> -- nova-fleet rented check)", r.Name, r.Provider, r.Provider, strings.Join(handles(r), ","))})
			}
			continue
		}
		for _, h := range handles(r) {
			if _, ok := byID[r.Provider+"/"+h]; ok || inv.failed(r.Provider, r.Region) != nil {
				continue
			}
			out = append(out, finding{"gone/" + r.Name + "/" + h, fmt.Sprintf("RENTED GONE %s %s %s region=%s: the record names it and %s lists none; once it is returned, clear it from the record: nova-config rented set %s (--provider_id '' | --spot_request '' | --resources <the rest>)", r.Name, r.Provider, h, dash(r.Region), r.Provider, r.Name)})
		}
	}
	return out, standing
}

// orphanAges puts each orphan's age as at into its line, where its listing gave when it was made.
func orphanAges(fs []finding, inv inventory, at time.Time) []finding {
	since := map[string]time.Time{}
	for _, r := range inv.Resources {
		since["orphan/"+r.Vendor+"/"+r.ID] = r.Since
	}
	for i, f := range fs {
		if t, ok := since[f.Key]; ok {
			age := " age=-"
			if !t.IsZero() {
				age = " age=" + hoursMinutes(at.Sub(t))
			}
			fs[i].Line = strings.Replace(f.Line, ": no record names it", age+": no record names it", 1)
		}
	}
	return fs
}

// check is the whole check as at: the clock's findings, then the vendors', then the standing lines and a summary.
func check(rows []rentedRow, ms []machineRow, inv inventory, at time.Time) (fs []finding, lines []string) {
	fs = deadlines(rows, at)
	rec, standing := reconcile(rows, ms, inv)
	fs = append(fs, orphanAges(rec, inv, at)...)
	var vendors []string
	for v, ok := range inv.Vendors {
		if ok {
			vendors = append(vendors, v)
		}
	}
	slices.Sort(vendors)
	lines = append(lines, standing...)
	for _, f := range inv.Failed {
		if f.Skipped {
			lines = append(lines, fmt.Sprintf("RENTED SKIPPED %s region=%s: not listed (--aws-skip-region); nothing there is proven clean", f.Vendor, f.Region))
		}
	}
	lines = append(lines, fmt.Sprintf("RENTED CHECK findings=%d records=%d resources=%d standing=%d vendors=%s at=%s", len(fs), len(rows), len(inv.Resources), len(standing), cmp.Or(strings.Join(vendors, ","), "-"), at.UTC().Format(time.RFC3339)))
	return fs, lines
}

// parseRate reads a vendor's decimal price text.
func parseRate(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil
}
