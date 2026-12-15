package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// sha is a fake object id: forty hex digits from a number.
func sha(n int) string { return fmt.Sprintf("%040x", n) }

// world is an in-memory git: one object graph shared by every remote and scratch repository.
type world struct {
	mu      sync.Mutex
	parents map[string][]string          // commit -> parents
	tags    map[string]string            // annotated tag object -> commit
	files   map[string]map[string]string // commit -> path -> content
	adds    map[string][]addedLine       // commit -> lines it adds
	remotes map[string]map[string]string // url -> ref -> object
	pushes  []pushed                     // every push, in order
	lsAuth  map[string][]*auth           // url -> the auth of each ls-remote
	pushErr error                        // the next push fails with this
	fetched []string                     // every fetch: "<url> <refspec>"
}

type pushed struct {
	url      string
	a        *auth
	atomic   bool
	refspecs []string
}

func newWorld() *world {
	return &world{parents: map[string][]string{}, tags: map[string]string{}, files: map[string]map[string]string{},
		adds: map[string][]addedLine{}, remotes: map[string]map[string]string{}, lsAuth: map[string][]*auth{}}
}

// commit adds a commit with the files of its tree and the lines it adds.
func (w *world) commit(id string, parents []string, files map[string]string, adds ...addedLine) string {
	w.parents[id] = parents
	w.files[id] = files
	for i := range adds {
		adds[i].commit = id
	}
	w.adds[id] = adds
	return id
}

func (w *world) remote(url string, refs map[string]string) { w.remotes[url] = refs }

func (w *world) lsRemote(url string, a *auth) (map[string]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lsAuth[url] = append(w.lsAuth[url], a)
	refs, ok := w.remotes[url]
	if !ok {
		return nil, errors.New("repository " + url + " not found")
	}
	out := map[string]string{}
	for k, v := range refs {
		out[k] = v
	}
	return out, nil
}

func (w *world) scratch() (scratchRepo, error) {
	return &fakeRepo{w: w, refs: map[string]string{}}, nil
}

type fakeRepo struct {
	w      *world
	refs   map[string]string
	closed bool
}

func (r *fakeRepo) fetch(url string, a *auth, refspecs ...string) error {
	for _, rs := range refspecs {
		src, dst, _ := strings.Cut(rs, ":")
		r.w.fetched = append(r.w.fetched, url+" "+rs)
		obj, ok := r.w.remotes[url][src]
		if !ok {
			return errors.New("couldn't find remote ref " + src)
		}
		r.refs[dst] = obj
	}
	return nil
}

func (r *fakeRepo) push(url string, a *auth, atomic bool, refspecs ...string) error {
	r.w.pushes = append(r.w.pushes, pushed{url, a, atomic, refspecs})
	if err := r.w.pushErr; err != nil {
		r.w.pushErr = nil
		return err
	}
	for _, rs := range refspecs {
		src, dst, _ := strings.Cut(rs, ":")
		obj, _ := r.resolve(src)
		r.w.remotes[url][dst] = obj
	}
	return nil
}

func (r *fakeRepo) known(obj string) bool {
	_, c := r.w.parents[obj]
	_, t := r.w.tags[obj]
	return c || t
}

func (r *fakeRepo) resolve(rev string) (string, error) {
	base, peel := strings.CutSuffix(rev, "^{commit}")
	obj, ok := r.refs[base]
	if !ok {
		if !r.known(base) {
			return "", nil
		}
		obj = base
	}
	if c, isTag := r.w.tags[obj]; isTag && peel {
		obj = c
	}
	return obj, nil
}

func (r *fakeRepo) objectType(rev string) (string, error) {
	obj, _ := r.resolve(rev)
	_, isTag := r.w.tags[obj]
	_, isCommit := r.w.parents[obj]
	switch {
	case isTag:
		return "tag", nil
	case isCommit:
		return "commit", nil
	}
	return "", nil
}

// reach is every commit reachable from c.
func (r *fakeRepo) reach(c string) map[string]bool {
	seen := map[string]bool{}
	todo := []string{c}
	for len(todo) > 0 {
		x := todo[0]
		todo = todo[1:]
		if x == "" || seen[x] {
			continue
		}
		seen[x] = true
		todo = append(todo, r.w.parents[x]...)
	}
	return seen
}

func (r *fakeRepo) isAncestor(a, d string) (bool, error) {
	if !r.known(a) || !r.known(d) {
		return false, errors.New("not a valid object name")
	}
	return r.reach(d)[a], nil
}

func (r *fakeRepo) files(commit string, dirs ...string) ([]string, error) {
	var out []string
	for p := range r.w.files[commit] {
		for _, d := range dirs {
			if strings.HasPrefix(p, d+"/") || p == d {
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func (r *fakeRepo) read(commit, path string) ([]byte, bool, error) {
	text, ok := r.w.files[commit][path]
	return []byte(text), ok, nil
}

func (r *fakeRepo) rangeCommits(base, commit string) []string {
	old := r.reach(base)
	var out []string
	for c := range r.reach(commit) {
		if !old[c] {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

func (r *fakeRepo) added(base, commit string) ([]addedLine, error) {
	var out []addedLine
	for _, c := range r.rangeCommits(base, commit) {
		out = append(out, r.w.adds[c]...)
	}
	return out, nil
}

func (r *fakeRepo) touches(base, commit, dir string) (bool, error) {
	lines, _ := r.added(base, commit)
	for _, l := range lines {
		if strings.HasPrefix(l.file, dir+"/") {
			return true, nil
		}
	}
	return false, nil
}

func (r *fakeRepo) close() error { r.closed = true; return nil }

// call is one HTTP request a fake forge received.
type call struct {
	method, path, auth string
	body               string
}

// fakeHTTP answers requests by "METHOD /path" from routes; an unrouted request is a 599 and
// fails the test.
type fakeHTTP struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]func(c call) (int, string)
	calls  []call
}

func newHTTP(t *testing.T) *fakeHTTP {
	return &fakeHTTP{t: t, routes: map[string]func(c call) (int, string){}}
}

func (f *fakeHTTP) on(route string, status int, body string) {
	f.routes[route] = func(call) (int, string) { return status, body }
}

func (f *fakeHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	c := call{method: r.Method, path: r.URL.RequestURI(), auth: r.Header.Get("Authorization"), body: string(body)}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	h := f.routes[r.Method+" "+r.URL.Path]
	if h == nil {
		h = f.routes[r.Method+" "+r.URL.RequestURI()]
	}
	f.mu.Unlock()
	status, text := 599, "no route"
	if h != nil {
		status, text = h(c)
	} else {
		f.t.Errorf("unrouted request %s %s", r.Method, r.URL)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(text)), Header: http.Header{}, Request: r}, nil
}

// made returns the calls to one route.
func (f *fakeHTTP) made(method, path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		p, _, _ := strings.Cut(c.path, "?")
		if c.method == method && p == path {
			out = append(out, c)
		}
	}
	return out
}

// rig is one test's env with its fakes and outputs.
type rig struct {
	e        *env
	w        *world
	h        *fakeHTTP
	out, err *bytes.Buffer
	vars     map[string]string
	sent     []outgoing
	mailErr  error
	clock    time.Time
	dir      string
}

func newRig(t *testing.T) *rig {
	r := &rig{w: newWorld(), h: newHTTP(t), out: &bytes.Buffer{}, err: &bytes.Buffer{}, vars: map[string]string{}, clock: time.Unix(1000, 0).UTC(), dir: t.TempDir()}
	r.e = &env{
		stdin: strings.NewReader(""), stdout: r.out, stderr: r.err,
		getenv: func(k string) string { return r.vars[k] },
		now:    func() time.Time { return r.clock },
		sleep:  func(d time.Duration) { r.clock = r.clock.Add(d) },
		http:   &http.Client{Transport: r.h},
		git:    r.w,
		mail: func(m outgoing) error {
			if r.mailErr != nil {
				return r.mailErr
			}
			r.sent = append(r.sent, m)
			return nil
		},
		terminal: func() bool { return false },
		random:   bytes.NewReader(make([]byte, 64)),
	}
	return r
}

func (r *rig) run(args ...string) int {
	r.out.Reset()
	r.err.Reset()
	return run(args, r.e)
}

func (r *rig) path(name string) string { return filepath.Join(r.dir, name) }

func (r *rig) write(name, text string) string {
	p := r.path(name)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		panic(err)
	}
	return p
}

func (r *rig) readFile(name string) string {
	b, err := os.ReadFile(r.path(name))
	if err != nil {
		return ""
	}
	return string(b)
}
