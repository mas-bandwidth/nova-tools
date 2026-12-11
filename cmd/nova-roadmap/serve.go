package main

// serve: a read-only web page of every roadmap in a set of repositories, in the sprint dashboard's style. Each
// --repos directory holds git repositories (bare or work trees, kept current by whoever owns them); serve reads
// docs/roadmap.sexp and the evidence overlay at each repository's HEAD through git, decodes them with Load's own
// decoder and draws each area with Grid, the table render writes. One loop reads while someone looked in the last
// minute; a request is answered from the copy it made, so a viewer never reaches git or the disk.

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
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed serve
var serveFiles embed.FS

const (
	serveIdle     = time.Minute      // the loop reads nothing once nobody has asked for the data this long
	serveEveryDef = time.Minute      // the default --every
	serveEveryMin = 10 * time.Second // the least --every
	serveMaxRepos = 1000             // the most repositories one --repos directory gives
	serveGitWait  = 10 * time.Second // one git command's limit
	serveStale    = 10 * time.Minute // /healthz answers 503 when watched data is older than this
	serveWait     = 15 * time.Second // a client's request and response limits
)

// gitRun runs git with args in dir and returns its stdout, at most limit bytes; a failure carries git's first line.
type gitRun func(ctx context.Context, dir string, limit int64, args ...string) ([]byte, error)

// repoRoot is one --repos directory: org is its label on the page.
type repoRoot struct{ org, dir string }

// repoView is one repository's roadmap on the page; Areas is left out of the summary and served on its own.
type repoView struct {
	Key         string     `json:"key"`
	Org         string     `json:"org"`
	Name        string     `json:"name"`
	Commit      string     `json:"commit"`
	CommittedAt string     `json:"committed_at"`
	Error       string     `json:"error,omitempty"`
	Done        int        `json:"done"`  // ✅ cells
	Cells       int        `json:"cells"` // every cell
	Later       int        `json:"later"` // cells in :later rows that are not done
	Areas       []areaView `json:"areas"`
	retry       bool       // a read failed: read it again next time, even if HEAD has not moved
}

type areaView struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Columns  []string  `json:"columns"`
	Rows     []GridRow `json:"rows"`
	Complete []int     `json:"complete"`
	Done     int       `json:"done"`
	Cells    int       `json:"cells"`
}

// repoOf decodes one repository's data and overlay, as Load does from files: data is docs/roadmap.sexp, evidence its
// overlay files by name. A refusal is the repository's error on the page.
func repoOf(org, name, commit, at string, data []byte, evidence map[string][]byte) repoView {
	v := repoView{Key: org + "/" + name, Org: org, Name: name, Commit: commit, CommittedAt: at, Areas: []areaView{}}
	rm, err := Decode("docs/roadmap.sexp", data)
	if err == nil {
		for _, f := range slices.Sorted(func(yield func(string) bool) {
			for k := range evidence {
				if !yield(k) {
					return
				}
			}
		}) {
			if _, err = rm.ApplyEvidence("docs/"+EvidenceDir+"/"+f, evidence[f]); err != nil {
				break
			}
		}
	}
	if err != nil {
		v.Error = cutText(err.Error(), 400)
		return v
	}
	for _, id := range rm.Areas {
		g := rm.Grid(id)
		a := areaView{ID: id, Title: g.Title, Columns: g.Columns, Rows: g.Rows, Complete: g.Complete}
		for _, r := range g.Rows {
			for _, ok := range r.Marks {
				a.Cells++
				switch {
				case ok:
					a.Done++
				case r.Later:
					v.Later++
				}
			}
		}
		v.Done, v.Cells = v.Done+a.Done, v.Cells+a.Cells
		v.Areas = append(v.Areas, a)
	}
	return v
}

func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

// serveCache holds the repositories read and the answers made from them.
type serveCache struct {
	mu      sync.Mutex
	roots   []repoRoot
	git     gitRun
	list    func(dir string) ([]string, error)
	every   time.Duration
	asked   time.Time
	readAt  time.Time
	loaded  bool
	repos   map[string]repoView // by key, as last read
	none    map[string]string   // the repositories with no roadmap, by key: the commit that had none
	summary answer
	details map[string]answer // each repository's areas, by key
	note    string            // the last failure logged
}

type answer struct{ plain, gz []byte }

// step is one turn of the loop at now: it reads at most once per every, only while someone asked in the last
// serveIdle (or before the first read), and reports whether it read.
func (c *serveCache) step(ctx context.Context, now time.Time) bool {
	c.mu.Lock()
	due := !c.loaded || (now.Sub(c.asked) < serveIdle && now.Sub(c.readAt) >= c.every)
	old, none := c.repos, c.none
	c.mu.Unlock()
	if !due {
		return false
	}
	repos, none, problems := c.read(ctx, old, none)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.repos, c.none, c.readAt, c.loaded = repos, none, now, true
	problem := strings.Join(problems, "; ")
	if problem != c.note {
		log.Printf("nova-roadmap serve: %s", cmp.Or(problem, "reads recovered"))
		c.note = problem
	}
	c.render(now, problem)
	return true
}

// read lists each root and reads each repository whose HEAD moved since the last read; a repository whose HEAD has
// not moved keeps its view (or its having none), so a read of an unchanged fleet is one git call a repository.
func (c *serveCache) read(ctx context.Context, old map[string]repoView, oldNone map[string]string) (map[string]repoView, map[string]string, []string) {
	repos, none := map[string]repoView{}, map[string]string{}
	var problems []string
	for _, root := range c.roots {
		names, err := c.list(root.dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", root.dir, err))
			continue
		}
		for _, entry := range names[:min(len(names), serveMaxRepos)] {
			dir, name := filepath.Join(root.dir, entry), strings.TrimSuffix(entry, ".git")
			key := root.org + "/" + name
			failed := func(err error) repoView {
				return repoView{Key: key, Org: root.org, Name: name, Error: cutText(err.Error(), 400), Areas: []areaView{}, retry: true}
			}
			head, err := c.git(ctx, dir, 4096, "log", "-1", "--format=%H %cI", "HEAD")
			commit, at, _ := strings.Cut(strings.TrimSpace(string(head)), " ")
			if err != nil && !gitAbsent(err) {
				repos[key] = failed(err) // a repository git would not read (dubious ownership, a timeout): said on the page
				continue
			}
			if err != nil || len(commit) < 12 {
				continue // not a repository, or one with no commit: no roadmap to show
			}
			if v, ok := old[key]; ok && v.Commit == commit[:12] && !v.retry {
				repos[key] = v
				continue
			}
			if oldNone[key] == commit {
				none[key] = commit
				continue
			}
			data, err := c.git(ctx, dir, int64(readLimits.MaxBytes), "cat-file", "blob", commit+":docs/roadmap.sexp")
			if err != nil && gitAbsent(err) {
				none[key] = commit // no docs/roadmap.sexp at HEAD: not on the page
				continue
			}
			if err != nil {
				repos[key] = failed(err)
				continue
			}
			evidence := map[string][]byte{}
			files, bad := c.git(ctx, dir, 1<<20, "ls-tree", "--name-only", commit, "docs/"+EvidenceDir+"/")
			for _, f := range strings.Fields(string(files)) {
				base := path.Base(f)
				if strings.HasPrefix(base, ".") || !strings.HasSuffix(base, ".sexp") {
					continue
				}
				if b, err := c.git(ctx, dir, int64(readLimits.MaxBytes), "cat-file", "blob", commit+":"+f); err == nil {
					evidence[base] = b
				} else {
					bad = fmt.Errorf("%s: %w", f, err)
				}
			}
			if bad != nil {
				// marks without their overlay would be wrong: the repository shows the failure, and is read again next time
				problems = append(problems, fmt.Sprintf("%s: %v", key, bad))
				v := failed(fmt.Errorf("the overlay was not read: %w", bad))
				v.Commit, v.CommittedAt = commit[:12], at
				repos[key] = v
				continue
			}
			repos[key] = repoOf(root.org, name, commit[:12], at, data, evidence)
		}
	}
	return repos, none, problems
}

// gitAbsent is a git refusal that means there is nothing to show: no repository, no commit yet, or no such file at
// the commit. Any other failure (a dubious-ownership refusal, a timeout) is the repository's error on the page.
func gitAbsent(err error) bool {
	for _, s := range []string{"not a git repository", "does not have any commits", "does not exist in '"} {
		if strings.Contains(err.Error(), s) {
			return true
		}
	}
	return false
}

// summaryView is what GET /api/roadmap carries: every repository without its areas' rows.
type summaryView struct {
	At    string        `json:"at"`
	Repos []repoSummary `json:"repos"`
	Error string        `json:"error,omitempty"`
}

type repoSummary struct {
	repoView
	Areas []areaSummary `json:"areas"`
}

type areaSummary struct {
	Title string `json:"title"`
	Done  int    `json:"done"`
	Cells int    `json:"cells"`
}

func (c *serveCache) render(now time.Time, problem string) {
	s := summaryView{At: now.UTC().Format(time.RFC3339), Repos: []repoSummary{}, Error: cutText(problem, 400)}
	details := map[string]answer{}
	for _, key := range slices.Sorted(func(yield func(string) bool) {
		for k := range c.repos {
			if !yield(k) {
				return
			}
		}
	}) {
		v := c.repos[key]
		r := repoSummary{repoView: v, Areas: []areaSummary{}}
		r.repoView.Areas = nil
		for _, a := range v.Areas {
			r.Areas = append(r.Areas, areaSummary{a.Title, a.Done, a.Cells})
		}
		s.Repos = append(s.Repos, r)
		details[key] = encode(v, now, "")
	}
	c.summary, c.details = encode(s, now, problem), details
}

type envelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data"`
	At    string `json:"fetchedAt"`
	Build string `json:"build"`
}

func encode(data any, at time.Time, problem string) answer {
	body, err := json.Marshal(envelope{OK: problem == "", Data: data, At: at.UTC().Format(time.RFC3339), Build: serveBuild})
	if err != nil {
		body = []byte(`{"ok":false}`) // the views are strings, numbers and booleans: they always encode
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = w.Write(body) // ignored: a bytes.Buffer write does not fail
	_ = w.Close()        // ignored: likewise
	return answer{body, z.Bytes()}
}

// serveBuild is the embedded page's hash: a page that sees it change reloads.
var serveBuild = func() string {
	h := sha256.New()
	_ = fs.WalkDir(serveFiles, "serve", func(p string, d fs.DirEntry, err error) error { // ignored: the files are in the binary
		if err == nil && !d.IsDir() {
			b, _ := serveFiles.ReadFile(p) // ignored: likewise
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil))[:12]
}()

func servePage() []byte {
	page, _ := serveFiles.ReadFile("serve/roadmap.html") // ignored: the page is in the binary
	css, _ := serveFiles.ReadFile("serve/dash.css")      // ignored: likewise
	s := strings.Replace(string(page), "<!--CSS-->", "<style>\n"+string(css)+"</style>", 1)
	return []byte(strings.ReplaceAll(s, `src="dash.js"`, `src="dash.js?v=`+serveBuild+`"`))
}

// handler serves the page at /, the summary at /api/roadmap, one repository's areas at /api/repo?key=<org>/<name>,
// the page's files and /healthz; only GET and HEAD.
func (c *serveCache) handler(now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	page := servePage()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page) // ignored: the client went away
	})
	send := func(w http.ResponseWriter, r *http.Request, a answer) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Vary", "Accept-Encoding")
		body := a.plain
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			body = a.gz
		}
		_, _ = w.Write(body) // ignored: the client went away
	}
	mux.HandleFunc("/api/roadmap", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.asked = now()
		a := c.summary
		c.mu.Unlock()
		send(w, r, a)
	})
	mux.HandleFunc("/api/repo", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.asked = now()
		a, ok := c.details[r.URL.Query().Get("key")]
		c.mu.Unlock()
		if !ok {
			http.Error(w, "no such repository", http.StatusNotFound)
			return
		}
		send(w, r, a)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		t := now()
		stale := c.loaded && t.Sub(c.asked) < serveIdle && t.Sub(c.readAt) >= serveStale
		c.mu.Unlock()
		if stale {
			http.Error(w, "stale", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n")) // ignored: the client went away
	})
	files, _ := fs.Sub(serveFiles, "serve") // ignored: the directory is in the binary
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

// realGit runs git with no system config, no prompt and no network need: every command reads the local repository.
func realGit(ctx context.Context, dir string, limit int64, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, serveGitWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	cmd.WaitDelay = time.Second
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limitWriter{w: &out, left: limit}, &limitWriter{w: &errs, left: 4096}
	if err := cmd.Run(); err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(errs.String()), "\n")
		return nil, fmt.Errorf("git %s: %s", args[0], cmp.Or(first, err.Error()))
	}
	if int64(out.Len()) >= limit {
		return nil, fmt.Errorf("git %s: over %d bytes", args[0], limit)
	}
	return out.Bytes(), nil
}

// limitWriter keeps at most left bytes and drops the rest, so a command cannot fill memory.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	n := len(p)
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	l.left -= int64(len(p))
	_, err := l.w.Write(p)
	return n, err
}

// listDir is a --repos directory's entries that are directories, sorted.
func listDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// repeated is a flag that may be given more than once.
type repeated []string

func (r *repeated) String() string     { return strings.Join(*r, ",") }
func (r *repeated) Set(v string) error { *r = append(*r, v); return nil }

func (a *app) serve(args []string) int {
	fset := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fset.String("listen", "", "")
	every := fset.Duration("every", serveEveryDef, "")
	var roots repeated
	fset.Var(&roots, "repos", "")
	if code, ok := a.flags("serve", fset, args); !ok {
		return code
	}
	var problems []string
	if *listen == "" {
		problems = append(problems, "--listen wants an address, such as 127.0.0.1:8093")
	}
	if len(roots) == 0 {
		problems = append(problems, "--repos wants a directory of git repositories, as [<org>=]<dir>; give it once for each")
	}
	if *every < serveEveryMin {
		problems = append(problems, fmt.Sprintf("--every %s: want at least %s", *every, serveEveryMin))
	}
	var rs []repoRoot
	for _, r := range roots {
		org, dir, ok := strings.Cut(r, "=")
		if !ok {
			org, dir = filepath.Base(filepath.Clean(r)), r
		}
		if st, err := os.Stat(a.path(dir)); err != nil || !st.IsDir() {
			problems = append(problems, fmt.Sprintf("--repos %s: not a directory", dir))
			continue
		}
		rs = append(rs, repoRoot{org: org, dir: a.path(dir)})
	}
	if len(problems) > 0 {
		return a.refuse("serve: %s", strings.Join(problems, "; "))
	}
	c := &serveCache{roots: rs, git: realGit, list: listDir, every: *every}
	if err := serveOn(context.Background(), c, *listen, time.Now, a.stdout); err != nil {
		return a.refuse("serve: %v", err)
	}
	return exitOK
}

// serveOn reads once, then listens and serves until ctx ends or the listener fails.
func serveOn(ctx context.Context, c *serveCache, addr string, now func() time.Time, stdout io.Writer) error {
	c.step(ctx, now())
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: c.handler(now), ReadHeaderTimeout: serveWait, ReadTimeout: serveWait, WriteTimeout: serveWait, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	errs := make(chan error, 1)
	go func() { errs <- srv.Serve(ln) }()
	c.mu.Lock()
	n := len(c.repos)
	c.mu.Unlock()
	fmt.Fprintf(stdout, "OK: serving %d roadmaps at http://%s/ (read every %s while the page is open)\n", n, ln.Addr(), c.every)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = srv.Close() // ignored: shutting down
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
