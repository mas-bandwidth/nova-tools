package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"time"
)

const rentedHelp = `nova-fleet rented [--json]
nova-fleet rented check [--aws-skip-region <r,r>] [<mail flags>]
nova-fleet rented reap [--dry-run] [--aws-skip-region <r,r>] [<mail flags>]
nova-fleet rented renew <name> --until <time|+duration> --why <reason> [--by <who>]

The boxes rented by the hour, from the record (nova-config rented rows), so none bills unseen: one
line per box,
  RENTED <name> provider=<latitude|aws|hetzner> id=<provider id|-> market=<on-demand|spot|-> age=<h>h<m>m
         rate=<usd an hour|-> price_from=<provider|recalled|-> cost=<usd so far|unknown> return_by=<time|->
         [PAST] purpose="<text>"
then RENTED TOTAL machines=<n> rate=<usd an hour> cost=<usd> unknown=<n> past=<n>. cost is the hourly
price times the hours since rented_at (a stopped box bills less: its disk only); unknown, when either is
missing, and then not in the total, which counts it in unknown; price_from=recalled is a price not read
from the provider; PAST marks a box kept beyond its return_by (a box with none, such as a standing
hetzner box, is never PAST). A record with its closed line written is a returned box: no rented verb lists,
counts, checks, reaps or renews it. A nova-config on PATH older than the
rented rows has no rented verb, and its refusal is passed on. --json prints the same as one object.

check: one line per finding, then RENTED STANDING lines and RENTED CHECK findings=<n> ... at=<time>.
  The record's clock: RENTED PAST (past its return_by: how far, what it cost since), RENTED DUE (within
  12h, again within 1h, naming the renew command), RENTED NO-RETURN-BY (neither return_by nor standing).
  The vendors whose key is in the environment (aws: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, every
  enabled region; hetzner: HETZNER_CLOUD_TOKEN; latitude: LATITUDE_API_KEY), listed read-only against the
  record and the machine rows: RENTED ORPHAN (bills and no record names it), RENTED GONE (a record names
  it and the vendor lists none), RENTED UNLISTED (a listing failed), RENTED UNVERIFIED (a record at a
  vendor with no key). A resource a standing record names is a RENTED STANDING line, not a finding.
reap: every record past its return_by and not standing is returned: exactly the handles it names
  (provider_id, spot_request, resources), each matched to one listed resource by id, region and name,
  never a fleet machine's or another record's; then its close line is written and it is removed. A
  handle it cannot match exactly is RENTED UNMATCHED and never touched. Lines: RENTED RETURNING,
  RENTED RETURNED (with the final cost), RENTED RETURN-FAILED, RENTED RETURN-PENDING, RENTED CLOSE-FAILED,
  then RENTED REAP due=<n> returned=<n> findings=<n> at=<time>. --dry-run returns nothing and prints
  RENTED WOULD-RETURN.
renew: moves return_by later (an RFC 3339 time, or +12h from now) and writes the renewal: who, when, why.
mail flags (all or none): --mail-to <a,b> --mail-from <address> --smtp <host:port> (STARTTLS required,
  logged in as --mail-from) --smtp-password-env <NAME> --state <file>. Both take --aws-skip-region <r,r>:
  regions not listed (an enabled region whose endpoint cannot be reached), each a RENTED SKIPPED line. Each finding is mailed when first
  seen and again every 6h while it lasts; a CLEARED mail follows once it is gone; RENTED RETURNED is
  mailed once.
Reads the store through nova-config, so run it as the plays run:
  nova-secrets exec --only NOVA_PG_PASSWORD -- nova-fleet rented
Exit: 0 listed, clean, returned or renewed; 1 check or reap has findings; 2 could not run (the record,
a refused argument, a mail not sent).
`

// now is the clock of the rented verbs; unit tests replace it.
var now = time.Now

// rentedRow is a rented row of the record as nova-config rented list --json prints its fields.
type rentedRow struct {
	Name        string `json:"name"`
	Provider    string `json:"provider"`
	ProviderID  string `json:"provider_id"`
	Market      string `json:"market"`
	SpotRequest string `json:"spot_request"`
	Address     string `json:"address"`
	User        string `json:"user"`
	Price       string `json:"price"`
	PriceFrom   string `json:"price_from"`
	Purpose     string `json:"purpose"`
	RentedBy    string `json:"rented_by"`
	RentedAt    string `json:"rented_at"`
	ReturnBy    string `json:"return_by"`
	Region      string `json:"region"`
	Resources   string `json:"resources"`
	Standing    string `json:"standing"`
	Renewal     string `json:"renewal"`
	Closed      string `json:"closed"`
}

// machineRow is what a machine row says of where it is: a box at a provider the record also holds as a machine (a
// standing cloud box) is matched by its name or its public address.
type machineRow struct {
	Name   string `json:"name"`
	Public string `json:"public"`
}

// machines reads the machine rows through nova-config at cfg.
func machines(cfg string, run cmdFunc) ([]machineRow, error) {
	out, why, c := run(cfg, []string{"machine", "list", "--json"}, os.Environ())
	if c != 0 {
		return nil, fmt.Errorf("nova-config machine list --json exit %d: %s", c, cmp.Or(oneLine(why), "(nothing on stderr)"))
	}
	var v struct {
		Items []struct{ Fields machineRow }
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, fmt.Errorf("nova-config machine list --json printed no JSON (%v)", err)
	}
	var rows []machineRow
	for _, it := range v.Items {
		rows = append(rows, it.Fields)
	}
	return rows, nil
}

// cmdFunc runs a program to its end: its stdout, stderr and exit code (outCmd).
type cmdFunc func(bin string, args, env []string) (string, string, int)

// record reads the open rented rows through nova-config at cfg, with the caller's environment. A row with its closed
// line written is a returned box, kept only as history, so every rented verb leaves it out.
func record(cfg string, run cmdFunc) ([]rentedRow, error) {
	out, why, c := run(cfg, []string{"rented", "list", "--json"}, os.Environ())
	if c != 0 {
		return nil, fmt.Errorf("nova-config rented list --json exit %d: %s", c, cmp.Or(oneLine(why), "(nothing on stderr)"))
	}
	var v struct {
		Items []struct{ Fields rentedRow }
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, fmt.Errorf("nova-config rented list --json printed no JSON (%v)", err)
	}
	var rows []rentedRow
	for _, it := range v.Items {
		if it.Fields.Closed == "" {
			rows = append(rows, it.Fields)
		}
	}
	return rows, nil
}

// bill is what a rented machine has cost by at: its hourly price times the hours since rented_at. Known is false
// when either is missing, and then the cost is not counted.
type bill struct {
	Name, Provider, ProviderID, Market, Price, PriceFrom, Purpose, ReturnBy string
	Hours, Rate, Cost                                                       float64
	Known, Past                                                             bool
}

func billOf(r rentedRow, at time.Time) bill {
	b := bill{Name: r.Name, Provider: r.Provider, ProviderID: r.ProviderID, Market: r.Market, Price: r.Price, PriceFrom: r.PriceFrom, Purpose: r.Purpose, ReturnBy: r.ReturnBy}
	t, terr := time.Parse(time.RFC3339, r.RentedAt)
	p, perr := strconv.ParseFloat(r.Price, 64)
	if terr == nil {
		b.Hours = max(at.Sub(t).Hours(), 0)
	}
	if perr == nil {
		b.Rate = p
	}
	if b.Known = terr == nil && perr == nil; b.Known {
		b.Cost = p * b.Hours
	}
	if t, err := time.Parse(time.RFC3339, r.ReturnBy); err == nil && at.After(t) {
		b.Past = true
	}
	return b
}

func dash(s string) string { return cmp.Or(s, "-") }

func usd(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

// rate is dollars an hour to the record's four places, without trailing zeros.
func rate(f float64) string { return strconv.FormatFloat(math.Round(f*1e4)/1e4, 'f', -1, 64) }

// listRented prints the rented rows of rows as at, as lines or one JSON object.
func listRented(rows []rentedRow, at time.Time, asJSON bool, w io.Writer) error {
	bills := []bill{}
	var total struct {
		Machines, Unknown, Past int
		Rate, Cost              float64
	}
	for _, r := range rows {
		b := billOf(r, at)
		bills = append(bills, b)
		total.Machines++
		total.Rate += b.Rate
		total.Cost += b.Cost
		if !b.Known {
			total.Unknown++
		}
		if b.Past {
			total.Past++
		}
	}
	if asJSON {
		out, err := json.MarshalIndent(map[string]any{"machines": bills, "total": total}, "", "  ")
		if err == nil {
			_, err = fmt.Fprintf(w, "%s\n", out)
		}
		return err
	}
	for _, b := range bills {
		cost, past := "unknown", ""
		if b.Known {
			cost = usd(b.Cost)
		}
		if b.Past {
			past = " PAST"
		}
		h := int(b.Hours * 60)
		purpose, _ := json.Marshal(b.Purpose) // ignored: a string always encodes
		fmt.Fprintf(w, "RENTED %s provider=%s id=%s market=%s age=%dh%02dm rate=%s price_from=%s cost=%s return_by=%s%s purpose=%s\n",
			b.Name, b.Provider, dash(b.ProviderID), dash(b.Market), h/60, h%60, dash(b.Price), dash(b.PriceFrom), cost, dash(b.ReturnBy), past, purpose)
	}
	_, err := fmt.Fprintf(w, "RENTED TOTAL machines=%d rate=%s cost=%s unknown=%d past=%d\n", total.Machines, rate(total.Rate), usd(total.Cost), total.Unknown, total.Past)
	return err
}

func runRented(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		if verb := args[0]; verb == "check" || verb == "reap" || verb == "renew" {
			cfg, err := lookPath("nova-config")
			if err != nil {
				fmt.Fprintf(stderr, "nova-fleet rented %s: nova-config is not on PATH (%v); run: nova-fleet check\n", verb, err)
				return 2
			}
			d := rentedDeps{run: outCmd, cfg: cfg, getenv: os.Getenv, now: now, hc: &http.Client{Timeout: time.Minute}, sleep: time.Sleep, send: sendMail}
			return map[string]func(rentedDeps, []string, io.Writer, io.Writer) int{"check": runRentedCheck, "reap": runRentedReap, "renew": runRentedRenew}[verb](d, args[1:], stdout, stderr)
		}
	}
	asJSON := false
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Fprint(stdout, rentedHelp)
			return 0
		case "--json":
			asJSON = true
		default:
			fmt.Fprintf(stderr, "nova-fleet rented: unexpected argument %s; run: nova-fleet rented -h\n", a)
			return 2
		}
	}
	cfg, err := lookPath("nova-config")
	if err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented: nova-config is not on PATH (%v); run: nova-fleet check\n", err)
		return 2
	}
	rows, err := record(cfg, outCmd)
	if err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented: the record cannot be read: %v; with the store's password in the environment (nova-secrets exec --only NOVA_PG_PASSWORD -- nova-fleet rented); run: nova-config rented list\n", err)
		return 2
	}
	if err := listRented(rows, now().UTC(), asJSON, stdout); err != nil {
		fmt.Fprintf(stderr, "nova-fleet rented: write the list: %v; run: nova-fleet rented > <a file>\n", err)
		return 2
	}
	return 0
}
