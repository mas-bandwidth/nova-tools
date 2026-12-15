package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// reaper returns rented boxes at their return_by. list lists the vendors afresh, act returns one resource, closeRecord
// clears a returned record's handles, writes its close line and removes it, and sleep waits between passes (a
// terminated instance takes a minute to let go of its volumes; a deleted server, of its primary IP).
type reaper struct {
	list        func() inventory
	act         func(resource) error
	closeRecord func(r rentedRow, line string) error
	sleep       func(time.Duration)
	passes      int
	wait        time.Duration
}

// reapPasses and reapWait bound one run's passes: a resource still letting go after them is returned by the next run.
// Guesses: an EC2 instance takes about a minute to terminate.
const (
	reapPasses = 10
	reapWait   = 30 * time.Second
)

// due are the records the clock returns as at: past their return_by and not standing.
func due(rows []rentedRow, at time.Time) []rentedRow {
	var out []rentedRow
	for _, r := range rows {
		t, err := time.Parse(time.RFC3339, r.ReturnBy)
		if r.Standing == "" && err == nil && !at.Before(t) {
			out = append(out, r)
		}
	}
	return out
}

// match finds the one resource a record's handle names, exactly: found false is a handle no listing has (gone); a
// non-empty why is a handle that cannot be matched exactly, which is never touched.
func match(r rentedRow, h string, inv inventory, own map[string][]rentedRow, ms []machineRow) (res resource, found bool, why string) {
	if !inv.Vendors[r.Provider] {
		return res, false, "no key for " + r.Provider + " was given, so nothing there is matched"
	}
	if f := inv.failed(r.Provider, r.Region); f != nil {
		return res, false, "the listing at " + r.Provider + " " + dash(f.Region) + " failed (" + oneLine(f.Err.Error()) + ")"
	}
	var all, here []resource
	for _, x := range inv.Resources {
		if x.Vendor == r.Provider && x.ID == h {
			all = append(all, x)
			if r.Region == "" || x.Region == r.Region {
				here = append(here, x)
			}
		}
	}
	switch {
	case len(all) == 0:
		return res, false, ""
	case len(here) == 0:
		return res, false, fmt.Sprintf("%s lists it in %s, and the record says %s", r.Provider, all[0].Region, r.Region)
	case len(here) > 1:
		return res, false, fmt.Sprintf("%s lists %d of it", r.Provider, len(here))
	}
	res = here[0]
	for _, o := range own[r.Provider+"/"+h] {
		if o.Name != r.Name {
			return res, false, "record " + o.Name + " names it too"
		}
	}
	if m := machineOf(res, ms); m != "" {
		return res, false, "it is fleet machine " + m
	}
	if res.Kind == "server" && res.Name != r.Name {
		return res, false, fmt.Sprintf("its name at %s is %s, not %s", r.Provider, res.Name, r.Name)
	}
	if res.Kind == "instance" && res.Name != "" && res.Name != r.Name {
		return res, false, fmt.Sprintf("its Name tag is %s, not %s", res.Name, r.Name)
	}
	return res, true, ""
}

// ready says whether res can be returned now: false with no why is a resource still letting go of another the record
// names (it is returned by a later pass); a why is one held by something the record does not name, or by a handle
// that is not returned (stuck), never touched.
func ready(res resource, hs []string, inv inventory, stuck map[string]bool) (bool, string) {
	held := func(by string) (bool, string) {
		if stuck[by] {
			return false, "it is held by " + by + ", which is not returned"
		}
		if slices.Contains(hs, by) {
			return false, ""
		}
		for _, x := range inv.Resources {
			if x.Vendor == res.Vendor && x.ID == by {
				return false, "it is held by " + by + ", which the record does not name"
			}
		}
		return true, "" // what held it is gone
	}
	switch {
	case strings.HasPrefix(res.State, "shutting-down"), strings.HasPrefix(res.State, "deleting"), strings.HasPrefix(res.State, "cancelled"):
		return false, ""
	case res.Kind == "volume" && res.Attached != "", res.Kind == "eip" && res.Attached != "" && !slices.Contains(hs, res.Attached),
		res.Kind == "primary-ip" && res.Attached != "":
		return held(res.Attached)
	case res.Kind == "snapshot":
		for _, x := range inv.Resources {
			if x.Vendor == res.Vendor && x.Kind == "image" && slices.Contains(x.Parts, res.ID) {
				return held(x.ID)
			}
		}
	}
	return true, ""
}

// reap returns every due record's resources, exactly those the record names, and closes the record once none is
// listed. A dry run returns nothing and names what would be. Findings: a handle that cannot be matched exactly, a
// return the vendor refused, a record that could not be closed, and (dry run) each would-be return. Events: each
// record returned, with its final cost.
func (rp reaper) reap(rows []rentedRow, ms []machineRow, at time.Time, dry bool) (fs []finding, events, lines []string) {
	own := owners(rows)
	for _, r := range due(rows, at) {
		hs := handles(r)
		acted := map[string]bool{}
		seen := map[string]bool{}
		add := func(f finding) {
			if !seen[f.Key] {
				seen[f.Key] = true
				fs = append(fs, f)
			}
		}
		for pass := 0; ; pass++ {
			inv := rp.list()
			var present []resource
			blocked := false
			stuck := map[string]bool{}
			for _, h := range hs {
				res, found, why := match(r, h, inv, own, ms)
				if why != "" {
					blocked, stuck[h] = true, true
					add(finding{"unmatched/" + r.Name + "/" + h, fmt.Sprintf("RENTED UNMATCHED %s %s %s: %s; not returned: return it by hand, or fix the record (nova-config rented set %s)", r.Name, r.Provider, h, why, r.Name)})
				} else if found {
					present = append(present, res)
				}
			}
			if len(present) == 0 {
				if !blocked && !dry {
					fs, events = rp.closeOne(r, hs, at, fs, events)
				}
				if !blocked && dry {
					fs = append(fs, finding{"would-return/" + r.Name, fmt.Sprintf("RENTED WOULD-RETURN %s (dry run): nothing it names is listed; the record would be closed", r.Name)})
				}
				break
			}
			if dry {
				for _, res := range present {
					fs = append(fs, finding{"would-return/" + r.Name + "/" + res.ID, fmt.Sprintf("RENTED WOULD-RETURN %s %s %s %s region=%s rate=%s (dry run): its return_by %s is past", r.Name, res.Vendor, res.Kind, res.ID, dash(res.Region), rateText(res), r.ReturnBy)})
				}
				break
			}
			moving := false // something was returned this pass, or is still letting go
			for _, res := range present {
				ok, why := ready(res, hs, inv, stuck)
				if why != "" {
					add(finding{"unmatched/" + r.Name + "/" + res.ID, fmt.Sprintf("RENTED UNMATCHED %s %s %s: %s; not returned: return it by hand, or fix the record (nova-config rented set %s)", r.Name, res.Vendor, res.ID, why, r.Name)})
					continue
				}
				if !ok || acted[res.ID] {
					moving = moving || !ok
					continue
				}
				acted[res.ID] = true
				moving = true
				if err := rp.act(res); err != nil {
					add(finding{"return-failed/" + r.Name + "/" + res.ID, fmt.Sprintf("RENTED RETURN-FAILED %s %s %s %s: %s; the next run tries again", r.Name, res.Vendor, res.Kind, res.ID, oneLine(err.Error()))})
					continue
				}
				lines = append(lines, fmt.Sprintf("RENTED RETURNING %s %s %s %s region=%s", r.Name, res.Vendor, res.Kind, res.ID, dash(res.Region)))
			}
			if pass+1 >= rp.passes || !moving {
				var left []string
				for _, res := range present {
					left = append(left, res.ID)
				}
				lines = append(lines, fmt.Sprintf("RENTED RETURN-PENDING %s still listed: %s; the next run goes on", r.Name, strings.Join(left, ",")))
				break
			}
			rp.sleep(rp.wait)
		}
	}
	return fs, events, lines
}

// closeOne writes the close line of a record none of whose handles is listed any more, and removes it.
func (rp reaper) closeOne(r rentedRow, hs []string, at time.Time, fs []finding, events []string) ([]finding, []string) {
	b := billOf(r, at)
	cost := "unknown"
	if b.Known {
		cost = usd(b.Cost) + " usd"
	}
	line := fmt.Sprintf("returned %s by nova-fleet rented reap at its return_by %s; cost %s over %s", at.UTC().Format(time.RFC3339), r.ReturnBy, cost, hoursMinutes(time.Duration(b.Hours*float64(time.Hour))))
	if err := rp.closeRecord(r, line); err != nil {
		return append(fs, finding{"close-failed/" + r.Name, fmt.Sprintf("RENTED CLOSE-FAILED %s: everything it names is returned, and the record could not be closed: %s; run: nova-config rented set %s --provider_id '' --spot_request '' --resources '' and nova-config rented remove %s", r.Name, oneLine(err.Error()), r.Name, r.Name)}), events
	}
	return fs, append(events, fmt.Sprintf("RENTED RETURNED %s provider=%s handles=%s: %s", r.Name, r.Provider, dash(strings.Join(hs, ",")), line))
}
