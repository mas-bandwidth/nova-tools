package main

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	orgName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	permName = regexp.MustCompile(`^[a-z][a-z_]*$`)
)

// appPermissions is the default permission set, or --admin's, with --permission applied.
func appPermissions(admin bool, extra []string) (map[string]string, error) {
	perms := map[string]string{"contents": "write", "metadata": "read", "issues": "write", "workflows": "write"}
	if admin {
		perms = map[string]string{"administration": "write", "metadata": "read"}
	}
	for _, p := range extra {
		name, level, ok := strings.Cut(p, "=")
		if !ok || !permName.MatchString(name) || (level != "read" && level != "write" && level != "none") {
			return nil, fmt.Errorf("--permission %s is not <name>=<read|write|none>", quote(p))
		}
		if level == "none" {
			delete(perms, name)
		} else {
			perms[name] = level
		}
	}
	return perms, nil
}

// appFlow is one run of the manifest flow: the page that posts the manifest, and the callback
// that takes GitHub's code back.
type appFlow struct {
	e        *env
	github   string // web base
	org      string
	state    string
	manifest []byte
	done     chan appResult
	once     sync.Once
}

type appResult struct {
	id   int64
	slug string
	pem  string
	err  error
}

var formPage = template.Must(template.New("form").Parse(`<!doctype html>
<meta charset="utf-8"><title>Create the GitHub App</title>
<form id="f" method="post" action="{{.Action}}">
<input type="hidden" name="manifest" value="{{.Manifest}}">
<p>This sends the app's manifest to GitHub, where an owner of {{.Org}} confirms it once.</p>
<button type="submit">Create the app on GitHub</button>
</form>
<script>document.getElementById("f").submit()</script>
`))

func (f *appFlow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		action := strings.TrimSuffix(f.github, "/") + "/organizations/" + url.PathEscape(f.org) + "/settings/apps/new?state=" + url.QueryEscape(f.state)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := formPage.Execute(w, map[string]string{"Action": action, "Manifest": string(f.manifest), "Org": f.org}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	case "/callback":
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.state)) != 1 {
			http.Error(w, "the state does not match this run's; nothing was done", http.StatusForbidden)
			return
		}
		code := q.Get("code")
		if code == "" || strings.ContainsAny(code, "/?#") {
			http.Error(w, "no code from GitHub", http.StatusBadRequest)
			return
		}
		var res appResult
		var got struct {
			ID   int64
			Slug string
			PEM  string
		}
		// The reply also carries the client secret and the webhook secret; they are not decoded.
		if _, err := newGitHub(f.e, f.github, "").call("POST", "/app-manifests/"+url.PathEscape(code)+"/conversions", nil, &got); err != nil {
			res.err = err
		} else if got.ID == 0 || got.Slug == "" || got.PEM == "" {
			res.err = fmt.Errorf("GitHub's conversion reply has no id, slug or key")
		} else {
			res = appResult{id: got.ID, slug: got.Slug, pem: got.PEM}
		}
		if res.err != nil {
			http.Error(w, "the app was not made: "+res.err.Error(), http.StatusBadGateway)
		} else {
			fmt.Fprintf(w, "The app %s is made and its key is handed on. Close this tab.\n", got.Slug)
		}
		f.once.Do(func() { f.done <- res })
	default:
		http.NotFound(w, r)
	}
}

func runAppCreate(e *env, args []string) int {
	const verb = "app-create"
	fs := flags()
	org := fs.String("org", "", "the organization")
	name := fs.String("name", "", "the app's name")
	listen := fs.String("listen", "", "127.0.0.1:<port>")
	admin := fs.Bool("admin", false, "true or false")
	var perms multi
	fs.Var(&perms, "permission", "<name>=<read|write|none>")
	homepage := fs.String("url", "", "the app's homepage URL")
	github := fs.String("github", "https://github.com", "GitHub's base URL")
	wait := fs.String("wait", "30m", "a duration such as 30m")
	if code := parse(fs, verb, args, e.stdout, e.stderr); code >= 0 {
		return code
	}
	var missing []string
	for _, f := range []struct{ name, v string }{{"--org", *org}, {"--name", *name}, {"--listen", *listen}} {
		if f.v == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return refused(e.stderr, verb, "missing "+strings.Join(missing, ", "), "")
	}
	waitFor, ok := waitFlag(*wait)
	host, _, err := net.SplitHostPort(*listen)
	switch {
	case fs.NArg() > 0:
		return refused(e.stderr, verb, "takes no argument; "+quote(fs.Arg(0))+" is one too many", "")
	case !orgName.MatchString(*org):
		return refused(e.stderr, verb, "--org "+quote(*org)+" is not an organization name", "")
	case strings.TrimSpace(*name) == "" || len(*name) > 34:
		return refused(e.stderr, verb, "--name is empty or over GitHub's 34 characters", "")
	case err != nil || (host != "127.0.0.1" && host != "::1" && host != "localhost"):
		return refused(e.stderr, verb, "--listen "+quote(*listen)+" is not a loopback <host>:<port>: the page is for this machine's browser only", "")
	case !ok:
		return refused(e.stderr, verb, "--wait "+quote(*wait)+" is not a positive duration such as 30m", "")
	}
	permissions, err := appPermissions(*admin, perms)
	if err != nil {
		return refused(e.stderr, verb, err.Error(), "")
	}
	if e.terminal() {
		return refused(e.stderr, verb, "stdout is a terminal, and the app's private key is written to stdout; pipe it into a secret store",
			"nova-release app-create --org "+quote(*org)+" --name "+quote(*name)+" --listen "+quote(*listen)+" | nova-secrets set GITHUB_APP_KEY")
	}
	seed := make([]byte, 16)
	if _, err := io.ReadFull(e.random, seed); err != nil {
		return refused(e.stderr, verb, "reading randomness for the state: "+err.Error(), "")
	}
	ln, err := e.listen(*listen)
	if err != nil {
		return refused(e.stderr, verb, "listening on "+*listen+": "+err.Error(), "lsof -nP -iTCP:"+portOf(*listen))
	}
	defer ln.Close()
	page := "http://" + ln.Addr().String() + "/"
	manifest, err := json.Marshal(map[string]any{
		"name": *name, "url": cmpOr(*homepage, strings.TrimSuffix(*github, "/")+"/"+*org), "public": false,
		"redirect_url": page + "callback", "default_permissions": permissions, "default_events": []string{},
	})
	if err != nil {
		return refused(e.stderr, verb, err.Error(), "")
	}
	flow := &appFlow{e: e, github: *github, org: *org, state: hex.EncodeToString(seed), manifest: manifest, done: make(chan appResult, 1)}
	srv := &http.Server{Handler: flow, ReadHeaderTimeout: 30 * time.Second}
	go srv.Serve(ln) // returns when Shutdown below closes the listener
	defer srv.Shutdown(context.Background())
	names := make([]string, 0, len(permissions))
	for k, v := range permissions {
		names = append(names, k+"="+v)
	}
	sort.Strings(names)
	fmt.Fprintf(e.stderr, "OPEN %s in a browser signed in as an owner of %s, and confirm the app %s (permissions %s) once\n", page, *org, *name, strings.Join(names, ","))
	var res appResult
	select {
	case res = <-flow.done:
	case <-time.After(waitFor):
		return declined(e.stderr, verb, fmt.Sprintf("no answer from GitHub within %s; nothing was made", waitFor), commandLine(verb, args))
	}
	if res.err != nil {
		return declined(e.stderr, verb, "GitHub did not make the app: "+res.err.Error(), commandLine(verb, args))
	}
	fmt.Fprintf(e.stderr, "APP id=%d slug=%s install=%s/apps/%s/installations/new\n", res.id, res.slug, strings.TrimSuffix(*github, "/"), res.slug)
	if _, err := io.WriteString(e.stdout, strings.TrimRight(res.pem, "\n")+"\n"); err != nil {
		return refused(e.stderr, verb, "writing the key to stdout: "+err.Error()+"; the app is made, so make a new key in its settings at "+
			strings.TrimSuffix(*github, "/")+"/organizations/"+*org+"/settings/apps/"+res.slug, "nova-release help app-create")
	}
	return 0
}
