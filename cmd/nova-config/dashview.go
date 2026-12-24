package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The dashboard's pages show only the fields named here, each copied by name from its row: a field
// that is not named (a note, an argv, an environment, a seat, keys, deploy keys, a provider id, a
// spot request, an address or a public address, a user, a purpose) never reaches a page, whatever it holds. The
// health file's lines are read to a fixed grammar (healthReason, housekeepingNote): a part outside it is never copied.

// fleetView is what GET /api/fleet carries as data: the machines, the rented boxes and the managed
// hosts, as at At.
type fleetView struct {
	At       string        `json:"at"`
	Machines []machineView `json:"machines"`
	Rented   []rentedView  `json:"rented"`
	Managed  []managedView `json:"managed"`
	// Month is the month to date's rented spend in cents, Ceiling the monthly ceiling in cents (0 for
	// none), and MonthComplete false when the history read was cut at its bound.
	Month         int64  `json:"month_cents"`
	Ceiling       int64  `json:"ceiling_cents"`
	MonthComplete bool   `json:"month_complete"`
	RateCents     int64  `json:"rate_cents"` // the rented boxes' price an hour, summed, in cents (rounded up)
	HealthAt      string `json:"health_at"`  // when the health file was written; "" with none
	PeersAt       string `json:"peers_at"`   // when the peers file was written; "" with none
	Error         string `json:"error,omitempty"`
}

type machineView struct {
	Name      string `json:"name"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Cores     string `json:"cores"` // "" when unknown
	Roles     string `json:"roles"`
	Runners   int    `json:"runners"`
	Scopes    string `json:"scopes"`              // the runners by owner, compact: "org-a 4 · org-b/repo 2"
	ScopesAll string `json:"scopes_full"`         // every scope with its count and labels, one a line
	Online    string `json:"online"`              // online, offline, or "" when the peers file is missing, stale or names no peer for it
	LastSeen  string `json:"last_seen,omitempty"` // an offline peer's last contact, RFC 3339, as the peers file gave it
	Health    string `json:"health"`              // ok, fail, unreachable, or "" when the health file names no line for it
	HealthWhy string `json:"health_why,omitempty"`
	Disk      string `json:"disk"` // "root=45% home=80% swap=3%" as the disk report gave it; "" when none
	DiskMax   int    `json:"disk_max"`
	CleanAt   string `json:"housekept_at"` // the last housekeeping run, RFC 3339; "" when none
	CleanNote string `json:"housekept"`    // what that run did, or why there is none
}

type rentedView struct {
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	Market    string `json:"market"`
	Price     string `json:"price"` // US dollars an hour as recorded; "" when unknown
	RentedAt  string `json:"rented_at"`
	ReturnBy  string `json:"return_by"`
	Month     int64  `json:"month_cents"` // this box's spend this month to date, in cents (rounded up)
	PriceFrom string `json:"price_from"`
}

type managedView struct {
	Name     string `json:"name"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Online   string `json:"online"`
	LastSeen string `json:"last_seen,omitempty"`
	Serves   string `json:"serves"` // the services on it that have a url, comma-separated
}

// servicesView is what GET /api/services carries as data: every service with a url.
type servicesView struct {
	At       string        `json:"at"`
	Services []serviceView `json:"services"`
	Error    string        `json:"error,omitempty"`
}

type serviceView struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	URL         string   `json:"url"`
	Aliases     []string `json:"aliases"` // each the url with its host replaced
	Machine     string   `json:"machine"`
	Status      string   `json:"status"` // up, down, or "" before the first check
	Code        int      `json:"code"`   // the HTTP status the check got; 0 for none
}

// managed is the inventory's managed group (build): a machine with no worker role and no runner of any kind, a host the
// fleet reaches but never works on.
func managed(v map[string]string) bool {
	return managedRoles(v["roles"]) && cmp.Or(v["runners"], "0") == "0" && v["runner_scopes"] == "" && v["windows_runners"] == "" && v["windows_admin_runners"] == ""
}

// managedRoles: roles that name no worker role (bench, runner, services): none, or only what a managed machine is
// (git, infra), which never makes it a worker, a runner or a seat.
func managedRoles(roles string) bool {
	for _, r := range strings.Split(roles, ",") {
		if r = strings.TrimSpace(r); r != "" && r != "git" && r != "infra" {
			return false
		}
	}
	return true
}

// scopeCounts are a runner_scopes or windows_runners value's scopes: the URL's owner or owner/repo and the count
// before any labels. A malformed entry counts nothing; nova-config refuses one on write.
func scopeCounts(text string) (keys []string, counts map[string]int, lines []string) {
	counts = map[string]int{}
	for _, e := range strings.Split(text, ",") {
		u, rest, ok := strings.Cut(strings.TrimSpace(e), "=")
		if !ok {
			continue
		}
		digits := rest
		if i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
			digits = rest[:i]
		}
		n, err := strconv.Atoi(digits)
		pu, perr := url.Parse(u)
		if err != nil || perr != nil {
			continue
		}
		key := strings.Trim(pu.Path, "/")
		if _, seen := counts[key]; !seen {
			keys = append(keys, key)
		}
		counts[key] += n
		lines = append(lines, key+" "+rest)
	}
	return keys, counts, lines
}

// buildFleet is the fleet page's data from the rows, the health file's lines, the peers file and the month's rented
// history, as at now. ceiling is the monthly ceiling in cents.
func buildFleet(machines, services, rented []Row, hist []HistoryEntry, histComplete bool, health healthFile, peers peersFile, ceiling int64, now time.Time) fleetView {
	v := fleetView{At: now.UTC().Format(time.RFC3339), Machines: []machineView{}, Rented: []rentedView{}, Managed: []managedView{}, Ceiling: ceiling, MonthComplete: histComplete}
	if !health.At.IsZero() {
		v.HealthAt = health.At.UTC().Format(time.RFC3339)
	}
	if !peers.At.IsZero() {
		v.PeersAt = peers.At.UTC().Format(time.RFC3339)
		if now.Sub(peers.At) > dashPeersStale {
			v.Error = "the peers file is stale (written " + v.PeersAt + "): every machine's online state is unknown"
		}
	}
	serves := map[string][]string{}
	for _, s := range services {
		if s.F["url"] != "" {
			serves[s.F["machine"]] = append(serves[s.F["machine"]], s.Name)
		}
	}
	state := func(name string) (string, string) {
		p, ok := peers.Hosts[name] // a machine name is lower case already (machines_name_pattern)
		if !ok || peers.At.IsZero() || now.Sub(peers.At) > dashPeersStale {
			return "", ""
		}
		if p.Online {
			return "online", ""
		}
		if p.Seen.IsZero() {
			return "offline", ""
		}
		return "offline", p.Seen.Format(time.RFC3339)
	}
	for _, r := range machines {
		f := r.F
		if managed(f) {
			mv := managedView{Name: r.Name, OS: f["os"], Arch: f["arch"], Serves: strings.Join(serves[r.Name], ", ")}
			mv.Online, mv.LastSeen = state(r.Name)
			v.Managed = append(v.Managed, mv)
			continue
		}
		m := machineView{Name: r.Name, OS: f["os"], Arch: f["arch"], Cores: f["cores"], Roles: f["roles"]}
		m.Online, m.LastSeen = state(r.Name)
		var parts, all []string
		for _, field := range []string{"runner_scopes", "windows_runners"} {
			keys, counts, lines := scopeCounts(f[field])
			for _, k := range keys {
				m.Runners += counts[k]
				parts = append(parts, k+" "+strconv.Itoa(counts[k]))
			}
			all = append(all, lines...)
		}
		if m.Runners == 0 {
			m.Runners, _ = strconv.Atoi(f["runners"]) // ignored: a corrupt count shows as none
		}
		m.Scopes, m.ScopesAll = strings.Join(parts, " · "), strings.Join(all, "\n")
		if h, ok := health.Hosts[r.Name]; ok {
			m.Health, m.HealthWhy, m.Disk, m.DiskMax, m.CleanNote = h.State, h.Why, h.Disk, h.DiskMax, h.Clean
			if !h.CleanAt.IsZero() {
				m.CleanAt = h.CleanAt.UTC().Format(time.RFC3339)
			}
		}
		v.Machines = append(v.Machines, m)
	}
	per, total := monthSpend(rented, hist, now)
	v.Month = cents(total)
	for _, r := range rented {
		f := r.F
		v.Rented = append(v.Rented, rentedView{Name: r.Name, Provider: f["provider"], Market: f["market"], Price: f["price"], PriceFrom: f["price_from"], RentedAt: f["rented_at"], ReturnBy: f["return_by"], Month: cents(per[r.Name])})
		if p, ok := tenThousandths(f["price"]); ok {
			v.RateCents += p
		}
	}
	v.RateCents = cents(v.RateCents * 3600) // the rate in ten-thousandths of a dollar, as an hour of seconds
	return v
}

// tenThousandths is a recorded price ("0.3144", at most four places) in ten-thousandths of a dollar.
func tenThousandths(price string) (int64, bool) {
	if !priceText.MatchString(price) {
		return 0, false
	}
	whole, frac, _ := strings.Cut(price, ".")
	frac = (frac + "0000")[:4]
	w, err1 := strconv.ParseInt(whole, 10, 64)
	f, err2 := strconv.ParseInt(frac, 10, 64)
	return w*10000 + f, err1 == nil && err2 == nil
}

// cents is an amount in ten-thousandths of a dollar-second (price times seconds) as whole cents, rounded up: an
// hour at 0.3144 is 3144 x 3600, 31.44 cents, shown 32.
func cents(dollarSeconds int64) int64 {
	const perCent = 100 * 3600
	return (dollarSeconds + perCent - 1) / perCent
}

// monthSpend is what each rented box has cost since the start of now's month (UTC), in ten-thousandths of a
// dollar-second, and the total with the boxes the month's history shows returned: a box bills its recorded price
// from rented_at (or the month's start) until its record was removed, or until now while it is held. A price set
// part way through is taken as the box's price throughout.
func monthSpend(rented []Row, hist []HistoryEntry, now time.Time) (map[string]int64, int64) {
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	bill := func(f map[string]string, end time.Time) int64 {
		p, ok := tenThousandths(f["price"])
		from, err := time.Parse(time.RFC3339, f["rented_at"])
		if !ok || err != nil {
			return 0
		}
		if from.Before(start) {
			from = start
		}
		if !end.After(from) {
			return 0
		}
		return p * int64(end.Sub(from)/time.Second)
	}
	per := map[string]int64{}
	var total int64
	for _, r := range rented {
		per[r.Name] = bill(r.F, now)
		total += per[r.Name]
	}
	for _, h := range hist {
		at, err := time.Parse(time.RFC3339, h.At)
		if h.Kind != "rented" || h.Op != "remove" || h.Before == nil || err != nil || at.Before(start) {
			continue
		}
		if at.After(now) {
			at = now
		}
		total += bill(h.Before, at)
	}
	return per, total
}

// buildServices is the index page's data: every service with a url, with each alias as the url on that host, and
// the last check of each url.
func buildServices(services []Row, checks map[string]int, checked bool, now time.Time) servicesView {
	v := servicesView{At: now.UTC().Format(time.RFC3339), Services: []serviceView{}}
	for _, r := range services {
		f := r.F
		if f["url"] == "" {
			continue
		}
		s := serviceView{Name: r.Name, Description: f["description"], URL: f["url"], Machine: f["machine"], Aliases: []string{}}
		if u, err := url.Parse(f["url"]); err == nil && f["aliases"] != "" {
			for _, host := range strings.Split(f["aliases"], ",") {
				a := *u
				a.Host = host
				s.Aliases = append(s.Aliases, a.String())
			}
		}
		if checked {
			s.Code = checks[f["url"]]
			s.Status = map[bool]string{true: "up", false: "down"}[s.Code > 0 && s.Code < 500]
		}
		v.Services = append(v.Services, s)
	}
	slices.SortFunc(v.Services, func(a, b serviceView) int { return cmp.Compare(a.Name, b.Name) })
	return v
}

// peersFile is what the peers file (`tailscale status --json`) said of each tailnet peer, by lower-cased name, and
// when it was written. A peer is named by the first label of its DNSName, which the tailnet keeps unique; by its
// HostName, which any device may share, only when it has no DNSName.
type peersFile struct {
	At    time.Time
	Hosts map[string]peerState
}

type peerState struct {
	Online bool
	Seen   time.Time // an offline peer's last contact; zero when the file gave none that parses
}

// tailscaleStatus is the part of `tailscale status --json` the dash reads; nothing else in the file is kept.
type tailscaleStatus struct {
	Self *tailscalePeer
	Peer map[string]tailscalePeer
}

type tailscalePeer struct {
	HostName, DNSName string
	Online            bool
	LastSeen          string
}

// parsePeers reads a peers file written at at. Self is online (it wrote the file). Two peers with one name (a
// machine re-joined under a new key) are the name online when either is, else last seen at the later time. A
// LastSeen that is not an RFC 3339 time is dropped, so no text of the file but a name and a time reaches a page.
func parsePeers(text string, at time.Time) (peersFile, error) {
	var st tailscaleStatus
	if json.Unmarshal([]byte(text), &st) != nil {
		return peersFile{}, errors.New("the peers file is not tailscale status JSON")
	}
	p := peersFile{At: at, Hosts: map[string]peerState{}}
	add := func(t tailscalePeer, online bool) {
		var seen time.Time
		if s, err := time.Parse(time.RFC3339, t.LastSeen); err == nil && !online && s.Year() > 1 {
			seen = s.UTC()
		}
		n, _, _ := strings.Cut(t.DNSName, ".")
		n = strings.ToLower(cmp.Or(n, t.HostName))
		if old, ok := p.Hosts[n]; n == "" || old.Online || (ok && !online && old.Seen.After(seen)) {
			return
		}
		p.Hosts[n] = peerState{Online: online, Seen: seen}
	}
	if st.Self != nil {
		add(*st.Self, true)
	}
	for _, t := range st.Peer {
		add(t, t.Online)
	}
	return p, nil
}

// healthFile is what the last saved run of the health play said of each machine, and when it was written.
type healthFile struct {
	At    time.Time
	Hosts map[string]hostHealth
}

type hostHealth struct {
	State, Why, Disk, Clean string
	DiskMax                 int
	CleanAt                 time.Time
}

var (
	healthLine   = regexp.MustCompile(`"?(HEALTH FAIL|HEALTH|HOUSEKEEPING) ([a-z0-9][a-z0-9-]*):? ([^"]*)`)
	unreachable  = regexp.MustCompile(`fatal: \[([a-z0-9][a-z0-9-]*)\]: UNREACHABLE!`)
	diskPart     = regexp.MustCompile(`DISK(?:-WARN|-CRIT)? [a-z0-9-]+ ((?:[a-z]+=[0-9?]+% ?)+)`)
	diskPct      = regexp.MustCompile(`=([0-9]+)%`)
	cleanRunTime = regexp.MustCompile(`^last run at ([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}) UTC`)
)

// parseHealth reads the output of a health play run (nova-fleet health, as saved by whoever ran it): the receipt's
// HEALTH line of each machine with its disk report, a HEALTH FAIL line naming what is wrong, an UNREACHABLE
// machine, and the HOUSEKEEPING line of its last housekeeping run. Anything else is ignored.
func parseHealth(text string, at time.Time) healthFile {
	h := healthFile{At: at, Hosts: map[string]hostHealth{}}
	for _, line := range strings.Split(text, "\n") {
		if m := unreachable.FindStringSubmatch(line); m != nil {
			e := h.Hosts[m[1]]
			e.State, e.Why = "unreachable", "the health run could not reach it"
			h.Hosts[m[1]] = e
			continue
		}
		for _, m := range healthLine.FindAllStringSubmatch(line, -1) {
			e, body := h.Hosts[m[2]], strings.TrimSpace(strings.ReplaceAll(m[3], `\"`, `"`))
			switch m[1] {
			case "HEALTH FAIL":
				var why []string
				for _, r := range strings.Split(body, "; ") {
					why = append(why, healthReason(r))
				}
				e.State, e.Why = "fail", cut(strings.Join(why, "; "), 300)
			case "HEALTH":
				if e.State == "" {
					e.State = "ok"
				}
				if d := diskPart.FindStringSubmatch(body); d != nil {
					e.Disk = strings.TrimSpace(d[1])
					for _, p := range diskPct.FindAllStringSubmatch(e.Disk, -1) {
						n, _ := strconv.Atoi(p[1]) // ignored: the pattern is digits
						e.DiskMax = max(e.DiskMax, n)
					}
				}
			case "HOUSEKEEPING":
				e.Clean = housekeepingNote(body)
				if t := cleanRunTime.FindStringSubmatch(body); t != nil {
					e.CleanAt, _ = time.Parse("2006-01-02 15:04:05", t[1]) // ignored: the pattern is a time
				}
			}
			h.Hosts[m[2]] = e
		}
	}
	return h
}

// The reasons a HEALTH FAIL line gives (cmd/nova-fleet/roles/health/tasks/main.yml, health_wrong and health_sshd),
// each copied only in the shape the play writes it; sshd's own refusal text is never copied.
var (
	failDisk   = regexp.MustCompile(`^DISK-(?:WARN|CRIT) [a-z0-9-]+ (?:[a-z]+=[0-9?]+% ?)+(?:(?:over|at or over) [0-9]+%: [a-z]+(?:, ?[a-z]+)*)?$`)
	failPanic  = regexp.MustCompile(`^kernel\.panic is not [0-9]+$`)
	failBus    = regexp.MustCompile(`^(?:bus entries dropped: [0-9]+ in the last [0-9a-z]+|the bus was not read) \(run: nova-bus dropped\)$`)
	failFixed  = []string{"journal not persistent", "ssh sessions not killable (OOMScoreAdjust is not 0)", "the user slice has no MemoryMax", "nova-sshd's binary is missing", "the recovery sshd is not ready"}
	failOpener = regexp.MustCompile(`^(sshd -t refuses the live config|the crypto drop-in is set aside as /etc/ssh/00-nova-crypto\.conf\.(?:disabled|invalid))`)
	// a housekeeping status line: when it ran and why, then what it removed and when it ended, each optional
	cleanHead    = regexp.MustCompile(`^(?:last run at|running since) [0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} UTC \([a-z][a-z -]{0,23}\)`)
	cleanRemoved = regexp.MustCompile(`removed [0-9]+ \([0-9]+(?:\.[0-9]+)? (?:[KMGTP]i)?B\)`)
	cleanEnded   = regexp.MustCompile(`ended [0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} UTC`)
)

// healthReason is one HEALTH FAIL reason as a page shows it: the reason when it is one the play writes, its fixed
// opening when the rest is a program's own text, and "another reason (read the health run)" otherwise.
func healthReason(r string) string {
	r = strings.TrimSpace(r)
	if failDisk.MatchString(r) || failPanic.MatchString(r) || failBus.MatchString(r) || slices.Contains(failFixed, r) {
		return r
	}
	if m := failOpener.FindStringSubmatch(r); m != nil {
		return m[1]
	}
	return "another reason (read the health run)"
}

// housekeepingNote is a HOUSEKEEPING line's body as a page shows it: "none" for a machine with no status file, the
// run's time and reason with what it removed and when it ended, or "unrecognised (read the health run)".
func housekeepingNote(body string) string {
	if strings.HasPrefix(body, "none") {
		return "none"
	}
	head := cleanHead.FindString(body)
	if head == "" {
		return "unrecognised (read the health run)"
	}
	var more []string
	for _, re := range []*regexp.Regexp{cleanRemoved, cleanEnded} {
		if m := re.FindString(body[len(head):]); m != "" {
			more = append(more, m)
		}
	}
	if len(more) == 0 {
		return head
	}
	return head + ": " + strings.Join(more, ", ")
}

// cut is s at most n bytes long, cut at a rune boundary, with an ellipsis when cut.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8Start(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
