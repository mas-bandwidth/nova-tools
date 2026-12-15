package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roundTrip answers a request from fixtures, with no socket.
type roundTrip func(*http.Request) (int, string)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r)
	return &http.Response{StatusCode: code, Status: strconv.Itoa(code) + " " + http.StatusText(code), Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "rented", name))
	require.NoError(t, err)
	return string(b)
}

// vendorFixtures answers the three vendors' listings from testdata/rented: AWS in one region, us-east-1.
func vendorFixtures(t *testing.T, calls *[]string) *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (int, string) {
		switch r.URL.Host {
		case "ec2.us-east-1.amazonaws.com":
			b, _ := io.ReadAll(r.Body)
			q, _ := url.ParseQuery(string(b))
			*calls = append(*calls, "aws "+q.Get("Action"))
			if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/19700101/us-east-1/ec2/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=") {
				return 403, "<Response><Errors><Error><Code>AuthFailure</Code><Message>unsigned</Message></Error></Errors></Response>"
			}
			return 200, fixture(t, "aws-"+q.Get("Action")+".xml")
		case "api.hetzner.cloud":
			*calls = append(*calls, "hetzner "+r.Method+" "+r.URL.Path)
			if r.Header.Get("Authorization") != "Bearer h-token" {
				return 401, `{"error":{"code":"unauthorized"}}`
			}
			return 200, fixture(t, "hetzner"+strings.ReplaceAll(strings.TrimPrefix(r.URL.Path, "/v1"), "/", "-")+".json")
		case "api.latitude.sh":
			*calls = append(*calls, "latitude "+r.Method+" "+r.URL.Path)
			return 200, fixture(t, "latitude-servers.json")
		}
		return 404, "no fixture for " + r.URL.String()
	})}
}

func keys(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

var allKeys = keys(map[string]string{"AWS_ACCESS_KEY_ID": "AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY": "secret", "HETZNER_CLOUD_TOKEN": "h-token", "LATITUDE_API_KEY": "l-key"})

func listed(t *testing.T) inventory {
	var calls []string
	return newVendors(vendorFixtures(t, &calls), allKeys, func() time.Time { return at }).list(context.Background())
}

// The listings read from the vendors' own answers: every billable kind, with its rate where the vendor gives one.
func TestRentedVendorListings(t *testing.T) {
	t.Parallel()
	inv := listed(t)
	assert.Empty(t, inv.Failed)
	assert.Equal(t, map[string]bool{"aws": true, "hetzner": true, "latitude": true}, inv.Vendors)
	got := map[string]resource{}
	for _, r := range inv.Resources {
		got[r.Vendor+"/"+r.ID] = r
	}
	assert.Len(t, got, len(inv.Resources), "no resource twice")
	for _, id := range []string{"aws/i-0bench", "aws/eipalloc-0orphan", "aws/eipalloc-0bench", "aws/vol-0root", "aws/snap-0ami", "aws/ami-0bench", "aws/sfr-0fleet",
		"hetzner/server:101", "hetzner/server:102", "hetzner/primary_ip:201", "hetzner/primary_ip:202", "latitude/server:sv_1"} {
		assert.Contains(t, got, id)
	}
	assert.NotContains(t, got, "aws/i-0dead", "a terminated instance bills nothing")
	eip := got["aws/eipalloc-0orphan"]
	assert.Equal(t, resource{Vendor: "aws", Kind: "eip", ID: "eipalloc-0orphan", Region: "us-east-1", Public: "198.51.100.9", State: "unattached", Rate: 0.005, Currency: "usd", RateKnown: true}, eip)
	assert.Equal(t, "i-0bench", got["aws/vol-0root"].Attached)
	assert.InDelta(t, 0.08*30/730, got["aws/vol-0root"].Rate, 1e-9)
	assert.Equal(t, []string{"snap-0ami"}, got["aws/ami-0bench"].Parts)
	ip := got["hetzner/primary_ip:202"]
	assert.Equal(t, "unassigned", ip.State)
	assert.InDelta(t, 0.0008, ip.Rate, 1e-9)
	assert.Equal(t, "server:101", got["hetzner/primary_ip:201"].Attached)
	assert.InDelta(t, 0.0080, got["hetzner/server:101"].Rate, 1e-9)
}

// A vendor whose key is not given is not listed; a listing that fails is a failure of that vendor (and region).
func TestRentedVendorKeysAndFailures(t *testing.T) {
	t.Parallel()
	var calls []string
	inv := newVendors(vendorFixtures(t, &calls), keys(map[string]string{"HETZNER_CLOUD_TOKEN": "wrong"}), func() time.Time { return at }).list(context.Background())
	assert.Equal(t, map[string]bool{"hetzner": true}, inv.Vendors)
	require.Len(t, inv.Failed, 1)
	assert.Equal(t, "hetzner", inv.Failed[0].Vendor)
	assert.Contains(t, inv.Failed[0].Err.Error(), "401")
	assert.NotContains(t, inv.Failed[0].Err.Error(), "wrong", "a token is never in an error")
	for _, c := range calls {
		assert.True(t, strings.HasPrefix(c, "hetzner GET"), "only reads: %s", c)
	}
}

// AWS's Signature Version 4 test suite, post-x-www-form-urlencoded: the signer gives AWS's own signature.
func TestRentedAWSSignature(t *testing.T) {
	t.Parallel()
	req, err := http.NewRequest(http.MethodPost, "https://example.amazonaws.com/", strings.NewReader("Param1=value1"))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	awsSign(req, "Param1=value1", "us-east-1", "service", "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	assert.Equal(t, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=ff11897932ad3f4e8b18135d722051e5ac45fc38421b1da7b9d196a0fe09473a", req.Header.Get("Authorization"))
}

// guardRows is the record the fixtures are checked against: a bench box with its Elastic IP, a standing bench image,
// a Hetzner box with its primary IP, and a record whose box is gone.
func guardRows() []rentedRow {
	return []rentedRow{
		{Name: "bench-1", Provider: "aws", ProviderID: "i-0bench", Market: "on-demand", Region: "us-east-1", Resources: "eipalloc-0bench", Price: "0.50", PriceFrom: "provider",
			Purpose: "bench", RentedBy: "alice", RentedAt: stamp(-2 * time.Hour), ReturnBy: stamp(-90 * time.Minute)},
		{Name: "bench-image", Provider: "aws", Market: "on-demand", Region: "us-east-1", Resources: "ami-0bench", Standing: "the bench image, kept for the next bench",
			Purpose: "image", RentedBy: "alice", RentedAt: stamp(-48 * time.Hour)},
		{Name: "spill-h", Provider: "hetzner", ProviderID: "101", Resources: "primary_ip:201", Price: "0.0080", PriceFrom: "provider",
			Purpose: "spill", RentedBy: "alice", RentedAt: stamp(-time.Hour), ReturnBy: stamp(3 * time.Hour)},
		{Name: "gone-1", Provider: "aws", ProviderID: "i-0dead", Market: "spot", Region: "us-east-1", Purpose: "old", RentedBy: "alice", RentedAt: stamp(-time.Hour), ReturnBy: stamp(30 * time.Minute)},
		{Name: "fleet-1", Provider: "aws", SpotRequest: "sfr-0fleet", Market: "spot", Region: "us-east-1", Purpose: "fleet", RentedBy: "alice", RentedAt: stamp(-time.Hour), ReturnBy: stamp(20 * time.Hour)},
	}
}

// fleetMachines: hetzner server 102 is the fleet's mail box, and latitude sv_1 a fleet bench.
var fleetMachines = []machineRow{{Name: "mail", Public: "203.0.113.2"}, {Name: "lat-bench"}}

// The check names a box past its return_by and how far, one due soon with the renew command, an orphan Elastic IP and
// an orphan Hetzner primary IP with their rates, and a record whose box is gone; the standing image (and the snapshot
// it is made of), a volume on a named instance, a fleet's instance and the fleet machines are accounted for.
func TestRentedCheckFindings(t *testing.T) {
	t.Parallel()
	inv := listed(t)
	fs, lines := check(guardRows(), fleetMachines, inv, at)
	var got []string
	for _, f := range fs {
		got = append(got, f.Key+" | "+f.Line)
	}
	assert.Equal(t, []string{
		`past/bench-1/1969-12-31T22:46:40Z | RENTED PAST bench-1 provider=aws id=i-0bench overdue=1h30m return_by=1969-12-31T22:46:40Z rate=0.5 usd/h cost=1.00 cost_past_due=0.75 purpose="bench"`,
		`due12h/spill-h/1970-01-01T03:16:40Z | RENTED DUE spill-h provider=hetzner id=101 in=3h00m return_by=1970-01-01T03:16:40Z rate=0.008 usd/h: it is returned then unless renewed: nova-fleet rented renew spill-h --until <time> --why <reason>`,
		`due1h/gone-1/1970-01-01T00:46:40Z | RENTED DUE gone-1 provider=aws id=i-0dead in=0h30m return_by=1970-01-01T00:46:40Z rate=unknown: it is returned then unless renewed: nova-fleet rented renew gone-1 --until <time> --why <reason>`,
		`orphan/aws/eipalloc-0orphan | RENTED ORPHAN aws eip eipalloc-0orphan region=us-east-1 name=- state=unattached rate=0.005 usd/h (3.65 usd/mo) age=-: no record names it; name it in its record (nova-config rented set <name> --resources <ids>) or delete it at aws`,
		`orphan/hetzner/primary_ip:202 | RENTED ORPHAN hetzner primary-ip primary_ip:202 region=fsn1 name=left-ip state=unassigned rate=0.0008 eur/h (0.58 eur/mo) age=24h16m: no record names it; name it in its record (nova-config rented set <name> --resources <ids>) or delete it at hetzner`,
		`gone/gone-1/i-0dead | RENTED GONE gone-1 aws i-0dead region=us-east-1: the record names it and aws lists none; once it is returned, clear it from the record: nova-config rented set gone-1 (--provider_id '' | --spot_request '' | --resources <the rest>)`,
	}, got)
	assert.Equal(t, []string{
		`RENTED STANDING bench-image aws image ami-0bench region=us-east-1 rate=0 usd/h (0.00 usd/mo) reason="the bench image, kept for the next bench"`,
		`RENTED CHECK findings=6 records=5 resources=14 standing=1 vendors=aws,hetzner,latitude at=1970-01-01T00:16:40Z`,
	}, lines)
}

// A record at a vendor whose key was not given is unverified; one whose listing failed is unlisted, never "gone".
func TestRentedCheckUnverifiedAndUnlisted(t *testing.T) {
	t.Parallel()
	inv := inventory{Vendors: map[string]bool{"aws": true}, Failed: []listFailure{{Vendor: "aws", Region: "us-east-1", Err: io.ErrUnexpectedEOF}}}
	rows := []rentedRow{guardRows()[0], guardRows()[2]}
	fs, _ := check(rows, nil, inv, at)
	var keysGot []string
	for _, f := range fs {
		keysGot = append(keysGot, f.Key)
	}
	assert.Equal(t, []string{"past/bench-1/1969-12-31T22:46:40Z", "due12h/spill-h/1970-01-01T03:16:40Z", "unlisted/aws/us-east-1", "unverified/spill-h"}, keysGot)
}

// fakeVendor is a vendor whose listing is a slice the reap's actions change: a returned resource leaves it.
type fakeVendor struct {
	inv    inventory
	acted  []string
	refuse map[string]bool
}

func (f *fakeVendor) list() inventory {
	inv := f.inv
	inv.Resources = append([]resource(nil), f.inv.Resources...)
	return inv
}

func (f *fakeVendor) act(r resource) error {
	f.acted = append(f.acted, r.ID)
	if f.refuse[r.ID] {
		return io.ErrUnexpectedEOF
	}
	var keep []resource
	for _, x := range f.inv.Resources {
		switch {
		case x.ID == r.ID:
		case x.Attached == r.ID && x.Kind != "eip": // a volume or primary IP lets go of a returned box
			x.Attached = ""
			keep = append(keep, x)
		default:
			keep = append(keep, x)
		}
	}
	f.inv.Resources = keep
	return nil
}

func newReaper(f *fakeVendor, closed *[]string) reaper {
	return reaper{list: f.list, act: f.act, sleep: func(time.Duration) {}, passes: reapPasses, wait: reapWait,
		closeRecord: func(r rentedRow, line string) error { *closed = append(*closed, r.Name+": "+line); return nil }}
}

func reapInventory() inventory {
	return inventory{Vendors: map[string]bool{"aws": true, "hetzner": true}, Resources: []resource{
		{Vendor: "aws", Kind: "instance", ID: "i-0bench", Region: "us-east-1", Name: "bench-1", State: "running m7i.large"},
		{Vendor: "aws", Kind: "eip", ID: "eipalloc-0bench", Region: "us-east-1", Attached: "i-0bench", Assoc: "eipassoc-1", State: "attached"},
		{Vendor: "aws", Kind: "volume", ID: "vol-0data", Region: "us-east-1", Attached: "i-0bench", State: "in-use gp3 30GB"},
		{Vendor: "aws", Kind: "eip", ID: "eipalloc-0other", Region: "us-east-1", State: "unattached"},
		{Vendor: "aws", Kind: "image", ID: "ami-0bench", Region: "us-east-1", Parts: []string{"snap-0ami"}},
		{Vendor: "aws", Kind: "snapshot", ID: "snap-0ami", Region: "us-east-1"},
		{Vendor: "hetzner", Kind: "server", ID: "server:101", Region: "fsn1", Name: "spill-h", State: "running"},
		{Vendor: "hetzner", Kind: "primary-ip", ID: "primary_ip:201", Region: "fsn1", Attached: "server:101", State: "assigned"},
	}}
}

// At its return_by a box is returned: the instance, then its Elastic IP and the volume it held, exactly what the record
// names; the record is closed with its final cost. Nothing else is touched.
func TestRentedReapReturnsAtTheDeadline(t *testing.T) {
	t.Parallel()
	f := &fakeVendor{inv: reapInventory()}
	var closed []string
	rows := []rentedRow{guardRows()[0], guardRows()[1]}
	rows[0].Resources = "eipalloc-0bench,vol-0data"
	fs, events, lines := newReaper(f, &closed).reap(rows, nil, at, false)
	assert.Empty(t, fs)
	assert.Equal(t, []string{"i-0bench", "eipalloc-0bench", "vol-0data"}, f.acted, "the instance, its address; the volume once the instance let go of it")
	assert.Equal(t, []string{
		"RENTED RETURNING bench-1 aws instance i-0bench region=us-east-1",
		"RENTED RETURNING bench-1 aws eip eipalloc-0bench region=us-east-1",
		"RENTED RETURNING bench-1 aws volume vol-0data region=us-east-1",
	}, lines)
	assert.Equal(t, []string{"bench-1: returned 1970-01-01T00:16:40Z by nova-fleet rented reap at its return_by 1969-12-31T22:46:40Z; cost 1.00 usd over 2h00m"}, closed)
	assert.Equal(t, []string{"RENTED RETURNED bench-1 provider=aws handles=i-0bench,eipalloc-0bench,vol-0data: returned 1970-01-01T00:16:40Z by nova-fleet rented reap at its return_by 1969-12-31T22:46:40Z; cost 1.00 usd over 2h00m"}, events)
	for _, id := range []string{"eipalloc-0other", "ami-0bench", "snap-0ami", "server:101"} {
		assert.NotContains(t, f.acted, id)
	}
}

// A renewed box (its return_by moved later) is not returned; neither is a standing one, ever.
func TestRentedReapSparesRenewedAndStanding(t *testing.T) {
	t.Parallel()
	f := &fakeVendor{inv: reapInventory()}
	var closed []string
	renewed := guardRows()[0]
	renewed.ReturnBy = stamp(12 * time.Hour)
	standing := guardRows()[1]
	standing.ReturnBy = stamp(-time.Hour) // a standing record is returned by no clock, whatever return_by says
	fs, events, lines := newReaper(f, &closed).reap([]rentedRow{renewed, standing}, nil, at, false)
	assert.Empty(t, fs)
	assert.Empty(t, events)
	assert.Empty(t, lines)
	assert.Empty(t, f.acted)
	assert.Empty(t, closed)
}

// A handle the reap cannot match exactly is alerted on and never touched: a server whose name is not the record's, a
// fleet machine, one another record names; the rest of the record is still returned, and the record is kept.
func TestRentedReapAlertsAndKeepsTheUnmatched(t *testing.T) {
	t.Parallel()
	f := &fakeVendor{inv: reapInventory()}
	f.inv.Resources[6].Name = "someone-elses"
	var closed []string
	h := guardRows()[2]
	h.ReturnBy = stamp(-time.Minute)
	other := guardRows()[0]
	other.Resources = "eipalloc-0other"
	other.ReturnBy = stamp(time.Hour)
	mine := guardRows()[0]
	mine.Name, mine.ProviderID, mine.Resources = "bench-2", "", "eipalloc-0other,eipalloc-0bench"
	mine.ReturnBy = stamp(-time.Minute)
	f.inv.Resources[1].Attached, f.inv.Resources[1].State = "", "unattached"
	fs, events, _ := newReaper(f, &closed).reap([]rentedRow{h, other, mine}, []machineRow{{Name: "mail", Public: "203.0.113.2"}}, at, false)
	var got []string
	for _, x := range fs {
		got = append(got, x.Line)
	}
	assert.Equal(t, []string{
		"RENTED UNMATCHED spill-h hetzner server:101: its name at hetzner is someone-elses, not spill-h; not returned: return it by hand, or fix the record (nova-config rented set spill-h)",
		"RENTED UNMATCHED spill-h hetzner primary_ip:201: it is held by server:101, which is not returned; not returned: return it by hand, or fix the record (nova-config rented set spill-h)",
		"RENTED UNMATCHED bench-2 aws eipalloc-0other: record bench-1 names it too; not returned: return it by hand, or fix the record (nova-config rented set bench-2)",
	}, got)
	assert.Equal(t, []string{"eipalloc-0bench"}, f.acted, "only the one it matched exactly")
	assert.Empty(t, events)
	assert.Empty(t, closed, "a record with an unmatched handle is kept")

	f = &fakeVendor{inv: reapInventory()}
	f.inv.Resources[6].Public = "203.0.113.2"
	fs, _, _ = newReaper(f, &closed).reap([]rentedRow{h}, []machineRow{{Name: "mail", Public: "203.0.113.2"}}, at, false)
	require.NotEmpty(t, fs)
	assert.Contains(t, fs[0].Line, "server:101: it is fleet machine mail")
	assert.Empty(t, f.acted, "a fleet machine is never returned")
}

// A second reap finds nothing more to do: the returned record is gone from the record, and a record whose handles
// are all gone already is closed without an action. A refused return is a finding and the next run tries again.
func TestRentedReapIsIdempotent(t *testing.T) {
	t.Parallel()
	f := &fakeVendor{inv: reapInventory()}
	var closed []string
	r := guardRows()[0]
	rp := newReaper(f, &closed)
	_, _, _ = rp.reap([]rentedRow{r}, nil, at, false)
	acted := len(f.acted)
	fs, events, lines := rp.reap([]rentedRow{r}, nil, at, false) // the record not yet removed: its handles are gone
	assert.Empty(t, fs)
	assert.Empty(t, lines)
	assert.Equal(t, acted, len(f.acted), "nothing returned twice")
	assert.Len(t, events, 1, "closed again: the close is the same write")
	assert.Len(t, closed, 2)
	fs, events, _ = rp.reap(nil, nil, at, false) // removed
	assert.Empty(t, fs)
	assert.Empty(t, events)

	f = &fakeVendor{inv: reapInventory(), refuse: map[string]bool{"i-0bench": true}}
	closed = nil
	fs, _, _ = newReaper(f, &closed).reap([]rentedRow{r}, nil, at, false)
	require.NotEmpty(t, fs)
	assert.Equal(t, "return-failed/bench-1/i-0bench", fs[0].Key)
	assert.Equal(t, []string{"i-0bench", "eipalloc-0bench"}, f.acted, "tried once in a run; the address it named still returned")
	assert.Empty(t, closed)
}

// A dry run returns nothing and names what would be returned.
func TestRentedReapDryRun(t *testing.T) {
	t.Parallel()
	f := &fakeVendor{inv: reapInventory()}
	var closed []string
	fs, events, _ := newReaper(f, &closed).reap([]rentedRow{guardRows()[0]}, nil, at, true)
	assert.Empty(t, f.acted)
	assert.Empty(t, closed)
	assert.Empty(t, events)
	require.Len(t, fs, 2)
	assert.Equal(t, "RENTED WOULD-RETURN bench-1 aws instance i-0bench region=us-east-1 rate=unknown (dry run): its return_by 1969-12-31T22:46:40Z is past", fs[0].Line)
}

// A finding is mailed when first seen, not again within six hours, again after; once gone it is mailed as cleared.
func TestRentedAlertPlan(t *testing.T) {
	t.Parallel()
	a := finding{"orphan/aws/eipalloc-1", "RENTED ORPHAN aws eip eipalloc-1"}
	b := finding{"past/x/t", "RENTED PAST x"}
	st := alertState{Findings: map[string]alertEntry{}}
	dueNow, cleared, st := alertPlan(st, []finding{a}, at)
	assert.Equal(t, []finding{a}, dueNow)
	assert.Empty(t, cleared)
	dueNow, _, st = alertPlan(st, []finding{a, b}, at.Add(time.Hour))
	assert.Equal(t, []finding{b}, dueNow, "a is not mailed again within the window")
	dueNow, _, st = alertPlan(st, []finding{a, b}, at.Add(6*time.Hour))
	assert.Equal(t, []finding{a}, dueNow, "a again after six hours; b not yet")
	dueNow, cleared, st = alertPlan(st, []finding{b}, at.Add(6*time.Hour+30*time.Minute))
	assert.Empty(t, dueNow)
	assert.Equal(t, []alertEntry{{Line: a.Line, First: at, Mailed: at.Add(6 * time.Hour)}}, cleared)
	assert.Equal(t, []string{"past/x/t"}, func() (k []string) {
		for x := range st.Findings {
			k = append(k, x)
		}
		return k
	}())
	mails := alertMails("check", []finding{b}, []string{"RENTED RETURNED y"}, cleared, at)
	require.Len(t, mails, 2)
	assert.Equal(t, "RENTED CHECK: 1 finding(s), 1 returned", mails[0][0])
	assert.True(t, strings.HasPrefix(mails[0][1], "RENTED RETURNED y\nRENTED PAST x\n"))
	assert.Equal(t, "RENTED CHECK CLEARED: 1 finding(s) resolved", mails[1][0])
	assert.Contains(t, mails[1][1], "CLEARED (first seen 1970-01-01T00:16:40Z): RENTED ORPHAN aws eip eipalloc-1\n")
	msg := string(mailMessage("alerts@example.org", []string{"a@example.org", "b@example.org"}, mails[0][0], "x\ny\n", at, "id1"))
	assert.Equal(t, "From: alerts@example.org\r\nTo: a@example.org, b@example.org\r\nSubject: RENTED CHECK: 1 finding(s), 1 returned\r\nDate: Thu, 01 Jan 1970 00:16:40 +0000\r\nMessage-ID: <id1@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\nx\r\ny\r\n", msg)
}

// renew moves return_by later through nova-config and writes who, when and why; it refuses a time not after now, a
// standing record and a record that does not exist.
func TestRentedRenew(t *testing.T) {
	t.Parallel()
	var writes [][]string
	d := rentedDeps{cfg: "/bin/nova-config", getenv: keys(map[string]string{"USER": "alice"}), now: func() time.Time { return at },
		run: func(bin string, args, env []string) (string, string, int) {
			if args[0] == "rented" && args[1] == "list" {
				return `{"items":[{"fields":{"name":"bench-1","provider":"aws","return_by":"1970-01-01T00:20:00Z"}},{"fields":{"name":"img","provider":"aws","standing":"kept"}}]}`, "", 0
			}
			writes = append(writes, args)
			return "", "", 0
		}}
	var o, e bytes.Buffer
	assert.Equal(t, 0, runRentedRenew(d, []string{"bench-1", "--until", "+12h", "--why", "the load test runs overnight"}, &o, &e), e.String())
	assert.Equal(t, "RENTED RENEWED bench-1 return_by=1970-01-01T12:16:40Z was=1970-01-01T00:20:00Z by=alice why=\"the load test runs overnight\"\n", o.String())
	assert.Equal(t, [][]string{{"rented", "set", "bench-1", "--return_by", "1970-01-01T12:16:40Z", "--renewal", "alice at 1970-01-01T00:16:40Z: the load test runs overnight (return_by 1970-01-01T00:20:00Z -> 1970-01-01T12:16:40Z)", "--actor", "alice", "--reason", "renewed: the load test runs overnight"}}, writes)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"bench-1", "--until", "1970-01-01T00:00:00Z", "--why", "x"}, "is not after now"},
		{[]string{"img", "--until", "+1h", "--why", "x"}, "img is standing (kept)"},
		{[]string{"nope", "--until", "+1h", "--why", "x"}, "no rented record nope"},
		{[]string{"bench-1", "--until", "+1h"}, "want <name> --until"},
		{[]string{"bench-1", "--until", "tomorrow", "--why", "x"}, `--until "tomorrow"`},
	} {
		o.Reset()
		e.Reset()
		assert.Equal(t, 2, runRentedRenew(d, c.args, &o, &e), "%v", c.args)
		assert.Contains(t, e.String(), c.want, "%v", c.args)
	}
	assert.Len(t, writes, 1, "a refused renew writes nothing")
}

// A skipped AWS region is a line, never a finding, and a record there is not matched (so never reaped).
func TestRentedAWSSkipRegion(t *testing.T) {
	t.Parallel()
	var calls []string
	v := newVendors(vendorFixtures(t, &calls), allKeys, func() time.Time { return at })
	v.awsSkip = map[string]bool{"us-east-1": true}
	inv := v.list(context.Background())
	for _, c := range calls {
		assert.NotEqual(t, "aws DescribeInstances", c, "a skipped region is not listed")
	}
	fs, lines := check([]rentedRow{guardRows()[0]}, nil, inv, at)
	assert.Contains(t, lines, "RENTED SKIPPED aws region=us-east-1: not listed (--aws-skip-region); nothing there is proven clean")
	for _, f := range fs {
		assert.NotContains(t, f.Key, "gone/", "a handle in a skipped region is not gone")
		assert.NotContains(t, f.Key, "unlisted/")
	}
	_, found, why := match(guardRows()[0], "i-0bench", inv, owners(guardRows()), nil)
	assert.False(t, found)
	assert.Equal(t, "the listing at aws us-east-1 failed (skipped)", why)
}
