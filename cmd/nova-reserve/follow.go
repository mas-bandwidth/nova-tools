package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// follow holds the machine's exclusive reservation while a local server is
// busy (tla/Follow.tla). A server that runs for days (an inference server under
// a service manager) cannot wrap itself in a run; follow stands beside it, reads its
// load every probeEvery, and is an --exclusive taker only while there is load, so
// status and every other taker see the machine as the server's exactly while
// it works, and free when it is idle.

// defaultIdle is how long a held follow stays after its last busy probe: the
// gap between one client request and the next (a benchmark's next card)
// should not hand the machine to a waiter and take it back.
const defaultIdle = 2 * time.Minute

// probeEvery is the time between probes. A guess, unmeasured: one loopback GET
// per 5 s is next to nothing for the server, and 5 s is small beside
// defaultIdle and beside how long a job that needs the machine runs.
const probeEvery = 5 * time.Second

// probeTimeout bounds one probe; a server too loaded to answer in it is read
// as not busy for that poll, and the idle grace covers the gap.
const probeTimeout = 5 * time.Second

// probeLimit bounds the probe body read.
const probeLimit = 1 << 20

// loopbackHTTP is true for an http URL whose host is a loopback address (or
// localhost): follow reads only this machine's own server.
func loopbackHTTP(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fieldName is a JSON field name follow accepts: letters, digits and _.
func fieldName(f string) bool {
	return f != "" && strings.Trim(f, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == ""
}

// busyFrom reads a probe body: a JSON object whose named fields are numbers.
// busy is their sum above 0; detail is "a=1 b=0" for the log.
func busyFrom(body []byte, fields []string) (bool, string, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return false, "", fmt.Errorf("the probe's body is not a JSON object: %w", err)
	}
	sum, parts := 0.0, make([]string, 0, len(fields))
	for _, f := range fields {
		raw, ok := obj[f]
		if !ok {
			return false, "", fmt.Errorf("the probe's body has no field %q", f)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v0 any
		n, isNum := json.Number(""), false
		if dec.Decode(&v0) == nil {
			n, isNum = v0.(json.Number)
		}
		v, err := strconv.ParseFloat(n.String(), 64)
		if !isNum || err != nil {
			return false, "", fmt.Errorf("the probe's field %q is not a number: %s", f, clip(raw))
		}
		sum += v
		parts = append(parts, f+"="+n.String())
	}
	return sum > 0, strings.Join(parts, " "), nil
}

// clipAt is how much of a probe's bad value a log line quotes.
const clipAt = 64

// clip is raw for a log line: at most clipAt bytes, "..." marking a cut.
func clip(raw []byte) string {
	if len(raw) <= clipAt {
		return string(raw)
	}
	return string(raw[:clipAt]) + "..."
}

// httpProbe is one GET of a loopback URL: no redirects, no proxy, a bounded
// time and body; anything but 200 is an error.
func httpProbe(raw string) ([]byte, error) {
	return probeVia(&http.Transport{Proxy: nil, DisableKeepAlives: true}, raw)
}

// probeVia is httpProbe over a given transport.
func probeVia(rt http.RoundTripper, raw string) ([]byte, error) {
	c := &http.Client{
		Timeout:       probeTimeout,
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := c.Get(raw)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // ignored: a read-only body
	body, err := io.ReadAll(io.LimitReader(resp.Body, probeLimit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the probe answered %s", resp.Status)
	}
	return body, nil
}

// follower is follow's state between polls: the exclusive taker (holding
// nothing, the gate while it waits, or gate and all), whether the hold is
// complete, and when the probe last said busy.
type follower struct {
	t        *taker
	full     bool      // gate and all held, all.holder written
	waiting  bool      // WAITING said and no hold yet: said once per wait
	lastBusy time.Time // the last busy probe; zero: none yet
	probeErr string    // the last probe failure, "" when it answered
}

func newFollower(w world, o options) *follower {
	o.exclusive = true
	if o.idle == 0 {
		o.idle = defaultIdle
	}
	if o.why == "" {
		o.why = "follow " + o.probe + " " + strings.Join(o.fields, ",")
	}
	return &follower{t: &taker{w: w, o: o}}
}

// say is one log line: the event, its time, then the rest.
func (f *follower) say(event, format string, a ...any) {
	fmt.Fprintf(f.t.w.stderr, "nova-reserve follow: %s at=%s %s\n", event, f.t.w.now().UTC().Format(time.RFC3339), fmt.Sprintf(format, a...))
}

// holdWanted is the hold decision for one poll at now (tla/Follow.tla Want): hold
// while busy, and while held, until the probe has been quiet for idle; a
// follower still waiting for the hold gives up as soon as the probe is quiet.
func holdWanted(busy, full bool, lastBusy, now time.Time, idle time.Duration) bool {
	return busy || (full && !lastBusy.IsZero() && now.Sub(lastBusy) < idle)
}

// tick is one poll: probe, decide, take or let go. An error is a lock that
// could not be taken or a holder file that could not be written.
func (f *follower) tick() error {
	now := f.t.w.now()
	body, err := f.t.w.probe(f.t.o.probe)
	busy, detail := false, ""
	if err == nil {
		busy, detail, err = busyFrom(body, f.t.o.fields)
	}
	switch {
	case err != nil && err.Error() != f.probeErr:
		f.probeErr = err.Error()
		f.say("PROBE-FAILED", "probe=%s %v; counted as not busy", f.t.o.probe, err)
	case err == nil && f.probeErr != "":
		f.probeErr = ""
		f.say("PROBE-OK", "probe=%s %s", f.t.o.probe, detail)
	}
	if busy {
		f.lastBusy = now
	}
	want := holdWanted(busy, f.full, f.lastBusy, now, f.t.o.idle)
	switch {
	case want && !f.full:
		ok, err := f.t.step()
		if err != nil {
			f.t.release()
			return err
		}
		if !ok {
			if !f.waiting {
				f.waiting = true
				f.say("WAITING", "%s; every other holder ends first: %s", detail, strings.Join(holders(f.t.w, f.t.o.dir, 0), ", "))
			}
			return nil
		}
		if err := f.t.mark("all"); err != nil {
			f.t.release()
			return err
		}
		f.full, f.waiting = true, false
		f.say("HELD", "mode=exclusive slot=all pid=%d %s", f.t.w.pid, detail)
	case !want && (len(f.t.held) > 0 || f.waiting):
		f.t.release()
		if f.full {
			f.say("RELEASED", "last_busy=%s", f.lastBusy.UTC().Format(time.RFC3339))
		} else {
			f.say("GAVE-UP", "not busy while waiting")
		}
		f.full, f.waiting = false, false
	}
	return nil
}

// follow polls until a lock error ends it (exit 2); stopping the process lets
// go of its locks, as for every holder.
func follow(o options, w world) error {
	f := newFollower(w, o)
	defer f.t.release()
	f.say("FOLLOWING", "probe=%s busy_when=%s>0 idle=%s dir=%s", f.t.o.probe, strings.Join(f.t.o.fields, "+"), f.t.o.idle, f.t.o.dir)
	for {
		if err := f.tick(); err != nil {
			return err
		}
		w.sleep(probeEvery)
	}
}
