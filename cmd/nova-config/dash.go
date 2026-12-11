package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The dashboard (nova-config dash): two read-only web pages over the rows, in the sprint dashboard's style. The
// fleet page shows the machines, the rented boxes and the managed hosts; the index page shows every service that
// has a url, each with a status from a HEAD of its url. One loop reads the store, the health file and the probes
// while someone looked in the last minute; a request is answered from the copy it made, so a viewer never reaches
// the store, the network or the disk.

//go:embed dash
var dashFiles embed.FS

const (
	dashIdle       = time.Minute      // the loop reads nothing once nobody has asked for the data this long
	dashProbeEvery = time.Minute      // reachability and HEAD checks, at most this often
	dashProbeWait  = 4 * time.Second  // one probe's limit
	dashProbes     = 8                // probes at once
	dashMaxRows    = 2000             // the most rows of one kind a page shows
	dashHistoryMax = 5000             // the most rented history rows the month's spend reads
	dashHealthMax  = 8 << 20          // the most bytes of the health file read
	dashReadWait   = 10 * time.Second // one store read's limit
	dashStale      = 5 * time.Minute  // /healthz answers 503 when the data is older than this
	dashEveryMin   = 2 * time.Second  // the least --every
	dashEveryDef   = 10 * time.Second // the default --every
	dashHeaderWait = 5 * time.Second  // a client's request headers' limit
	dashWriteWait  = 15 * time.Second // one response's limit
)

const dashHint = "takes --listen <addr> and/or --index-listen <addr>, [--health <file>] [--month-ceiling <usd>] [--every <duration>]"

// dashProber is what the loop reaches the network through: a TCP connect for a machine's reachability, a HEAD for a
// service's url (its status code, 0 with none).
type dashProber interface {
	Reach(ctx context.Context, address string) bool
	Head(ctx context.Context, url string) int
}

// dashSource is the rest of the world the loop reads: the store and the health file.
type dashSource struct {
	open       func(ctx context.Context) (Store, error)
	readHealth func() (text string, at time.Time, err error) // "" and zero time with no file named
	probe      dashProber
	ceiling    int64 // the monthly ceiling in cents; 0 for none
}

// dashCache holds the last data read and the answers made from it.
type dashCache struct {
	mu               sync.Mutex
	src              dashSource
	every            time.Duration
	asked            time.Time // the last request for data
	readAt, probedAt time.Time // the last store read tried, the last probe round
	goodAt           time.Time // the last store read that answered
	loaded           bool
	readErr          string
	rows             map[string][]Row
	hist             []HistoryEntry
	histComplete     bool
	health           healthFile
	healthStamp      time.Time
	online           map[string]bool
	checks           map[string]int
	probed           bool
	probing          bool           // a probe round is running
	rounds           sync.WaitGroup // the probe rounds running, for a caller that waits for one to end
	fleet, services  answer
	failNote         string // the last failure logged, so a failure that repeats is logged once
}

// answer is one JSON body, made once per read, in both encodings.
type answer struct{ plain, gz []byte }

func newDashCache(src dashSource, every time.Duration) *dashCache {
	return &dashCache{src: src, every: every, rows: map[string][]Row{}, online: map[string]bool{}, checks: map[string]int{}}
}

// step is one turn of the loop at now: it reads the store and the health file at most once per every, and probes at
// most once per dashProbeEvery, and only while someone asked for the data in the last dashIdle (or nothing is
// loaded yet). It reports whether it read anything.
func (c *dashCache) step(ctx context.Context, now time.Time) bool {
	c.mu.Lock()
	idle := c.loaded && now.Sub(c.asked) >= dashIdle
	read := !idle && (!c.loaded || now.Sub(c.readAt) >= c.every)
	probe := !idle && c.loaded && now.Sub(c.probedAt) >= dashProbeEvery
	machines, services := c.rows["machine"], c.rows["service"]
	c.mu.Unlock()
	if read {
		c.read(ctx, now)
		c.render(now)
	}
	if probe {
		c.startProbes(ctx, now, machines, services)
	}
	return read || probe
}

// startProbes starts a probe round off the loop, so a large fleet's round never holds up a store read or
// /healthz; a round still running when the next is due is left to finish, and none starts beside it. The round
// renders the answers when it ends.
func (c *dashCache) startProbes(ctx context.Context, now time.Time, machines, services []Row) {
	c.mu.Lock()
	running := c.probing
	c.probing, c.probedAt = true, now
	c.mu.Unlock()
	if running {
		return
	}
	c.rounds.Add(1)
	go func() {
		defer c.rounds.Done()
		c.probeAll(ctx, now, machines, services)
		c.render(now)
	}()
}

// read reads the rows, the month's rented history and the health file; a failure keeps the last rows and is said
// on the page and, once per distinct failure, in the log.
func (c *dashCache) read(ctx context.Context, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, dashReadWait)
	defer cancel()
	rows, hist, complete, err := c.readStore(ctx, now)
	text, at, herr := c.src.readHealth()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readAt = now
	if err == nil {
		c.rows, c.hist, c.histComplete, c.loaded, c.goodAt = rows, hist, complete, true, now
	}
	if herr == nil && !at.Equal(c.healthStamp) {
		c.health, c.healthStamp = parseHealth(text, at), at
	}
	problem := ""
	if err != nil {
		problem = "the store read failed: " + oneLine(err.Error())
	} else if herr != nil {
		problem = "the health file read failed: " + oneLine(herr.Error())
	}
	c.readErr = cut(problem, 300)
	if problem != c.failNote {
		if problem != "" {
			log.Printf("nova-config dash: %s", escape(problem))
		} else {
			log.Printf("nova-config dash: reads recovered")
		}
		c.failNote = problem
	}
}

func (c *dashCache) readStore(ctx context.Context, now time.Time) (map[string][]Row, []HistoryEntry, bool, error) {
	st, err := c.src.open(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer st.Close()
	rows := map[string][]Row{}
	for _, k := range []string{"machine", "service", "rented"} {
		r, err := st.List(ctx, kinds[k])
		if err != nil {
			return nil, nil, false, err
		}
		rows[k] = r[:min(len(r), dashMaxRows)]
	}
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	hist, err := st.History(ctx, HistoryQuery{Kind: "rented", Since: start, Limit: dashHistoryMax})
	if err != nil {
		return nil, nil, false, err
	}
	return rows, hist, len(hist) < dashHistoryMax, nil
}

// probeAll connects to each machine and HEADs each service url, dashProbes at a time, each within dashProbeWait, and
// the whole round within dashProbeEvery: a probe not started by then keeps its last answer.
func (c *dashCache) probeAll(ctx context.Context, now time.Time, machines, services []Row) {
	ctx, cancel := context.WithTimeout(ctx, dashProbeEvery)
	defer cancel()
	type job struct {
		key  string
		head bool
	}
	addr := map[string]string{}
	var jobs []job
	for _, m := range machines {
		if a := cmp.Or(m.F["address"], m.F["public"]); a != "" {
			addr[m.Name] = a
			jobs = append(jobs, job{m.Name, false})
		}
	}
	for _, s := range services {
		if s.F["url"] != "" {
			jobs = append(jobs, job{s.F["url"], true})
		}
	}
	c.mu.Lock()
	online, checks := maps.Clone(c.online), maps.Clone(c.checks)
	c.mu.Unlock()
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, dashProbes)
	for _, j := range jobs {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			pctx, cancel := context.WithTimeout(ctx, dashProbeWait)
			defer cancel()
			if j.head {
				code := c.src.probe.Head(pctx, j.key)
				mu.Lock()
				checks[j.key] = code
				mu.Unlock()
				return
			}
			ok := c.src.probe.Reach(pctx, addr[j.key])
			mu.Lock()
			online[j.key] = ok
			mu.Unlock()
		}()
	}
	wg.Wait()
	c.mu.Lock()
	c.online, c.checks, c.probed, c.probing = online, checks, true, false
	c.mu.Unlock()
}

// render makes both answers from the copy.
func (c *dashCache) render(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.goodAt
	fv := buildFleet(c.rows["machine"], c.rows["service"], c.rows["rented"], c.hist, c.histComplete, c.health, c.online, c.probed, c.src.ceiling, now)
	sv := buildServices(c.rows["service"], c.checks, c.probed, now)
	fv.Error, sv.Error = c.readErr, c.readErr
	c.fleet, c.services = encodeAnswer(fv, at, c.readErr), encodeAnswer(sv, at, c.readErr)
}

// envelope is what every /api answer carries around its data, as the sprint dashboard's does: ok, the data, its
// time and the page build, so a page reloads when the binary changes.
type envelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data"`
	At    string `json:"fetchedAt"`
	Build string `json:"build"`
}

func encodeAnswer(data any, at time.Time, problem string) answer {
	stamp := ""
	if !at.IsZero() {
		stamp = at.UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(envelope{OK: problem == "" && !at.IsZero(), Data: data, At: stamp, Build: dashBuild})
	if err != nil {
		body = []byte(`{"ok":false}`) // the view is strings and numbers: it always encodes
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = w.Write(body) // ignored: a bytes.Buffer write does not fail
	_ = w.Close()        // ignored: likewise
	return answer{plain: body, gz: z.Bytes()}
}

// dashBuild is the embedded pages' hash: a page that sees it change reloads.
var dashBuild = func() string {
	h := sha256.New()
	_ = fs.WalkDir(dashFiles, "dash", func(path string, d fs.DirEntry, err error) error { // ignored: the files are in the binary
		if err == nil && !d.IsDir() {
			b, _ := dashFiles.ReadFile(path) // ignored: likewise
			h.Write([]byte(path))
			h.Write(b)
		}
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil))[:12]
}()

// dashPage is a page's HTML with the shared style sheet put in its place and the script versioned by build.
func dashPage(name string) []byte {
	page, _ := dashFiles.ReadFile("dash/" + name) // ignored: the pages are in the binary
	css, _ := dashFiles.ReadFile("dash/dash.css") // ignored: likewise
	s := strings.Replace(string(page), "<!--CSS-->", "<style>\n"+string(css)+"</style>", 1)
	return []byte(strings.ReplaceAll(s, `src="dash.js"`, `src="dash.js?v=`+dashBuild+`"`))
}

// handler serves one page: "fleet" at / and /api/fleet, or "index" at / and /api/services, plus the shared files and
// /healthz. Only GET and HEAD are answered; nothing a request carries changes anything but the time it was asked.
func (c *dashCache) handler(which string, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	page, api := dashPage(map[string]string{"fleet": "fleet.html", "index": "index.html"}[which]), map[string]string{"fleet": "/api/fleet", "index": "/api/services"}[which]
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		respond(w, page)
	})
	mux.HandleFunc(api, func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.asked = now()
		a := map[string]answer{"fleet": c.fleet, "index": c.services}[which]
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Vary", "Accept-Encoding")
		if a.plain == nil {
			a = encodeAnswer(map[string]any{}, time.Time{}, "loading")
		}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			respond(w, a.gz)
			return
		}
		respond(w, a.plain)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		fresh := c.loaded && now().Sub(c.goodAt) < dashStale+c.every
		c.mu.Unlock()
		if !fresh && !c.idleAt(now()) {
			http.Error(w, "stale", http.StatusServiceUnavailable)
			return
		}
		respond(w, []byte("ok\n"))
	})
	files, _ := fs.Sub(dashFiles, "dash") // ignored: the directory is in the binary
	for _, name := range []string{"dash.js", "nunito-800.woff2", "OFL.txt", "logo-robot-192.png", "logo-robot-384.png"} {
		mux.Handle("/"+name, http.FileServer(http.FS(files)))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, max-age=0")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "read only", http.StatusMethodNotAllowed)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// idleAt reports whether nobody has asked for data in the last dashIdle: the loop then reads nothing, so old data is
// expected and /healthz is not stale for it.
func (c *dashCache) idleAt(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loaded && now.Sub(c.asked) >= dashIdle
}

// respond writes a body; a client that went away is not the server's failure.
func respond(w io.Writer, body []byte) {
	_, _ = w.Write(body) // ignored: the client went away; nothing to tell it
}

// netProber is the real prober: a TCP connect to port 22, and a HEAD that follows no redirect.
type netProber struct{ client *http.Client }

func newNetProber() netProber {
	return netProber{client: &http.Client{
		Timeout:       dashProbeWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p netProber) Reach(ctx context.Context, address string) bool {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(address, "22"))
	if err != nil {
		return false
	}
	_ = conn.Close() // ignored: the connect was the probe
	return true
}

func (p netProber) Head(ctx context.Context, url string) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close() // ignored: a HEAD has no body
	return resp.StatusCode
}

// healthReader reads the health file when it changed: its text and its modification time.
func healthReader(path string) func() (string, time.Time, error) {
	if path == "" {
		return func() (string, time.Time, error) { return "", time.Time{}, nil }
	}
	return func() (string, time.Time, error) {
		f, err := os.Open(path)
		if err != nil {
			return "", time.Time{}, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return "", time.Time{}, err
		}
		b, err := io.ReadAll(io.LimitReader(f, dashHealthMax))
		return string(b), st.ModTime(), err
	}
}

// runDash is the dash verb: it checks its flags and the store, then serves until a listener fails.
func runDash(ctx context.Context, args []string, d deps, stdout io.Writer) error {
	fs, words, err := flags("dash", dashHint, args, func(fs *flag.FlagSet) {
		fs.String("listen", "", "the fleet page's address, such as 127.0.0.1:8091")
		fs.String("index-listen", "", "the index page's address, such as 127.0.0.1:8092")
		fs.String("health", "", "a file holding the output of the last health play run")
		fs.Int("month-ceiling", 0, "the rented boxes' monthly ceiling in US dollars; 0 for none")
		fs.Duration("every", dashEveryDef, "how often the store is read while someone looks, at least 2s")
	})
	if err != nil {
		return err
	}
	every, _ := time.ParseDuration(str(fs, "every")) // ignored: the flag parsed it
	ceiling, _ := strconv.Atoi(str(fs, "month-ceiling"))
	var probs []string
	if len(words) > 0 {
		probs = append(probs, "takes no arguments")
	}
	if str(fs, "listen") == "" && str(fs, "index-listen") == "" {
		probs = append(probs, "wants --listen <addr> or --index-listen <addr>")
	}
	if every < dashEveryMin {
		probs = append(probs, "--every "+every.String()+": want at least 2s")
	}
	if ceiling < 0 {
		probs = append(probs, "--month-ceiling: want whole US dollars, 0 or more")
	}
	if _, prob := storeDSN(fs, d); prob != "" {
		probs = append(probs, prob)
	}
	if len(probs) > 0 {
		return usagef("dash", dashHint, "%s", strings.Join(probs, "; "))
	}
	src := dashSource{
		open:       func(ctx context.Context) (Store, error) { return open(ctx, fs, d) },
		readHealth: healthReader(str(fs, "health")),
		probe:      newNetProber(),
		ceiling:    int64(ceiling) * 100,
	}
	return serveDash(context.WithoutCancel(ctx), src, every, str(fs, "listen"), str(fs, "index-listen"), d.now, stdout)
}

// serveDash reads once (a store that cannot be read is refused before anything listens), then listens and serves
// until ctx ends or a listener fails.
func serveDash(ctx context.Context, src dashSource, every time.Duration, fleetAddr, indexAddr string, now func() time.Time, stdout io.Writer) error {
	c := newDashCache(src, every)
	c.step(ctx, now())
	if !c.loaded {
		return refused("%s; run: nova-config machine list", strings.TrimPrefix(c.readErr, "the store read failed: "))
	}
	errs := make(chan error, 2)
	var servers []*http.Server
	var line []string
	for _, l := range [][2]string{{"fleet", fleetAddr}, {"index", indexAddr}} {
		if l[1] == "" {
			continue
		}
		ln, err := net.Listen("tcp", l[1])
		if err != nil {
			return fmt.Errorf("listening on %s for the %s page: %w", l[1], l[0], err)
		}
		srv := &http.Server{Handler: c.handler(l[0], now), ReadHeaderTimeout: dashHeaderWait, ReadTimeout: dashHeaderWait, WriteTimeout: dashWriteWait, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
		servers = append(servers, srv)
		line = append(line, l[0]+"=http://"+ln.Addr().String()+"/")
		go func() { errs <- srv.Serve(ln) }()
	}
	fmt.Fprintf(stdout, "CONFIG DASH OK %s every=%s\n", strings.Join(line, " "), every)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, s := range servers {
				_ = s.Close() // ignored: shutting down
			}
			return nil
		case err := <-errs:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-tick.C:
			c.step(ctx, now())
		}
	}
}
