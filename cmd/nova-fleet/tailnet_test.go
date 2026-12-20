package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/tailscale/hujson"
)

// std is a HuJSON policy as decoded JSON.
func std(t *testing.T, b []byte) map[string]any {
	t.Helper()
	j, err := hujson.Standardize(slices.Clone(b))
	if err != nil {
		t.Fatalf("not HuJSON: %v\n%s", err, b)
	}
	m := map[string]any{}
	if err := json.Unmarshal(j, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The default policy of a new tailnet, as the admin console holds it: comments, trailing commas, allow all.
const allowAll = `// Example/default ACLs for unrestricted connections.
{
	// Declare static groups of users. Use autogroup:admin for the admins.
	// "groups": {"group:example": ["alice@example.com"]},

	// Allow all connections.
	"acls": [
		{"action": "accept", "src": ["*"], "dst": ["*:*"]},
	],

	// Test access rules every time they're saved.
	"ssh": [
		{
			"action": "check",
			"src":    ["autogroup:member"],
			"dst":    ["autogroup:self"],
			"users":  ["autogroup:nonroot", "root"],
		},
	],
	"nodeAttrs": [{"target": ["autogroup:member"], "attr": ["funnel"]}],
}
`

func TestFleetPolicyIsTheEmbeddedFile(t *testing.T) {
	want := fleetPolicy()
	owners := want["tagOwners"].(map[string]any)
	for _, tag := range []string{"tag:control", "tag:runner", "tag:git", "tag:infra", "tag:nova"} {
		if canon(owners[tag]) != `["autogroup:admin"]` {
			t.Errorf("tagOwners[%s] = %s, want only the admins", tag, canon(owners[tag]))
		}
	}
	if _, ok := want["tests"].([]any); !ok {
		t.Error("the policy has no tests: the API would not refuse a policy that lets a runner move sideways")
	}
	if canon(std(t, fleetSource())) != canon(want) {
		t.Error("fleetPolicy is not the file")
	}
}

// The fleet's file is the whole policy, so what it leaves out is denied. It must hold no rule that opens everything
// (the admin console's default), no funnel, no root over Tailscale SSH for a tag; only the admins and the control
// node reach a machine's sshd; a runner reaches nothing on another runner but the inky server port, and on the
// control node only the bus and the store (and one named host the sprint server).
func TestFleetPolicyGuardsRootAndTheControlNode(t *testing.T) {
	has := func(list any, v string) bool { l, _ := list.([]any); return slices.Contains(l, any(v)) }
	isTag := func(v any) bool { s, _ := v.(string); return strings.HasPrefix(s, "tag:") }
	p := fleetPolicy()
	hosts, _ := p["hosts"].(map[string]any)
	groups, _ := p["groups"].(map[string]any)
	if _, ok := p["acls"]; ok {
		t.Error(`the policy has "acls": the fleet's rules are grants only`)
	}
	if _, ok := p["nodeAttrs"]; ok {
		t.Error("the policy has nodeAttrs (the default grants funnel to every member)")
	}
	for _, r := range p["grants"].([]any) {
		g := r.(map[string]any)
		src, dst := g["src"].([]any), g["dst"].([]any)
		if has(src, "*") || has(dst, "*") {
			t.Errorf("grant %s: a wildcard source or destination", canon(g))
		}
		for _, s := range src {
			_, host := hosts[s.(string)]
			_, group := groups[s.(string)]
			if !isTag(s) && s != "autogroup:admin" && s != "autogroup:member" && !host && !group {
				t.Errorf("grant %s: source %v is neither a fleet tag, a named host, a declared group, the members nor the admins", canon(g), s)
			}
		}
		for _, d := range dst {
			if _, host := hosts[d.(string)]; !isTag(d) && !host {
				t.Errorf("grant %s: destination %v is neither a fleet tag nor a named host (nothing reaches a person's devices)", canon(g), d)
			}
		}
		admin, control, nova := has(src, "autogroup:admin"), canon(src) == `["tag:control"]`, canon(src) == `["tag:nova"]`
		gitOnly := !slices.ContainsFunc(dst, func(d any) bool { return d != "tag:git" && d != "tag:git-robot" && d != "tag:git-mas" })
		// The cofounders' group (Glenn, 2026-12-14) reaches git-robot, hetzner1 and hetzner2 whole, and nothing else whole.
		cofounders := canon(src) == `["group:cofounders"]` &&
			!slices.ContainsFunc(dst, func(d any) bool { return d != "tag:git-robot" && d != "tag:cofounders" })
		// The one sshd exception (2026-12-20, Virtual Go's edge moving off hetzner-1): the web host reaches the game
		// backend's sshd for its legacy relay tunnel, whose one key there is restrict,port-forwarding,
		// permitopen="127.0.0.1:40300",command="/bin/false". Exactly this grant; it goes with hetzner-1.
		vgRelay := canon(g) == `{"dst":["tag:virtualgo"],"ip":["tcp:22"],"src":["tag:web-publish"]}`
		if !admin && !control && !nova && !cofounders && !vgRelay && (has(g["ip"], "*") || (has(g["ip"], "tcp:22") && !gitOnly)) {
			t.Errorf("grant %s: a source other than the admins, the control node or Glenn's laptop gets every port, or sshd beyond the git hosts (git-gate)", canon(g))
		}
		if has(src, "tag:runner") && has(dst, "tag:runner") {
			t.Errorf("grant %s: runner to runner", canon(g))
		}
		if has(src, "tag:runner") && has(dst, "tag:infra") {
			t.Errorf("grant %s: runner to the managed hosts", canon(g))
		}
	}
	for _, r := range p["ssh"].([]any) {
		g := r.(map[string]any)
		src, dst := g["src"].([]any), g["dst"].([]any)
		if has(g["users"], "root") {
			t.Errorf("ssh %s: root", canon(g))
		}
		if slices.ContainsFunc(src, isTag) && !(canon(src) == `["tag:control"]`) {
			t.Errorf("ssh %s: a machine other than the control node is an ssh source", canon(g))
		}
		if has(dst, "tag:control") && g["action"] != "check" {
			t.Errorf("ssh %s: into the control node other than a check", canon(g))
		}
	}
}

// The shared ccache on git-robot (:8099) is reached by the robothub CI runners alone (tag:ci-runner, 2026-12-19): a
// cache writer can poison objects CI links in, and benches and sprint workers (tag:runner) run code other AIs wrote.
// tag:ci-runner opens nothing else, and nothing but the owners (admins, the control node, the laptop, the cofounders)
// opens :8099 too.
func TestSharedCcacheIsCIRunnersOnly(t *testing.T) {
	t.Parallel()
	owner := func(s any) bool {
		return s == "autogroup:admin" || s == "tag:control" || s == "tag:nova" || s == "group:cofounders"
	}
	n := 0
	for _, r := range fleetPolicy()["grants"].([]any) {
		g := r.(map[string]any)
		src, ip := g["src"].([]any), g["ip"].([]any)
		opens := slices.ContainsFunc(ip, func(v any) bool { return v == "tcp:8099" || v == "*" })
		if slices.Contains(src, any("tag:ci-runner")) {
			n++
			if canon(src) != `["tag:ci-runner"]` || canon(g["dst"]) != `["tag:git-robot"]` || canon(ip) != `["tcp:8099"]` {
				t.Errorf("grant %s: tag:ci-runner opens only git-robot tcp:8099", canon(g))
			}
		} else if opens && slices.ContainsFunc(g["dst"].([]any), func(d any) bool { return d == "tag:git-robot" || d == "tag:git" }) &&
			!slices.ContainsFunc(src, owner) {
			t.Errorf("grant %s: opens the shared ccache to a source other than tag:ci-runner", canon(g))
		}
	}
	if n != 1 {
		t.Errorf("%d grants from tag:ci-runner, want the one to the shared ccache", n)
	}
}

// The uptime monitor reaches only what it checks: each grant from tag:uptime is one of these, and every one is there.
func TestUptimeMonitorReachesOnlyWhatItChecks(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		`["tag:git"] ["tcp:22","tcp:443"]`:                              true,
		`["tag:monitor"] ["tcp:443"]`:                                   true,
		`["tag:infra"] ["tcp:80","tcp:443"]`:                            true,
		`["tag:control"] ["tcp:6379","tcp:5432"]`:                       true,
		`["tag:control","tag:runner","tag:git","tag:infra"] ["icmp:*"]`: true,
		`["tag:crash-db"] ["tcp:5432"]`:                                 true,
	}
	got := map[string]bool{}
	for _, r := range fleetPolicy()["grants"].([]any) {
		g := r.(map[string]any)
		src, _ := g["src"].([]any)
		if !slices.Contains(src, any("tag:uptime")) {
			continue
		}
		k := canon(g["dst"]) + " " + canon(g["ip"])
		if len(src) != 1 || !want[k] {
			t.Errorf("grant %s: the uptime monitor reaches more than it checks", canon(g))
		}
		got[k] = true
	}
	for k := range want {
		if !got[k] {
			t.Errorf("no uptime grant %s", k)
		}
	}
}

// policy replaces the live policy with the file, whole, never merging: the default allow-all is gone after a run.
func TestPolicyReplaces(t *testing.T) {
	a := &fakeAPI{policy: allowAll, conflict: 1}
	if got, _, err := policy(a, false); err != nil || got != "replaced" {
		t.Fatalf("policy = %q %v", got, err)
	}
	var methods []string
	for _, c := range a.calls {
		w := strings.Fields(c)
		methods = append(methods, strings.Join(w[:min(3, len(w))], " "))
	}
	if !slices.Equal(methods, []string{`GET /tailnet/-/acl`, `POST /tailnet/-/acl "e0"`, `GET /tailnet/-/acl`, `POST /tailnet/-/acl "e1"`}) {
		t.Errorf("calls = %q", methods)
	}
	if a.policy != string(fleetSource()) {
		t.Errorf("the policy written is not the file, whole:\n%s", a.policy)
	}
	if strings.Contains(a.policy, `"dst": ["*:*"]`) || strings.Contains(a.policy, "funnel") || strings.Contains(a.policy, "autogroup:self") {
		t.Errorf("the default's allow-all, funnel or member-to-self survived:\n%s", a.policy)
	}
	// a second run: one GET, nothing written
	a.calls = nil
	if got, _, err := policy(a, false); err != nil || got != "unchanged" || len(a.calls) != 1 {
		t.Errorf("second run: %q %v calls %q", got, err, a.calls)
	}
	// the same meaning in another layout (comments gone, standard JSON): unchanged, nothing written
	j, _ := hujson.Standardize(slices.Clone(fleetSource()))
	a = &fakeAPI{policy: string(j)}
	if got, _, err := policy(a, false); err != nil || got != "unchanged" || len(a.calls) != 1 {
		t.Errorf("same meaning: %q %v calls %q", got, err, a.calls)
	}
	// the file plus one rule (the merge-era allow-all): replaced, the extra rule gone
	extra := strings.Replace(string(fleetSource()), `"grants": [`, `"grants": [{"src": ["*"], "dst": ["*"], "ip": ["*"]},`, 1)
	if extra == string(fleetSource()) {
		t.Fatal("no grants list to plant the allow-all in")
	}
	a = &fakeAPI{policy: extra}
	if got, _, err := policy(a, true); err != nil || got != "would-replace" || len(a.calls) != 1 {
		t.Errorf("check: %q %v calls %q", got, err, a.calls)
	}
	if got, _, err := policy(a, false); err != nil || got != "replaced" || a.policy != string(fleetSource()) {
		t.Errorf("allow-all planted: %q %v\n%s", got, err, a.policy)
	}
	// two 412s in a row: refused, after one retry
	a = &fakeAPI{policy: "{}", conflict: 2}
	if _, _, err := policy(a, false); err == nil || !strings.Contains(err.Error(), "HTTP 412") || len(a.calls) != 4 {
		t.Errorf("two conflicts: %v calls %q", err, a.calls)
	}
	// what the replace removes is reported: the default's allow-all acl, member-to-self ssh and funnel
	a = &fakeAPI{policy: allowAll}
	got, removed, err := policy(a, true)
	all := strings.Join(removed, "\n")
	if err != nil || got != "would-replace" || !strings.Contains(all, `acls {"action":"accept","dst":["*:*"],"src":["*"]}`) ||
		!strings.Contains(all, `"dst":["autogroup:self"]`) || !strings.Contains(all, `nodeAttrs {"attr":["funnel"]`) || len(a.calls) != 1 {
		t.Errorf("removed: %q %v\n%s", got, err, all)
	}
	// no ETag on the read: refused, never an unconditional write
	a = &fakeAPI{policy: allowAll, noETag: true}
	if _, _, err := policy(a, false); err == nil || !strings.Contains(err.Error(), "no ETag") || len(a.calls) != 1 {
		t.Errorf("no ETag: %v calls %q", err, a.calls)
	}
	// not HuJSON: refused, nothing written
	a = &fakeAPI{policy: "{"}
	if _, _, err := policy(a, false); err == nil || len(a.calls) != 1 {
		t.Errorf("bad policy: %v calls %q", err, a.calls)
	}
}

// A peer is the machine by its MagicDNS label, never by HostName; two with the label are refused.
func TestPeerByMagicDNSLabel(t *testing.T) {
	ip := []string{"100.64.0.1"}
	st := tsStatus{Peer: map[string]tsNode{
		"a": {ID: "n1", HostName: "web-1", DNSName: "laptop.tail.ts.net.", TailscaleIPs: ip},
		"b": {ID: "n2", HostName: "laptop", DNSName: "web-1.tail.ts.net.", TailscaleIPs: ip},
	}}
	if p, ok, err := st.peer("web-1"); err != nil || !ok || p.ID != "n2" {
		t.Errorf("web-1 = %v %v %v, want n2 (its DNS label), not the HostName match n1", p.ID, ok, err)
	}
	if _, ok, err := st.peer("web"); ok || err != nil {
		t.Errorf("a label prefix matched: %v %v", ok, err)
	}
	st.Peer["c"] = tsNode{ID: "n3", DNSName: "web-1.other.ts.net.", TailscaleIPs: ip}
	if _, ok, err := st.peer("web-1"); ok || err == nil || err.Error() != "2 peers have the MagicDNS label web-1 (n2=web-1.tail.ts.net, n3=web-1.other.ts.net); remove or rename all but the machine's own in the admin console" {
		t.Errorf("two peers: %v %v", ok, err)
	}
	// up refuses at the tailnet step, tagging nothing
	f := &upFake{peers: map[string]string{"first": "100.64.0.2"}}
	f.install(t)
	old := outCmd
	outCmd = func(bin string, args, env []string) (string, string, int) {
		if strings.Join(args, " ") == "status --json" {
			return `{"BackendState":"Running","Self":{"ID":"n-control","Tags":["tag:control"]},"Peer":{"a":{"ID":"n1","DNSName":"first.ts.example.","TailscaleIPs":["100.64.0.2"]},"b":{"ID":"n2","DNSName":"first.ts.other.","TailscaleIPs":["100.64.0.3"]}}}`, "", 0
		}
		return old(bin, args, env)
	}
	code, _, errs := runArgs("up", "--tools", "v2.0.0", "first=1.1.1.1")
	if code != 1 || !strings.Contains(errs, "2 peers have the MagicDNS label first (n1=first.ts.example, n2=first.ts.other)") || strings.Contains(strings.Join(f.api.calls, "\n"), "/device/") {
		t.Errorf("ambiguous peer: code %d %s\n%v", code, errs, f.api.calls)
	}
}

// up's tailnet step: the control node tagged, a machine on the tailnet retagged, a key minted for each
// machine that is not, each key reaching only its own play's environment; no secret on any printed line.
func TestUpTailnet(t *testing.T) {
	f := &upFake{untagged: true, peers: map[string]string{"second": "100.64.0.2"}, api: &fakeAPI{policy: allowAll}}
	f.install(t)
	code, out, errs := runArgs("up", "--tools", "v2.0.0", "--runners", "https://github.com/o/r", "first=203.0.113.7", "second=203.0.113.8", "third=203.0.113.9")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	if !strings.Contains(out, "UP TAILNET OK policy=replaced control=tagged keys=2 retagged=1\n") || strings.Index(out, "UP TAILNET") > strings.Index(out, "UP REACH") {
		t.Errorf("stdout:\n%s", out)
	}
	api := strings.Join(f.api.calls, "\n")
	for _, w := range []string{`POST /device/n-control/tags  {"tags":["tag:control"]}`, `POST /device/n-second/tags  {"tags":["tag:runner"]}`,
		`POST /tailnet/-/keys  {"capabilities":{"devices":{"create":{"ephemeral":false,"preauthorized":true,"reusable":false,"tags":["tag:runner"]}}},"description":"nova-fleet up","expirySeconds":600}`} {
		if !strings.Contains(api, w) {
			t.Errorf("no API call %q:\n%s", w, api)
		}
	}
	if f.api.keys != 2 {
		t.Errorf("keys minted = %d, want 2 (first, third)", f.api.keys)
	}
	all := strings.Join(f.calls, "\n")
	if strings.Count(all, "NOVA_FLEET_AUTHKEY=") != 2 || !strings.Contains(all, "tailscale.yml -e nova_tailscale_record_address=false -e nova_firewall=false [env NOVA_FLEET_AUTHKEY="+fakeKey("auth", "SECRET1")+"]") ||
		!strings.Contains(all, "nova_join_host=third") || !strings.Contains(all, "[env NOVA_FLEET_AUTHKEY="+fakeKey("auth", "SECRET2")+"]") {
		t.Errorf("the keys' plays:\n%s", all)
	}
	for _, c := range f.calls {
		if strings.Contains(strings.Split(c, " [env ")[0], "SECRET") {
			t.Errorf("a secret on a command line: %s", c)
		}
	}
	if strings.Contains(out+errs, "SECRET") || strings.Contains(out+errs, "tskey-") {
		t.Errorf("a secret printed:\n%s\n%s", out, errs)
	}
	// the same run again: the policy and the tags are as wanted, every machine is on the tailnet
	f.api.calls, f.untagged = nil, false
	for _, n := range []string{"first", "second", "third"} {
		f.peers[n] = "100.64.0.9"
	}
	if code, out, _ = runArgs("up", "--tools", "v2.0.0", "first=203.0.113.7"); code != 0 || !strings.Contains(out, "UP TAILNET OK policy=unchanged control=already keys=0 retagged=0\n") {
		t.Errorf("second run: code %d\n%s", code, out)
	}
	for _, c := range f.api.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("second run wrote: %s", c)
		}
	}
}

func TestUpTailnetCheckAndRefusals(t *testing.T) {
	f := &upFake{untagged: true, api: &fakeAPI{policy: allowAll}}
	f.install(t)
	code, out, errs := runArgs("up", "--check", "--tools", "v2.0.0", "first=1.1.1.1")
	if code != 0 || !strings.Contains(out, "UP TAILNET WOULD policy=would-replace control=would-tag keys=1 retagged=0 (check: GETs only, nothing changed)\n") {
		t.Errorf("check: code %d\n%s\n%s", code, out, errs)
	}
	for _, c := range f.api.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("--check called %s", c)
		}
	}
	// a rule of anyone's that the file lacks (root ssh between machines): gone after a run, never kept
	const root = `{"action":"accept","dst":["tag:runner"],"src":["tag:nova"],"users":["root"]}`
	f = &upFake{untagged: true, api: &fakeAPI{policy: `{"ssh": [` + root + `]}`}}
	f.install(t)
	if code, out, errs = runArgs("up", "--tools", "v2.0.0", "first=1.1.1.1"); code != 0 || !strings.Contains(out, "UP TAILNET OK policy=replaced") ||
		f.api.policy != string(fleetSource()) {
		t.Errorf("root rule: code %d\n%s\n%s\n%s", code, out, errs, f.api.policy)
	}
	// this node off the tailnet: a tag:control key, tailscale up with it on stdin from the environment (sudo on Linux)
	oldOS := goos
	t.Cleanup(func() { goos = oldOS })
	goos = "linux"
	f = &upFake{offnet: true}
	f.install(t)
	code, out, errs = runArgs("up", "--tools", "v2.0.0", "first=1.1.1.1")
	all := strings.Join(f.calls, "\n")
	if code != 0 || !strings.Contains(out, "CHECK NOTE tailnet") || !strings.Contains(out, "UP TAILNET OK policy=replaced control=joined keys=1") ||
		!strings.Contains(all, `sh -c printf %s "$TAILSCALE_AUTHKEY" | sudo "$0" up --reset --auth-key=file:/dev/stdin --advertise-tags=tag:control /bin/tailscale [env TAILSCALE_AUTHKEY=`+fakeKey("auth", "SECRET1")+`]`) ||
		!strings.Contains(strings.Join(f.api.calls, "\n"), `"tags":["tag:control"]`) || !strings.Contains(strings.Join(f.api.calls, "\n"), `POST /device/n-control/authorized  {"authorized":true}`) {
		t.Errorf("offnet: code %d\n%s\n%s\n%s", code, out, errs, all)
	}
	// a value that is not one line, not an API key: refused, the value never printed
	f = &upFake{}
	f.install(t)
	old := outCmd
	outCmd = func(bin string, args, env []string) (string, string, int) {
		if strings.HasSuffix(strings.Join(args, " "), `printf %s "$TAILSCALE_API_KEY"`) {
			return fakeKey("auth", "SECRET") + "\n", "", 0
		}
		return old(bin, args, env)
	}
	code, out, errs = runArgs("up", "--tools", "v2.0.0", "first=1.1.1.1")
	if code != 1 || !strings.Contains(errs, "TAILSCALE_API_KEY cannot be read as one line "+fakeKey("api", "")+"...") || !strings.Contains(errs, "Generate API access token") || !strings.Contains(errs, "UP tailnet FAILED") ||
		strings.Contains(out+errs, "SECRET") || len(f.plays()) != 0 {
		t.Errorf("bad value: code %d\n%s\n%s", code, out, errs)
	}
	// the API refuses: the run stops at the tailnet with its answer
	f = &upFake{api: &fakeAPI{policy: "{}", conflict: 9}}
	f.install(t)
	if code, _, errs = runArgs("up", "--tools", "v2.0.0", "first=1.1.1.1"); code != 1 || !strings.Contains(errs, "POST /tailnet/-/acl: HTTP 412") || len(f.plays()) != 0 {
		t.Errorf("refused: code %d %s", code, errs)
	}
	// an expired token: the line says how to make a new one
	f = &upFake{api: &fakeAPI{policy: "{}", expired: true}}
	f.install(t)
	if code, _, errs = runArgs("up", "--tools", "v2.0.0", "first=1.1.1.1"); code != 1 || !strings.Contains(errs, "GET /tailnet/-/acl: HTTP 401: TAILSCALE_API_KEY was refused; an API access token expires (90 days by default): make a new one in the Tailscale admin console > Settings > Keys > Generate API access token, then: nova-secrets set TAILSCALE_API_KEY --as <seat>") {
		t.Errorf("expired: code %d %s", code, errs)
	}
}

// up reads the role's tag rules: a kept machine is never retagged; a worker carries tag:runner and its service tags.
func TestUpTagRules(t *testing.T) {
	r := roleTags()
	if !slices.Contains(r.Keep, "macbook") {
		t.Errorf("nova_tailscale_keep = %v, want macbook kept", r.Keep)
	}
	if got := workerTags(r, "hetzner2"); !slices.Equal(got, []string{"tag:cofounders", "tag:monitor", "tag:runner"}) {
		t.Errorf("hetzner2 = %v", got)
	}
	if got := workerTags(r, "hetzner1"); !slices.Equal(got, []string{"tag:cofounders", "tag:runner"}) {
		t.Errorf("hetzner1 = %v", got)
	}
	if got := workerTags(r, "amd-1"); !slices.Equal(got, []string{"tag:ci-runner", "tag:runner"}) {
		t.Errorf("amd-1 = %v", got)
	}
	if got := workerTags(r, "vision"); !slices.Equal(got, []string{"tag:runner"}) {
		t.Errorf("vision = %v", got)
	}
	owners := fleetPolicy()["tagOwners"].(map[string]any)
	for name, tags := range r.Service {
		for _, tag := range tags {
			if owners[tag] == nil {
				t.Errorf("%s's service tag %s has no owner in the policy", name, tag)
			}
		}
	}
	// a kept machine on the tailnet: up leaves its tags alone
	f := &upFake{peers: map[string]string{"macbook": "100.64.0.2"}, api: &fakeAPI{policy: allowAll}}
	f.install(t)
	code, out, errs := runArgs("up", "--check", "--tools", "v2.0.0", "macbook=203.0.113.7")
	if code != 0 || !strings.Contains(out, "retagged=0") || strings.Contains(strings.Join(f.api.calls, "\n"), "/device/n-macbook/tags") {
		t.Errorf("kept: code %d\n%s\n%s\n%v", code, out, errs, f.api.calls)
	}
}

// The crash database (tag:crash-db, 2026-12-19): its PostgreSQL port is opened to the control node and to the uptime
// monitor (a TCP connect, no login) alone (the owners' own devices reach every managed host whole); no other source
// gets 5432 or every port on it, and the policy's own tests say so for every other non-owner source.
func TestCrashDbIsControlOnly(t *testing.T) {
	p := fleetPolicy()
	if canon(p["tagOwners"].(map[string]any)["tag:crash-db"]) != `["autogroup:admin"]` {
		t.Error("tag:crash-db is owned by the admins only")
	}
	n := 0
	for _, r := range p["grants"].([]any) {
		g := r.(map[string]any)
		dst, _ := g["dst"].([]any)
		if !slices.Contains(dst, any("tag:crash-db")) {
			continue
		}
		n++
		if (canon(g["src"]) != `["tag:control"]` && canon(g["src"]) != `["tag:uptime"]`) || canon(g["ip"]) != `["tcp:5432"]` {
			t.Errorf("grant %s: tag:crash-db is reached by the control node and the uptime monitor on tcp:5432 only", canon(g))
		}
	}
	if n != 2 {
		t.Errorf("%d grants to tag:crash-db, want the control node's and the uptime monitor's", n)
	}
	denied := map[string]bool{}
	for _, r := range p["tests"].([]any) {
		tc := r.(map[string]any)
		src, _ := tc["src"].(string)
		if d, _ := tc["deny"].([]any); slices.Contains(d, any("tag:crash-db:5432")) {
			denied[src] = true
		}
		if a, _ := tc["accept"].([]any); slices.Contains(a, any("tag:crash-db:5432")) && src != "tag:control" && src != "tag:uptime" {
			t.Errorf("policy test: %s accepts tag:crash-db:5432", src)
		}
	}
	for _, src := range []string{"tag:runner", "tag:robot", "tag:git", "tag:infra", "tag:monitor", "tag:web-publish", "tag:virtualgo", "tag:ci-runner", "pdoane2@gmail.com"} {
		if !denied[src] {
			t.Errorf("the policy's tests do not deny %s tag:crash-db:5432", src)
		}
	}
}
