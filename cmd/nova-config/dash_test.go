package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateGolden = flag.Bool("update", false, "rewrite the dashboard's golden files")

// t0 is the tests' clock: 1000 seconds into a month, so the month's spend starts at the month's first second.
var t0 = time.Date(2026, 3, 1, 0, 16, 40, 0, time.UTC)

// secret is planted in every field a page must not show; no answer may carry it.
const secret = "PLANTED-SECRET"

// dashFleet is a store with every kind the pages read: worker machines, managed hosts, services with and without
// a url, rented boxes, and the month's history of a returned box. Every field no page shows holds secret.
func dashFleet(t *testing.T) *fake {
	t.Helper()
	st := newFake()
	add := func(kind, name string, f map[string]string) {
		st.rows[kind][name] = Row{Name: name, F: f, Created: "2026-01-01T00:00:00Z", Updated: "2026-01-01T00:00:00Z"}
	}
	hidden := map[string]string{"user": secret, "note": secret, "runner_env": `{"TOKEN":"` + secret + `"}`, "runner_deploy_keys": "https://github.com/org-a/x.git=" + secret, "routes": "", "windows_admin_runners": ""}
	machine := func(name string, f map[string]string) {
		row := map[string]string{"address": name + ".tail", "public": "", "os": "linux", "arch": "amd64", "cores": "16", "roles": "bench,runner", "runners": "0", "runner_scopes": "", "windows_runners": ""}
		for k, v := range hidden {
			row[k] = v
		}
		for k, v := range f {
			row[k] = v
		}
		add("machine", name, row)
	}
	machine("bench-1", map[string]string{"runner_scopes": "https://github.com/org-a=2:gpu,https://github.com/org-a/tool=1,https://github.com/org-b/app=3:x+y@nightly/x"})
	machine("bench-2", map[string]string{"os": "darwin", "arch": "arm64", "cores": "", "roles": "bench", "runners": "4"})
	machine("bench-3", map[string]string{"windows_runners": "https://github.com/org-a=2:win"})
	machine("edge-1", map[string]string{"roles": "", "public": "198.51.100.7", "cores": "2"})
	service := func(name, machine, url, aliases, desc string) {
		add("service", name, map[string]string{"machine": machine, "argv": `["/bin/serve","--key","` + secret + `"]`, "seat": secret, "keys": "KEY_" + "X", "env": `{"PASS":"` + secret + `"}`, "log": "/" + secret,
			"every": "0", "keepalive": "true", "enabled": "true", "url": url, "aliases": aliases, "description": desc})
	}
	service("worker", "bench-1", "", "", "")
	service("forge", "edge-1", "https://git.example.org/", "code.example.org", "the forge: repositories and reviews")
	service("board", "bench-2", "https://board.example.org/", "", "the sprint board")
	rented := func(name string, f map[string]string) {
		row := map[string]string{"provider": "aws", "provider_id": "i-" + secret, "market": "spot", "spot_request": "sir-" + secret, "address": secret, "user": secret, "price_from": "provider", "purpose": secret, "rented_by": "ops"}
		for k, v := range f {
			row[k] = v
		}
		add("rented", name, row)
	}
	rented("spot-1", map[string]string{"price": "0.3144", "rented_at": "2026-02-28T00:00:00Z", "return_by": "2026-03-02T00:00:00Z"})
	rented("spot-2", map[string]string{"price": "1.5", "rented_at": "2026-03-01T00:00:00Z", "return_by": "2026-03-01T00:10:00Z"})
	rented("box-3", map[string]string{"provider": "latitude", "market": "", "price": "", "rented_at": "2026-03-01T00:00:00Z", "return_by": ""})
	// a box returned this month: rented the month before at 2.0 an hour, removed 500 s into the month
	st.history = append(st.history, change{kind: "rented", name: "gone-1", op: "remove", actor: "ops", before: map[string]string{"price": "2.0", "rented_at": "2026-02-20T00:00:00Z", "purpose": secret}})
	return st
}

// dashHealthText is a saved health play run: a healthy machine with its disk report and housekeeping, one whose
// disk is over the warning line, and one the run could not reach.
const dashHealthText = `ok: [bench-1] => {
    "msg": "HEALTH bench-1 journal=persistent panic=10 ssh_oom=0 slice_max=1000 user_memlock=1 | DISK bench-1 root=45% home=81% swap=0%"
}
ok: [bench-1] => {
    "msg": "HOUSEKEEPING bench-1 last run at 2026-02-28 18:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-02-28 18:00:09 UTC"
}
fatal: [bench-2]: FAILED! => {"assertion": "health_wrong | length == 0", "changed": false, "evaluated_to": false, "msg": "HEALTH FAIL bench-2: DISK-WARN bench-2 root=96% swap=0% over 80%: root"}
ok: [bench-2] => {
    "msg": "HEALTH bench-2 journal=persistent | DISK-CRIT bench-2 root=96% swap=0% at or over 95%: root"
}
fatal: [bench-3]: UNREACHABLE! => {"changed": false, "msg": "Failed to connect to the host via ssh", "unreachable": true}
`

// plantedHealth is health lines whose free text holds secret: a HEALTH FAIL with sshd's own words and a reason the
// play never writes, and a HOUSEKEEPING line with a path in it. No page may carry any of it.
const plantedHealth = `fatal: [bench-3]: FAILED! => {"msg": "HEALTH FAIL bench-3: sshd -t refuses the live config: /etc/ssh/` + secret + ` line 3; token=` + secret + `; journal not persistent"}
ok: [bench-3] => {
    "msg": "HOUSEKEEPING bench-3 last run at 2026-02-28 18:00:00 UTC (timer): removed 1 (1.0 GiB) from /home/` + secret + `, ended 2026-02-28 18:00:09 UTC"
}
ok: [edge-1] => {
    "msg": "HOUSEKEEPING edge-1 ` + secret + `"
}
`

// dashPeersText is a saved `tailscale status --json`. bench-1 wrote it (Self, online whatever its own Online says,
// named by its DNSName though its HostName differs), and an old offline node shares its name. Bench-2 is offline,
// its DNSName in mixed case and its LastSeen given with an offset, beside an older offline node of the same name
// whose LastSeen sorts later as text. edge-1 is online under the HostName "localhost". bench-3 is offline with a
// LastSeen that is not a time. A device whose HostName is "bench-3" but whose DNSName is another name names nothing.
// Every other field holds secret, and a peer no machine is named after carries secret in its HostName.
const dashPeersText = `{
  "Self": {"HostName": "studio-x", "DNSName": "bench-1.tail.ts.net.", "Online": false, "LastSeen": "0001-01-01T00:00:00Z",
    "PublicKey": "nodekey:` + secret + `", "TailscaleIPs": ["` + secret + `"]},
  "User": {"1": {"LoginName": "` + secret + `"}},
  "Peer": {
    "nodekey:a": {"HostName": "x", "DNSName": "Bench-2.tail.ts.net.", "Online": false, "LastSeen": "2026-03-01T00:40:00+00:30"},
    "nodekey:b": {"HostName": "localhost", "DNSName": "edge-1.tail.ts.net.", "Online": true, "LastSeen": "0001-01-01T00:00:00Z"},
    "nodekey:c": {"HostName": "bench-2", "DNSName": "bench-2.tail.ts.net.", "Online": false, "LastSeen": "2026-03-01T00:50:00+01:00"},
    "nodekey:d": {"HostName": "studio-x", "DNSName": "bench-1.tail.ts.net.", "Online": false, "LastSeen": "2026-02-15T00:00:00Z"},
    "nodekey:e": {"HostName": "bench-3", "DNSName": "phone.tail.ts.net.", "Online": true},
    "nodekey:f": {"HostName": "x", "DNSName": "bench-3.tail.ts.net.", "Online": false, "LastSeen": "` + secret + `"},
    "nodekey:g": {"HostName": "` + secret + `", "DNSName": "", "Online": true, "TailscaleIPs": ["` + secret + `"]}
  }
}`

// fakeProber answers HEADs from a fixed table and counts them.
type fakeProber struct {
	mu    sync.Mutex
	codes map[string]int
	heads int
}

func (p *fakeProber) Head(_ context.Context, url string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.heads++
	return p.codes[url]
}

// dashRig is a cache over dashFleet with a fake prober, a fixed health file, and a count of the store's opens.
type dashRig struct {
	st    *fake
	probe *fakeProber
	opens int
	c     *dashCache
}

func newDashRig(t *testing.T) *dashRig {
	r := &dashRig{st: dashFleet(t), probe: &fakeProber{codes: map[string]int{"https://git.example.org/": 200, "https://board.example.org/": 502}}}
	src := dashSource{
		open: func(context.Context) (Store, error) {
			r.opens++
			if r.st.failure != nil {
				return nil, r.st.failure
			}
			return r.st, nil
		},
		readHealth: func() (string, time.Time, error) {
			return dashHealthText + plantedHealth, t0.Add(-25 * time.Minute), nil
		},
		readPeers: func() (string, time.Time, error) { return dashPeersText, t0.Add(-30 * time.Second), nil },
		probe:     r.probe,
		ceiling:   100000,
	}
	r.c = newDashCache(src, 10*time.Second)
	return r
}

// History of the fake stamps every write 2026-01-02; the month's history is the rented change dashFleet planted, at
// 500 seconds into the month.
func monthHistory(st *fake) []HistoryEntry {
	var out []HistoryEntry
	for _, c := range st.history {
		out = append(out, HistoryEntry{At: "2026-03-01T00:08:20Z", Kind: c.kind, Name: c.name, Op: c.op, Before: c.before, After: c.after})
	}
	return out
}

func TestFleetViewIsTheGolden(t *testing.T) {
	t.Parallel()
	st := dashFleet(t)
	rows := func(k string) []Row {
		r, err := st.List(context.Background(), kinds[k])
		require.NoError(t, err)
		return r
	}
	health := parseHealth(dashHealthText, t0.Add(-25*time.Minute))
	v := buildFleet(rows("machine"), rows("service"), rows("rented"), monthHistory(st), true, health, mustPeers(t, dashPeersText, t0.Add(-30*time.Second)), 100000, t0)
	golden(t, "fleet.json", v)
	sv := buildServices(rows("service"), map[string]int{"https://git.example.org/": 200, "https://board.example.org/": 502}, true, t0)
	golden(t, "services.json", sv)
}

// golden compares v, as indented JSON, with testdata/dash/<name>; -update rewrites it.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	path := filepath.Join("testdata", "dash", name)
	if *updateGolden {
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "%s (go test ./cmd/nova-config -run Golden -update rewrites it)", path)
}

func TestFleetViewShowsOnlyItsFields(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	r.c.step(context.Background(), t0)
	r.c.handler("fleet", func() time.Time { return t0 }).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/fleet", nil))
	r.c.step(context.Background(), t0.Add(dashProbeEvery))
	r.c.rounds.Wait()
	for _, which := range []string{"fleet", "index"} {
		for _, path := range []string{"/api/fleet", "/api/services", "/"} {
			rec := httptest.NewRecorder()
			r.c.handler(which, func() time.Time { return t0 }).ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
			assert.NotContains(t, rec.Body.String(), secret, "%s %s", which, path)
			assert.NotContains(t, rec.Body.String(), "KEY_X", "%s %s", which, path)
			assert.NotContains(t, rec.Body.String(), "198.51.100.7", "%s %s: a public address", which, path)
		}
	}
}

func TestMonthSpend(t *testing.T) {
	t.Parallel()
	st := dashFleet(t)
	rows, err := st.List(context.Background(), kinds["rented"])
	require.NoError(t, err)
	per, total := monthSpend(rows, monthHistory(st), t0)
	// spot-1 bills from the month's start (it was rented before it): 1000 s at 0.3144; spot-2 1000 s at 1.5; box-3
	// has no price; gone-1 billed 2.0 for the 500 s of this month before its record was removed.
	assert.Equal(t, int64(3144*1000), per["spot-1"])
	assert.Equal(t, int64(15000*1000), per["spot-2"])
	assert.Equal(t, int64(0), per["box-3"])
	assert.Equal(t, int64(3144*1000+15000*1000+20000*500), total)
	assert.Equal(t, int64(79), cents(total), "0.7818 dollars, rounded up to the cent")
	for _, c := range []struct {
		in   string
		want int64
		ok   bool
	}{{"0.3144", 3144, true}, {"1.5", 15000, true}, {"12", 120000, true}, {"", 0, false}, {"1.23456", 0, false}, {"-1", 0, false}} {
		got, ok := tenThousandths(c.in)
		assert.Equal(t, c.ok, ok, c.in)
		if ok {
			assert.Equal(t, c.want, got, c.in)
		}
	}
}

func TestMonthSpendIgnoresOtherMonthsAndKinds(t *testing.T) {
	t.Parallel()
	before := map[string]string{"price": "1", "rented_at": "2026-01-01T00:00:00Z"}
	hist := []HistoryEntry{
		{At: "2026-02-27T00:00:00Z", Kind: "rented", Op: "remove", Before: before},  // last month
		{At: "2026-03-01T00:01:00Z", Kind: "rented", Op: "set", Before: before},     // not a return
		{At: "2026-03-01T00:01:00Z", Kind: "machine", Op: "remove", Before: before}, // not a box
		{At: "not a time", Kind: "rented", Op: "remove", Before: before},
	}
	_, total := monthSpend(nil, hist, t0)
	assert.Zero(t, total)
}

func TestParseHealth(t *testing.T) {
	t.Parallel()
	h := parseHealth(dashHealthText, t0)
	assert.Equal(t, hostHealth{State: "ok", Disk: "root=45% home=81% swap=0%", DiskMax: 81,
		Clean: "last run at 2026-02-28 18:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-02-28 18:00:09 UTC", CleanAt: time.Date(2026, 2, 28, 18, 0, 0, 0, time.UTC)}, h.Hosts["bench-1"])
	assert.Equal(t, "fail", h.Hosts["bench-2"].State, "a HEALTH line after the failure does not make it ok")
	assert.Equal(t, "DISK-WARN bench-2 root=96% swap=0% over 80%: root", h.Hosts["bench-2"].Why)
	assert.Equal(t, 96, h.Hosts["bench-2"].DiskMax)
	assert.Equal(t, "unreachable", h.Hosts["bench-3"].State)
	assert.Len(t, h.Hosts, 3)
	assert.Empty(t, parseHealth("nothing here\nok: [x] => {}", t0).Hosts)
}

// A HEALTH FAIL reason and a HOUSEKEEPING body reach a page only in the grammar the health play writes them.
func TestHealthLinesAreReadToTheirGrammar(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"DISK-WARN bench-2 root=96% swap=0% over 80%: root", "DISK-WARN bench-2 root=96% swap=0% over 80%: root"},
		{"DISK-CRIT b-1 root=97% home=99% at or over 95%: root, home", "DISK-CRIT b-1 root=97% home=99% at or over 95%: root, home"},
		{"journal not persistent", "journal not persistent"},
		{"kernel.panic is not 10", "kernel.panic is not 10"},
		{"the user slice has no MemoryMax", "the user slice has no MemoryMax"},
		{"nova-sshd's binary is missing", "nova-sshd's binary is missing"},
		{"the recovery sshd is not ready", "the recovery sshd is not ready"},
		{"sshd -t refuses the live config: /etc/ssh/x line 2: Bad key " + secret, "sshd -t refuses the live config"},
		{"the crypto drop-in is set aside as /etc/ssh/00-nova-crypto.conf.disabled (run: nova-fleet sshd -- -l b)", "the crypto drop-in is set aside as /etc/ssh/00-nova-crypto.conf.disabled"},
		{"DISK-WARN bench-2 root=96% " + secret, "another reason (read the health run)"},
		{"journal not persistent " + secret, "another reason (read the health run)"},
		{"bus entries dropped: 2 in the last 2h (run: nova-bus dropped)", "bus entries dropped: 2 in the last 2h (run: nova-bus dropped)"},
		{"bus entries dropped: 2 in the last 2h (run: nova-bus dropped) " + secret, "another reason (read the health run)"},
		{"the bus was not read (run: nova-bus dropped)", "the bus was not read (run: nova-bus dropped)"},
	} {
		assert.Equal(t, c.want, healthReason(c.in), "reason %q", c.in)
	}
	for _, c := range []struct{ in, want string }{
		{"last run at 2026-02-28 18:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-02-28 18:00:09 UTC", "last run at 2026-02-28 18:00:00 UTC (timer): removed 2 (3.0 GiB), ended 2026-02-28 18:00:09 UTC"},
		{"running since 2026-12-11 18:20:08 UTC (timer)", "running since 2026-12-11 18:20:08 UTC (timer)"},
		{"last run at 2026-02-28 18:00:00 UTC (timer): removed 1 (1.0 GiB) from /home/" + secret + ", ended 2026-02-28 18:00:09 UTC", "last run at 2026-02-28 18:00:00 UTC (timer): removed 1 (1.0 GiB), ended 2026-02-28 18:00:09 UTC"},
		{"none: no /home/nova/.nexus/server/housekeeping.status", "none"},
		{secret, "unrecognised (read the health run)"},
		{"last run at yesterday " + secret, "unrecognised (read the health run)"},
	} {
		assert.Equal(t, c.want, housekeepingNote(c.in), "housekeeping %q", c.in)
	}
}

// blockedProber holds every probe until release closes, as a fleet whose probes all wait out their limit.
type blockedProber struct{ release chan struct{} }

func (p blockedProber) Head(ctx context.Context, _ string) int { <-p.release; return 0 }

// A probe round runs off the loop: while one is stuck, store reads go on each every, /healthz stays fresh, and no
// second round starts beside it.
func TestAStuckProbeRoundHoldsUpNoRead(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	p := blockedProber{release: make(chan struct{})}
	r.c.src.probe = p
	ctx := context.Background()
	r.c.step(ctx, t0)
	for s := range 3 * 60 {
		at := t0.Add(time.Duration(s) * time.Second)
		r.c.handler("fleet", func() time.Time { return at }).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/fleet", nil))
		r.c.step(ctx, at)
	}
	assert.Equal(t, 1+17, r.opens, "three minutes of steps with the probes stuck: one read per 10 s")
	rec := httptest.NewRecorder()
	end := t0.Add(3 * time.Minute)
	r.c.handler("fleet", func() time.Time { return end }).ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	close(p.release)
	r.c.rounds.Wait()
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	assert.True(t, r.c.probed)
	assert.False(t, r.c.probing)
}

func mustPeers(t *testing.T, text string, at time.Time) peersFile {
	t.Helper()
	p, err := parsePeers(text, at)
	require.NoError(t, err)
	return p
}

// A machine's online state is its tailnet peer's in a peers file under two minutes old: matched by HostName or the
// first label of DNSName, without case; the file's own machine (Self) is online; an offline peer carries its last
// contact; a machine no peer names, or any machine when the file is stale or absent, is unknown ("").
func TestPeersFileSetsOnline(t *testing.T) {
	t.Parallel()
	st := dashFleet(t)
	machines, err := st.List(context.Background(), kinds["machine"])
	require.NoError(t, err)
	type seen struct{ online, last string }
	states := func(v fleetView) map[string]seen {
		out := map[string]seen{}
		for _, m := range v.Machines {
			out[m.Name] = seen{m.Online, m.LastSeen}
		}
		for _, m := range v.Managed {
			out[m.Name] = seen{m.Online, m.LastSeen}
		}
		return out
	}
	fresh := map[string]seen{"bench-1": {"online", ""}, "bench-2": {"offline", "2026-03-01T00:10:00Z"}, "bench-3": {"offline", ""}, "edge-1": {"online", ""}}
	unknown := map[string]seen{"bench-1": {}, "bench-2": {}, "bench-3": {}, "edge-1": {}}
	for _, c := range []struct {
		name  string
		peers peersFile
		want  map[string]seen
		err   string
	}{
		{"fresh", mustPeers(t, dashPeersText, t0.Add(-30*time.Second)), fresh, ""},
		{"two minutes old is fresh", mustPeers(t, dashPeersText, t0.Add(-dashPeersStale)), fresh, ""},
		{"stale", mustPeers(t, dashPeersText, t0.Add(-dashPeersStale-time.Second)), unknown, "the peers file is stale (written 2026-03-01T00:14:39Z)"},
		{"no peers file", peersFile{}, unknown, ""},
		{"no peer names them", mustPeers(t, `{"Peer": {"k": {"HostName": "bench-1x", "DNSName": "", "Online": true}}}`, t0), unknown, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := buildFleet(machines, nil, nil, nil, true, healthFile{}, c.peers, 0, t0)
			assert.Equal(t, c.want, states(v))
			if c.err == "" {
				assert.Empty(t, v.Error)
			} else {
				assert.Contains(t, v.Error, c.err)
			}
		})
	}
	_, err = parsePeers(`{"Self": "`+secret+`"`, t0)
	assert.EqualError(t, err, "the peers file is not tailscale status JSON", "no text of the file in the error")
	solo := mustPeers(t, `{"Peer": {"k": {"HostName": "Solo", "DNSName": "", "Online": true}}}`, t0)
	assert.Equal(t, map[string]peerState{"solo": {Online: true}}, solo.Hosts, "a peer with no DNSName is named by its HostName")
}

// The loop reads the peers file with the store: the page shows the peers' states, and a peers file that will not
// parse keeps the last good one and says so.
func TestDashLoopReadsThePeersFile(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	ctx := context.Background()
	r.c.step(ctx, t0)
	var env struct{ Data fleetView }
	fleet := func(at time.Time) fleetView {
		rec := httptest.NewRecorder()
		r.c.handler("fleet", func() time.Time { return at }).ServeHTTP(rec, httptest.NewRequest("GET", "/api/fleet", nil))
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		return env.Data
	}
	v := fleet(t0)
	assert.Equal(t, "online", v.Machines[0].Online, "bench-1")
	assert.Equal(t, "2026-03-01T00:16:10Z", v.PeersAt)
	r.c.src.readPeers = func() (string, time.Time, error) { return "{", t0, nil }
	r.c.step(ctx, t0.Add(10*time.Second))
	v = fleet(t0.Add(10 * time.Second))
	assert.Contains(t, v.Error, "the peers file read failed: the peers file is not tailscale status JSON")
	assert.Equal(t, "online", v.Machines[0].Online, "the last good peers file stays")
}

func TestScopeCounts(t *testing.T) {
	t.Parallel()
	keys, counts, lines := scopeCounts("https://github.com/org-a=2:gpu,https://github.com/org-a/tool=1,https://github.com/org-a=3,broken,https://github.com/org-b=x")
	assert.Equal(t, []string{"org-a", "org-a/tool"}, keys)
	assert.Equal(t, map[string]int{"org-a": 5, "org-a/tool": 1}, counts)
	assert.Equal(t, []string{"org-a 2:gpu", "org-a/tool 1", "org-a 3"}, lines)
}

func TestServicesViewBeforeTheFirstCheck(t *testing.T) {
	t.Parallel()
	st := dashFleet(t)
	rows, err := st.List(context.Background(), kinds["service"])
	require.NoError(t, err)
	v := buildServices(rows, nil, false, t0)
	require.Len(t, v.Services, 2, "a service with no url is not on the index")
	for _, s := range v.Services {
		assert.Empty(t, s.Status, "%s: no status before the first check", s.Name)
	}
}

// The loop reads nothing while nobody looks, reads at most once per every and probes at most once per
// dashProbeEvery while someone does, and keeps the last rows when a read fails.
func TestDashLoopIsBoundedAndIdle(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	ctx := context.Background()
	ask := func(at time.Time) {
		r.c.handler("fleet", func() time.Time { return at }).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/fleet", nil))
	}
	require.True(t, r.c.step(ctx, t0), "the first step loads")
	assert.Equal(t, 1, r.opens)
	assert.Zero(t, r.probe.heads, "no probe before anyone looks")
	for s := 1; s <= 120; s++ {
		assert.False(t, r.c.step(ctx, t0.Add(time.Duration(s)*time.Second)), "idle: second %d reads nothing", s)
	}
	assert.Equal(t, 1, r.opens)
	at := t0.Add(200 * time.Second)
	ask(at)
	for s := range 30 {
		r.c.step(ctx, at.Add(time.Duration(s)*time.Second))
	}
	r.c.rounds.Wait()
	assert.Equal(t, 1+3, r.opens, "30 s of steps while looked at: one read per 10 s")
	assert.Equal(t, 2, r.probe.heads, "one HEAD per service url")
	ask(at.Add(dashProbeEvery))
	r.c.step(ctx, at.Add(dashProbeEvery))
	r.c.rounds.Wait()
	assert.Equal(t, 4, r.probe.heads, "the next round a minute on")
	assert.False(t, r.c.step(ctx, at.Add(dashIdle+dashProbeEvery)), "a minute after the last ask the loop is idle again")

	r.st.failure = errors.New("connection refused")
	ask(at.Add(time.Hour))
	r.c.step(ctx, at.Add(time.Hour))
	var env struct {
		OK   bool
		Data fleetView
	}
	rec := httptest.NewRecorder()
	r.c.handler("fleet", func() time.Time { return at.Add(time.Hour) }).ServeHTTP(rec, httptest.NewRequest("GET", "/api/fleet", nil))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	assert.False(t, env.OK)
	assert.Contains(t, env.Data.Error, "the store read failed: connection refused")
	assert.Len(t, env.Data.Machines, 3, "the last rows stay on the page")
}

func TestDashHandler(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	r.c.step(context.Background(), t0)
	now := func() time.Time { return t0 }
	for _, c := range []struct {
		which, method, path, accept string
		code                        int
		ctype                       string
	}{
		{"fleet", "GET", "/", "", 200, "text/html; charset=utf-8"},
		{"fleet", "HEAD", "/", "", 200, "text/html; charset=utf-8"},
		{"fleet", "GET", "/api/fleet", "", 200, "application/json"},
		{"fleet", "GET", "/api/fleet", "gzip, deflate", 200, "application/json"},
		{"fleet", "GET", "/api/services", "", 404, ""},
		{"index", "GET", "/api/services", "", 200, "application/json"},
		{"index", "GET", "/api/fleet", "", 404, ""},
		{"fleet", "POST", "/api/fleet", "", 405, ""},
		{"fleet", "PUT", "/", "", 405, ""},
		{"fleet", "GET", "/dash.js", "", 200, "text/javascript; charset=utf-8"},
		{"fleet", "GET", "/nunito-800.woff2", "", 200, "font/woff2"},
		{"fleet", "GET", "/OFL.txt", "", 200, "text/plain; charset=utf-8"},
		{"fleet", "GET", "/logo-robot-192.png", "", 200, "image/png"},
		{"fleet", "GET", "/dash.css", "", 404, ""},
		{"fleet", "GET", "/fleet.html", "", 404, ""},
		{"fleet", "GET", "/healthz", "", 200, ""},
	} {
		t.Run(c.which+" "+c.method+" "+c.path+" "+c.accept, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			if c.accept != "" {
				req.Header.Set("Accept-Encoding", c.accept)
			}
			rec := httptest.NewRecorder()
			r.c.handler(c.which, now).ServeHTTP(rec, req)
			assert.Equal(t, c.code, rec.Code)
			assert.Equal(t, "no-store, max-age=0", rec.Header().Get("Cache-Control"))
			if c.ctype != "" {
				assert.Equal(t, c.ctype, rec.Header().Get("Content-Type"))
			}
			if c.accept != "" {
				assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
				z, err := gzip.NewReader(rec.Body)
				require.NoError(t, err)
				body, err := io.ReadAll(z)
				require.NoError(t, err)
				assert.True(t, json.Valid(body))
			}
		})
	}
}

func TestHealthzSaysStale(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	r.c.step(context.Background(), t0)
	at := t0.Add(time.Hour)
	r.c.handler("fleet", func() time.Time { return at }).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/fleet", nil))
	r.st.failure = errors.New("down")
	r.c.step(context.Background(), at)
	rec := httptest.NewRecorder()
	r.c.handler("fleet", func() time.Time { return at }).ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, "looked at, and the last good read an hour old")
}

// The pages' structure: every element with an id or a class, in order, from the served page (the shared style sheet
// in place, the script versioned). A change to the markup changes testdata/dash/<page>.structure.
func TestPagesStructureIsTheGolden(t *testing.T) {
	t.Parallel()
	tag := regexp.MustCompile(`<([a-z0-9]+)((?:\s+[a-z-]+(?:="[^"]*")?)*)\s*/?>`)
	attr := regexp.MustCompile(`\s(id|class|data-page|src|href)="([^"]*)"`)
	for _, page := range []string{"fleet", "index"} {
		t.Run(page, func(t *testing.T) {
			rec := httptest.NewRecorder()
			newDashRig(t).c.handler(page, func() time.Time { return t0 }).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
			body := rec.Body.String()
			assert.NotContains(t, body, "<!--CSS-->", "the style sheet is put in its place")
			assert.Contains(t, body, `src="dash.js?v=`+dashBuild+`"`)
			assert.Contains(t, body, "--bg: #0d0f12;", "the sprint page's tokens")
			var b strings.Builder
			for _, m := range tag.FindAllStringSubmatch(strings.SplitN(body, "</style>", 3)[2], -1) {
				var attrs []string
				for _, a := range attr.FindAllStringSubmatch(m[2], -1) {
					attrs = append(attrs, a[1]+"="+strings.ReplaceAll(a[2], dashBuild, "BUILD"))
				}
				b.WriteString(m[1] + " " + strings.Join(attrs, " ") + "\n")
			}
			path := filepath.Join("testdata", "dash", page+".structure")
			if *updateGolden {
				require.NoError(t, os.WriteFile(path, []byte(b.String()), 0o644))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(want), b.String(), "%s (-update rewrites it)", path)
		})
	}
}

func TestDashRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		env  map[string]string
		want []string
	}{
		{[]string{}, nil, []string{"wants --listen <addr> or --index-listen <addr>"}},
		{[]string{"--listen", "127.0.0.1:0", "--every", "1s", "--month-ceiling", "-5", "extra"}, nil, []string{"takes no arguments", "--every 1s: want at least 2s", "--month-ceiling: want whole US dollars"}},
		{[]string{"--listen", "127.0.0.1:0"}, map[string]string{}, []string{"no store: set NOVA_PG_DSN"}},
		{[]string{"--listen", "127.0.0.1:0", "--bogus"}, nil, []string{"unknown flag --bogus"}},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			h := newHarness()
			if c.env != nil {
				h.env = c.env
			}
			code, out, errs := h.run(t, append([]string{"dash"}, c.args...)...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Equal(t, 1, strings.Count(errs, "\n"), "one line")
			assert.True(t, strings.HasPrefix(errs, "nova-config dash: "), errs)
			assert.True(t, strings.HasSuffix(errs, "; run: nova-config dash -h\n"), errs)
			for _, w := range c.want {
				assert.Contains(t, errs, w)
			}
		})
	}
	h := newHarness()
	assert.Contains(t, h.ok(t, "dash", "-h"), "usage: nova-config dash [--listen <addr>]")
	assert.Contains(t, h.ok(t, "help"), "nova-config dash [--listen <addr>]")
}

// A store that cannot be read is refused before anything listens.
func TestServeDashRefusesAnUnreadableStore(t *testing.T) {
	t.Parallel()
	r := newDashRig(t)
	r.st.failure = errors.New("password authentication failed")
	var out bytes.Buffer
	err := serveDash(context.Background(), r.c.src, 10*time.Second, "127.0.0.1:0", "", func() time.Time { return t0 }, &out)
	var ref refusal
	require.ErrorAs(t, err, &ref)
	assert.Contains(t, err.Error(), "password authentication failed; run: nova-config machine list")
	assert.Empty(t, out.String(), "nothing listened")
}

func TestServiceIndexFieldsRefuseWhatTheStoreWould(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	for _, c := range []struct{ flag, value, want string }{
		{"--url", "ftp://x.example.org/", "--url: want an http or https URL"},
		{"--url", "https://user:pw@x.example.org/", "--url: want an http or https URL"},
		{"--aliases", "Upper.example.org", "--aliases \"Upper.example.org\": want a comma list of words matching"},
		{"--aliases", "nodot", "--aliases \"nodot\": want a comma list of words matching"},
		{"--description", "two\nlines", "--description: want one line"},
	} {
		code, _, errs := h.run(t, "service", "set", "member-b", c.flag, c.value, "--actor", "t")
		assert.Equal(t, 2, code, c.value)
		assert.Contains(t, errs, c.want, c.value)
		assert.NotContains(t, errs, "pw@", "a refused url is never quoted back")
	}
	h.ok(t, "service", "set", "member-b", "--url", "https://x.example.org/", "--aliases", "y.example.org", "--description", "one line", "--actor", "t")
	assert.Contains(t, h.ok(t, "service", "show", "member-b"), ` url=https://x.example.org/ aliases=y.example.org description="one line" `)
}
