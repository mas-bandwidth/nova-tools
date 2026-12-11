package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/tailscale/hujson"
	"gopkg.in/yaml.v3"
)

// tsAPI is the Tailscale API v2 (tailnet "-", the API access token's own): one request in a content type
// (application/json, or application/hujson for the policy), its status, its ETag and its body. Unit tests
// fake it; tsHTTP is the real one.
type tsAPI interface {
	call(method, path, ctype, ifMatch string, body []byte) (int, string, []byte, error)
}

// tsBase is where the API is; the functional tier points it at a local stand-in.
var tsBase = "https://api.tailscale.com"

// newTailnet is the API seam: unit tests replace it.
var newTailnet = func(key string) tsAPI { return tsHTTP(key) }

// tsHTTP sends each request with the API access token as Bearer auth.
type tsHTTP string

// newKey is how to replace a token that expired or was revoked.
const newKey = "make a new one in the Tailscale admin console > Settings > Keys > Generate API access token, then: nova-secrets set TAILSCALE_API_KEY --as <seat> (the token on stdin)"

func (key tsHTTP) call(method, path, ctype, ifMatch string, body []byte) (int, string, []byte, error) {
	req, err := http.NewRequest(method, tsBase+"/api/v2"+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	req.Header.Set("Accept", ctype)
	req.Header.Set("Content-Type", ctype)
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, resp.Header.Get("ETag"), b, err
}

// apiDo sends one request and wants 200; anything else is an error naming the request and the API's answer.
func apiDo(api tsAPI, method, path, ctype, ifMatch string, body []byte) (int, string, []byte, error) {
	code, etag, b, err := api.call(method, path, ctype, ifMatch, body)
	switch {
	case err == nil && code == 401:
		err = fmt.Errorf("%s %s: HTTP 401: TAILSCALE_API_KEY was refused; an API access token expires (90 days by default): %s", method, path, newKey)
	case err == nil && code != 200:
		err = fmt.Errorf("%s %s: HTTP %d %s", method, path, code, oneLine(string(b)))
	}
	return code, etag, b, err
}

// policyFile is the tailnet policy, whole: the embedded tailscale-acl.hujson (cmd/nova-fleet/README.md, "tailscale").
const policyFile = "tailscale-acl.hujson"

// fleetSource is the policy file as written, comments and all: what up posts.
func fleetSource() []byte {
	b, err := fs.ReadFile(tree, policyFile)
	if err != nil {
		panic(policyFile + ": " + err.Error())
	}
	return b
}

// fleetPolicy is the policy file decoded (HuJSON to JSON); a bad file panics, as it is embedded.
func fleetPolicy() map[string]any {
	m, err := decodePolicy(fleetSource())
	if err != nil {
		panic(policyFile + ": " + err.Error())
	}
	return m
}

func canon(v any) string { b, _ := json.Marshal(v); return string(b) } // ignored: decoded JSON always marshals

// decodePolicy is a HuJSON policy as JSON values (numbers kept as written), for comparing two policies by meaning.
func decodePolicy(src []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(src)) == 0 {
		src = []byte("{}")
	}
	std, err := hujson.Standardize(bytes.Clone(src)) // a copy: Standardize writes over its input
	if err != nil {
		return nil, fmt.Errorf("the tailnet policy is not HuJSON: %v", err)
	}
	m := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(std))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("the tailnet policy is not an object: %v", err)
	}
	return m, nil
}

// policy makes the tailnet policy the fleet's file, whole: read with its ETag, and when its meaning differs (comments
// and layout aside), REPLACED by the file with If-Match; a 412 (changed in between) reads it again, once. It never
// merges: a rule the live policy has and the file does not (the admin console's default allow-all grant, its
// member-to-self ssh rule, its funnel nodeAttrs) is gone after a run. The file's "tests" run on every save, so a
// policy that lets a runner move sideways is refused by the API.
//
// It returns what the replace removes (or, under check, would remove): each rule of the live policy the file does not
// hold, and each top-level section the file does not have, as JSON, so the receipt says what went.
func policy(api tsAPI, check bool) (string, []string, error) {
	want := fleetPolicy()
	for try := 0; ; try++ {
		_, etag, b, err := apiDo(api, "GET", "/tailnet/-/acl", "application/hujson", "", nil)
		if err != nil {
			return "", nil, err
		}
		have, err := decodePolicy(b)
		if err != nil {
			return "", nil, err
		}
		removed := policyRemoved(have, want)
		switch {
		case canon(have) == canon(want):
			return "unchanged", nil, nil
		case check:
			return "would-replace", removed, nil
		case etag == "":
			// without an ETag the write would be unconditional, over whatever changed since the read
			return "", nil, fmt.Errorf("GET /tailnet/-/acl: the answer has no ETag, so the replace could not be conditional (If-Match); nothing was written")
		}
		code, _, _, err := apiDo(api, "POST", "/tailnet/-/acl", "application/hujson", etag, fleetSource())
		if code == 412 && try == 0 {
			continue
		}
		return "replaced", removed, err
	}
}

// policyRemoved is what replacing have with want takes away: each entry of a list section (grants, acls, ssh,
// nodeAttrs, tests, ...) that want does not hold, and each other section want lacks or holds differently.
func policyRemoved(have, want map[string]any) (out []string) {
	for _, k := range slices.Sorted(maps.Keys(have)) {
		hl, hok := have[k].([]any)
		wl, _ := want[k].([]any) // ignored: a section the file lacks holds no rule
		switch {
		case hok:
			for _, r := range hl {
				if !slices.ContainsFunc(wl, func(x any) bool { return canon(x) == canon(r) }) {
					out = append(out, k+" "+canon(r))
				}
			}
		case canon(have[k]) != canon(want[k]):
			out = append(out, k+" "+canon(have[k]))
		}
	}
	return out
}

// retag sets a device's tags to exactly want (a tag it has and want lacks, such as the retired tag:nova, is dropped);
// it reports whether that changed them.
func retag(api tsAPI, id string, have, want []string, check bool) (bool, error) {
	if slices.Equal(slices.Sorted(slices.Values(have)), slices.Sorted(slices.Values(want))) {
		return false, nil
	}
	if check {
		return true, nil
	}
	_, _, _, err := apiDo(api, "POST", "/device/"+id+"/tags", "application/json", "", []byte(canon(map[string][]string{"tags": want})))
	return true, err
}

// keyLife is how long a minted join key lives, in seconds: long enough for one machine's join, no longer.
const keyLife = 600

// mintKey is a single-use (not reusable), non-ephemeral auth key with the tags, good for keyLife; it is held in memory
// only. It is pre-authorized: with device approval on (the tailnet's setting), minting it is the admin token's approval
// of exactly one device, within ten minutes; approve then confirms the device is authorized.
func mintKey(api tsAPI, tags []string) (string, error) {
	create := map[string]any{"reusable": false, "ephemeral": false, "preauthorized": true, "tags": tags}
	_, _, b, err := apiDo(api, "POST", "/tailnet/-/keys", "application/json", "", []byte(canon(map[string]any{"capabilities": map[string]any{"devices": map[string]any{"create": create}},
		"expirySeconds": keyLife, "description": "nova-fleet up"})))
	var k struct{ Key string }
	if err == nil && (json.Unmarshal(b, &k) != nil || k.Key == "") {
		err = fmt.Errorf("POST /tailnet/-/keys: no key in the answer")
	}
	return k.Key, err
}

// approve authorizes a device (device approval is on): idempotent, so a device already authorized is unchanged.
func approve(api tsAPI, id string) error {
	_, _, _, err := apiDo(api, "POST", "/device/"+id+"/authorized", "application/json", "", []byte(`{"authorized":true}`))
	return err
}

type tsNode struct {
	ID, HostName, DNSName            string
	Tags, TailscaleIPs, SSH_HostKeys []string
	TxBytes, RxBytes                 int64 // this node's bytes to and from the peer since tailscaled started
}

type tsStatus struct {
	BackendState string
	Self         tsNode
	Peer         map[string]tsNode
}

// peer is the one peer whose MagicDNS label (the DNSName before its first dot) is name, with an address;
// more than one is refused with a reason, so a wrong device is never taken for the machine.
func (st tsStatus) peer(name string) (tsNode, bool, error) {
	var found []tsNode
	for _, p := range st.Peer {
		if label, _, _ := strings.Cut(p.DNSName, "."); label == name && len(p.TailscaleIPs) > 0 {
			found = append(found, p)
		}
	}
	if len(found) > 1 {
		var names []string
		for _, p := range found {
			names = append(names, p.ID+"="+strings.TrimSuffix(p.DNSName, "."))
		}
		slices.Sort(names)
		return tsNode{}, false, fmt.Errorf("%d peers have the MagicDNS label %s (%s); remove or rename all but the machine's own in the admin console", len(found), name, strings.Join(names, ", "))
	}
	if len(found) == 0 {
		return tsNode{}, false, nil
	}
	return found[0], true, nil
}

// node is peer, except that this node itself (Self, by the same label) is taken first and reported as self.
func (st tsStatus) node(name string) (tsNode, bool, bool, error) {
	if label, _, _ := strings.Cut(st.Self.DNSName, "."); label == name && len(st.Self.TailscaleIPs) > 0 {
		return st.Self, true, true, nil
	}
	p, ok, err := st.peer(name)
	return p, false, ok, err
}

// status is this node's tailscale status, and whether it is on the tailnet.
func (u *upRun) status() (st tsStatus, on bool) {
	out, _, c := outCmd(u.bin["tailscale"], []string{"status", "--json"}, os.Environ())
	return st, c == 0 && json.Unmarshal([]byte(out), &st) == nil && st.BackendState == "Running"
}

// tagRules is what the tailscale role's defaults say of tags, read by up too so the two agree: the machines kept as
// they are (never retagged or joined by up), and each machine's service tags.
type tagRules struct {
	Keep    []string            `yaml:"nova_tailscale_keep"`
	Service map[string][]string `yaml:"nova_tailscale_service_tags"`
}

// roleTags reads tagRules from the embedded roles/tailscale/defaults/main.yml; a bad file panics, as it is embedded.
func roleTags() (r tagRules) {
	b, err := fs.ReadFile(tree, "roles/tailscale/defaults/main.yml")
	if err == nil {
		err = yaml.Unmarshal(b, &r)
	}
	if err != nil {
		panic("roles/tailscale/defaults/main.yml: " + err.Error())
	}
	return r
}

// workerTags are the tags of a machine up makes: up makes fleet workers only (a managed machine is refused), and a
// worker runs code we did not write (CI jobs, sprint workers), so it is tag:runner, plus its service tags (what it
// serves, named so the policy holds no addresses). Never the retired tag:nova.
func workerTags(r tagRules, name string) []string {
	return slices.Sorted(slices.Values(append([]string{"tag:runner"}, r.Service[name]...)))
}

// tailnet is up's step before reach, through the API with the one API access token: the policy is the fleet's file,
// whole; this node is on the tailnet, tagged tag:control alone; each machine named that is on the tailnet carries
// exactly workerTags; and each that is not gets a single-use key for its join, held in u.keys and never stored.
func (u *upRun) tailnet() error {
	out, why, c := outCmd(u.bin["nova-secrets"], u.secrets([]string{"TAILSCALE_API_KEY"}, "sh", "-c", `printf %s "$TAILSCALE_API_KEY"`)[1:], os.Environ())
	key := strings.TrimSpace(out)
	if c != 0 || !strings.HasPrefix(key, "tskey-api-") || strings.ContainsAny(key, " \t\n") {
		return fmt.Errorf("TAILSCALE_API_KEY cannot be read as one line tskey-api-... (exit %d) %s; %s", c, oneLine(why), newKey)
	}
	api := newTailnet(key)
	pol, removed, err := policy(api, u.check)
	if err != nil {
		return err
	}
	st, on := u.status()
	control := "already"
	switch {
	case !on && u.check:
		control = "would-join"
	case !on:
		key, err := mintKey(api, []string{"tag:control"})
		if err != nil {
			return err
		}
		sudo := map[bool]string{true: "sudo "}[goos != "darwin"]
		if c, err := runCmd("sh", []string{"-c", `printf %s "$TAILSCALE_AUTHKEY" | ` + sudo + `"$0" up --reset --auth-key=file:/dev/stdin --advertise-tags=tag:control`, u.bin["tailscale"]},
			append(os.Environ(), "TAILSCALE_AUTHKEY="+key)); err != nil || c != 0 {
			return fmt.Errorf("tailscale up on this node with a tag:control key: exit %d %v", c, err)
		}
		if st, on = u.status(); !on {
			return fmt.Errorf("this node is not Running on the tailnet after tailscale up")
		}
		if err := approve(api, st.Self.ID); err != nil {
			return err
		}
		control = "joined"
	default:
		if changed, err := retag(api, st.Self.ID, st.Self.Tags, []string{"tag:control"}, u.check); err != nil {
			return err
		} else if changed {
			control = map[bool]string{true: "would-tag", false: "tagged"}[u.check]
		}
	}
	rules := roleTags()
	u.keys = map[string]string{}
	keys, retagged := 0, 0
	for _, m := range u.machines {
		p, self, ok, err := st.node(m.name)
		switch {
		case err != nil:
			return err
		case self: // this control node, in the inventory: already on the tailnet, tagged above
			continue
		case slices.Contains(rules.Keep, m.name) && ok: // kept as it is (nova_tailscale_keep): never retagged
			continue
		case slices.Contains(rules.Keep, m.name):
			return fmt.Errorf("%s is in nova_tailscale_keep (roles/tailscale/defaults/main.yml): up neither joins nor tags it; join it at its own console", m.name)
		case ok:
			changed, err := retag(api, p.ID, p.Tags, workerTags(rules, m.name), u.check)
			if err != nil {
				return err
			}
			retagged += map[bool]int{true: 1}[changed]
			continue
		}
		if !u.check {
			if u.keys[m.name], err = mintKey(api, workerTags(rules, m.name)); err != nil {
				return err
			}
		}
		keys++
	}
	if u.check {
		u.say("UP TAILNET WOULD policy=%s control=%s keys=%d retagged=%d (check: GETs only, nothing changed)", pol, control, keys, retagged)
	} else {
		u.say("UP TAILNET OK policy=%s control=%s keys=%d retagged=%d", pol, control, keys, retagged)
	}
	for _, r := range removed {
		u.say("UP TAILNET %s %s (in the live policy, not in tailscale-acl.hujson)", map[bool]string{true: "WOULD-REMOVE", false: "REMOVED"}[u.check], r)
	}
	return nil
}
