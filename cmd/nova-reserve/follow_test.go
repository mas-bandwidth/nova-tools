package main

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const health = "http://127.0.0.1:8080/health"

// load is a fake probe: the body it answers, or an error.
type load struct {
	body string
	err  error
	urls []string
}

func (l *load) probe(u string) ([]byte, error) {
	l.urls = append(l.urls, u)
	return []byte(l.body), l.err
}

func (l *load) busy(active, queued int) {
	l.body, l.err = `{"ok":true,"active":`+strconv.Itoa(active)+`,"queued":`+strconv.Itoa(queued)+`,"active_lanes":9}`, nil
}

func followOpts(h *harness, idle time.Duration) options {
	return options{verb: "follow", dir: h.dir, probe: health, fields: []string{"active", "queued"}, idle: idle, why: "server busy"}
}

func newFollowHarness(t *testing.T) (*harness, *load) {
	h := newHarness(t)
	l := &load{}
	l.busy(0, 0)
	h.w.probe = l.probe
	return h, l
}

func (h *harness) advance(d time.Duration) { h.c.t = h.c.t.Add(d) }

func TestBusyFromSumsTheNamedFields(t *testing.T) {
	t.Parallel()
	f := []string{"active", "queued"}
	busy, detail, err := busyFrom([]byte(`{"active":0,"queued":0,"active_lanes":3}`), f)
	require.NoError(t, err)
	assert.False(t, busy, "fields not named do not count")
	assert.Equal(t, "active=0 queued=0", detail)
	busy, detail, err = busyFrom([]byte(`{"active":0,"queued":2}`), f)
	require.NoError(t, err)
	assert.True(t, busy)
	assert.Equal(t, "active=0 queued=2", detail)
	busy, _, err = busyFrom([]byte(`{"active":0.5,"queued":0}`), f)
	require.NoError(t, err)
	assert.True(t, busy)
}

func TestBusyFromRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	f := []string{"active"}
	for body, want := range map[string]string{
		`[]`:               "not a JSON object",
		`not json`:         "not a JSON object",
		`{"queued":1}`:     `no field "active"`,
		`{"active":"3"}`:   `field "active" is not a number`,
		`{"active":null}`:  `field "active" is not a number`,
		`{"active":[1,2]}`: `field "active" is not a number`,
	} {
		busy, _, err := busyFrom([]byte(body), f)
		require.Error(t, err, body)
		assert.Contains(t, err.Error(), want, body)
		assert.False(t, busy, body)
	}
}

func TestProbeIsLoopbackHTTPOnly(t *testing.T) {
	t.Parallel()
	for _, u := range []string{health, "http://localhost:8080/health", "http://[::1]:8080/health", "http://127.0.0.2/x"} {
		assert.True(t, loopbackHTTP(u), u)
	}
	for _, u := range []string{"https://127.0.0.1:8080/health", "http://bench-1.example:8080/health",
		"http://10.0.0.1/health", "http://u:p@127.0.0.1/health", "127.0.0.1:8080/health", "file:///etc/passwd", "http:///health"} {
		assert.False(t, loopbackHTTP(u), u)
	}
}

func TestHoldWanted(t *testing.T) {
	t.Parallel()
	idle := 2 * time.Minute
	assert.True(t, holdWanted(true, false, epoch, epoch, idle), "busy: take it")
	assert.False(t, holdWanted(false, false, time.Time{}, epoch, idle), "never busy")
	assert.False(t, holdWanted(false, false, epoch, epoch.Add(time.Second), idle), "quiet while still waiting: give up at once")
	assert.True(t, holdWanted(false, true, epoch, epoch.Add(idle-time.Second), idle), "held, quiet less than idle: keep")
	assert.False(t, holdWanted(false, true, epoch, epoch.Add(idle), idle), "held, quiet for idle: let go")
}

func TestFollowHoldsOnlyWhileBusy(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	f := newFollower(h.w, followOpts(h, time.Minute))
	all := filepath.Join(h.dir, "all")

	require.NoError(t, f.tick())
	assert.True(t, h.f.idle(), "idle server: nothing held")
	assert.Equal(t, []string{health}, l.urls)

	l.busy(1, 0)
	h.advance(time.Second)
	require.NoError(t, f.tick())
	assert.True(t, h.f.ex[all], "busy: the exclusive hold")
	line, held := holderOf(h.w, h.dir, "all")
	assert.True(t, held)
	assert.Contains(t, line, `why=server\sbusy`)
	assert.Contains(t, h.err.String(), "HELD at=2026-11-05T22:03:33Z mode=exclusive slot=all pid=42 active=1 queued=0")

	// a shared taker is kept out while the follower holds
	_, err := acquire(h.w, h.opts(0, false, time.Millisecond))
	var e *exitError
	require.ErrorAs(t, err, &e)
	assert.Equal(t, 1, e.code)

	l.busy(0, 0)
	h.advance(59 * time.Second)
	require.NoError(t, f.tick())
	assert.True(t, h.f.ex[all], "quiet less than --idle: kept")
	h.advance(time.Second)
	require.NoError(t, f.tick())
	assert.True(t, h.f.idle(), "quiet for --idle: let go")
	assert.NoFileExists(t, filepath.Join(h.dir, "all.holder"))
	assert.Contains(t, h.err.String(), "RELEASED at=2026-11-05T22:04:33Z last_busy=2026-11-05T22:03:33Z")

	// a shared taker now runs at once
	tk, err := acquire(h.w, h.opts(0, false, time.Millisecond))
	require.NoError(t, err)
	tk.release()
}

func TestFollowWaitsForRunningHoldersAndGivesUpWhenQuiet(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	h.setCap(t, 2)
	build := h.take(t, h.opts(0, false, 0))
	f := newFollower(h.w, followOpts(h, time.Minute))

	l.busy(0, 3)
	require.NoError(t, f.tick())
	assert.False(t, f.full)
	assert.True(t, h.f.ex[filepath.Join(h.dir, "gate")], "waiting: the gate keeps new takers out")
	assert.Contains(t, h.err.String(), "WAITING at=2026-11-05T22:03:32Z active=0 queued=3; every other holder ends first: slot1 held pid=42")
	_, err := acquire(h.w, h.opts(0, false, time.Millisecond))
	require.Error(t, err, "no new shared taker passes a waiting follower")

	require.NoError(t, f.tick())
	assert.Equal(t, 1, strings.Count(h.err.String(), "WAITING"), "WAITING is said once")

	l.busy(0, 0)
	h.advance(time.Second)
	require.NoError(t, f.tick())
	assert.False(t, h.f.ex[filepath.Join(h.dir, "gate")], "quiet while waiting: the gate is given back at once")
	assert.Contains(t, h.err.String(), "GAVE-UP at=2026-11-05T22:03:33Z not busy while waiting")
	build.release()
	assert.True(t, h.f.idle())
}

func TestFollowTakesTheHoldWhenTheLastHolderEnds(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	h.setCap(t, 2)
	build := h.take(t, h.opts(0, false, 0))
	f := newFollower(h.w, followOpts(h, time.Minute))
	l.busy(2, 0)
	require.NoError(t, f.tick())
	assert.False(t, f.full)
	build.release()
	h.advance(time.Second)
	require.NoError(t, f.tick())
	assert.True(t, f.full)
	assert.True(t, h.f.ex[filepath.Join(h.dir, "all")])
}

func TestFollowCountsAFailedProbeAsNotBusy(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	f := newFollower(h.w, followOpts(h, time.Minute))
	l.busy(1, 0)
	require.NoError(t, f.tick())
	require.True(t, f.full)

	l.err = errors.New("connection refused")
	for range 3 {
		h.advance(30 * time.Second)
		require.NoError(t, f.tick())
	}
	assert.Equal(t, 1, strings.Count(h.err.String(), "PROBE-FAILED"), "a failure is said once")
	assert.Contains(t, h.err.String(), "PROBE-FAILED at=2026-11-05T22:04:02Z probe=http://127.0.0.1:8080/health connection refused; counted as not busy")
	assert.True(t, h.f.idle(), "no busy probe for --idle: let go")

	l.busy(0, 0)
	h.advance(time.Second)
	require.NoError(t, f.tick())
	assert.Contains(t, h.err.String(), "PROBE-OK at=2026-11-05T22:05:03Z probe=http://127.0.0.1:8080/health active=0 queued=0")
}

func TestFollowLeavesAnExclusiveRunAlone(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	bench := h.take(t, h.opts(0, true, 0)) // a benchmark under run --exclusive
	f := newFollower(h.w, followOpts(h, time.Minute))
	l.busy(4, 0)
	require.NoError(t, f.tick())
	assert.Empty(t, f.t.held, "the bench holds the gate: the follower holds nothing and waits")
	line, held := holderOf(h.w, h.dir, "gate")
	assert.True(t, held)
	assert.NotContains(t, line, "server\\sbusy")
	for range 4 {
		h.advance(probeEvery)
		require.NoError(t, f.tick())
	}
	assert.Equal(t, 1, strings.Count(h.err.String(), "WAITING"), "WAITING is said once per wait, not per tick")
	bench.release()
	require.NoError(t, f.tick())
	assert.True(t, f.full, "busy after the bench ends: the follower holds")
	assert.False(t, f.waiting)

	// a second wait behind a second bench is said again, once
	l.busy(0, 0)
	h.advance(time.Hour)
	require.NoError(t, f.tick())
	require.False(t, f.full)
	bench = h.take(t, h.opts(0, true, 0))
	l.busy(1, 0)
	for range 3 {
		h.advance(probeEvery)
		require.NoError(t, f.tick())
	}
	assert.Equal(t, 2, strings.Count(h.err.String(), "WAITING"))
	l.busy(0, 0)
	require.NoError(t, f.tick())
	assert.False(t, f.waiting, "not wanted: the wait ends")
	assert.Contains(t, h.err.String(), "GAVE-UP")
	bench.release()
}

func TestBusyFromClipsALongBadValue(t *testing.T) {
	t.Parallel()
	long := `"` + strings.Repeat("x", 500) + `"`
	_, _, err := busyFrom([]byte(`{"active":`+long+`}`), []string{"active"})
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 140, err.Error())
	assert.True(t, strings.HasSuffix(err.Error(), "..."), err.Error())
}

// fakeTransport answers every request with one canned response and counts them.
type fakeTransport struct {
	status   int
	location string
	body     string
	reqs     int
}

func (f *fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.reqs++
	h := http.Header{}
	if f.location != "" {
		h.Set("Location", f.location)
	}
	return &http.Response{StatusCode: f.status, Status: strconv.Itoa(f.status) + " " + http.StatusText(f.status),
		Header: h, Body: io.NopCloser(strings.NewReader(f.body)), Request: r}, nil
}

func TestProbeAnswersTheBodyOf200(t *testing.T) {
	t.Parallel()
	rt := &fakeTransport{status: 200, body: `{"active":1}`}
	body, err := probeVia(rt, health)
	require.NoError(t, err)
	assert.Equal(t, `{"active":1}`, string(body))
}

func TestProbeRefusesNon200(t *testing.T) {
	t.Parallel()
	rt := &fakeTransport{status: 503, body: `{"active":0}`}
	_, err := probeVia(rt, health)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the probe answered 503 Service Unavailable")
}

func TestProbeFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	rt := &fakeTransport{status: 302, location: "http://bench-1.example:8080/health"}
	_, err := probeVia(rt, health)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the probe answered 302 Found")
	assert.Equal(t, 1, rt.reqs, "the redirect is not followed")
}

func TestStatusShowsTheFollower(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	h.setCap(t, 4)
	f := newFollower(h.w, followOpts(h, time.Minute))
	l.busy(1, 0)
	require.NoError(t, f.tick())
	require.Equal(t, 0, run([]string{"status"}, h.w))
	out := h.out.String()
	assert.Contains(t, out, `all held pid=42 since=2026-11-05T22:03:32Z why=server\sbusy`)
	assert.Contains(t, out, "free=0/4")
}

func TestFollowEndsOnALockError(t *testing.T) {
	t.Parallel()
	h, l := newFollowHarness(t)
	l.busy(1, 0)
	h.w.lock = func(string, bool) (func(), bool, error) { return nil, false, errors.New("lock: input/output error") }
	code := run([]string{"follow", "--probe", health, "--fields", "active,queued"}, h.w)
	assert.Equal(t, 2, code)
	assert.Contains(t, h.err.String(), "FOLLOWING at=2026-11-05T22:03:32Z probe=http://127.0.0.1:8080/health busy_when=active+queued>0 idle=2m0s")
	assert.Contains(t, h.err.String(), "nova-reserve follow: lock: input/output error")
}

func TestFollowParse(t *testing.T) {
	t.Parallel()
	env := func(string) string { return "" }
	o, err := parse([]string{"follow", "--probe", health, "--fields", "active,queued", "--idle", "90s", "--why", "server"}, env)
	require.NoError(t, err)
	assert.Equal(t, "follow", o.verb)
	assert.Equal(t, []string{"active", "queued"}, o.fields)
	assert.Equal(t, 90*time.Second, o.idle)
	for args, want := range map[string]string{
		"follow":                   "follow wants --probe URL and --fields A,B",
		"follow --probe " + health: "follow wants --probe URL and --fields A,B",
		"follow --probe http://10.0.0.1/health --fields a":    "--probe wants an http URL on a loopback address",
		"follow --probe " + health + " --fields a,,b":         "--fields wants comma-separated JSON field names",
		"follow --probe " + health + " --fields a -- x":       "follow takes no command",
		"follow --probe " + health + " --fields a --idle 0":   "--idle wants a duration above 0",
		"follow --probe " + health + " --fields a --idle abc": "--idle wants a duration above 0",
		"follow --slots 4":   "follow takes no --slots",
		"follow --exclusive": "follow takes no --exclusive",
	} {
		_, err := parse(strings.Fields(args), env)
		var e *exitError
		require.ErrorAs(t, err, &e, args)
		assert.Equal(t, 2, e.code, args)
		assert.Contains(t, e.msg, want, args)
	}
}

func TestFollowHelp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	require.Equal(t, 0, run([]string{"help", "follow"}, h.w))
	assert.Contains(t, h.out.String(), "Hold this machine's exclusive reservation while a local server is busy")
}
