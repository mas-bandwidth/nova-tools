package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// vendorKeys are the environment names each vendor's key is read from; a vendor whose key is absent is not listed.
var vendorKeys = map[string][]string{
	"aws":      {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
	"hetzner":  {"HETZNER_CLOUD_TOKEN"},
	"latitude": {"LATITUDE_API_KEY"},
}

// vendors reaches the vendors' APIs: listing what bills, and returning one resource. hc carries every request (unit
// tests give it a transport that answers from fixtures); now is the clock AWS signatures are made with.
type vendors struct {
	hc     *http.Client
	getenv func(string) string
	now    func() time.Time
	// the base URLs; unit tests keep them, the transport answers
	hetznerURL, latitudeURL string
	awsURL                  func(region string) string
	// awsSkip are AWS regions not listed (--aws-skip-region): an enabled region whose endpoint cannot be reached
	awsSkip map[string]bool
}

func newVendors(hc *http.Client, getenv func(string) string, now func() time.Time) *vendors {
	return &vendors{hc: hc, getenv: getenv, now: now,
		hetznerURL: "https://api.hetzner.cloud/v1", latitudeURL: "https://api.latitude.sh",
		awsURL: func(region string) string { return "https://ec2." + region + ".amazonaws.com/" }}
}

func (v *vendors) has(vendor string) bool {
	for _, k := range vendorKeys[vendor] {
		if v.getenv(k) == "" {
			return false
		}
	}
	return true
}

// list lists every vendor whose key is given, each at once.
func (v *vendors) list(ctx context.Context) inventory {
	inv := inventory{Vendors: map[string]bool{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	add := func(rs []resource, fails []listFailure) {
		mu.Lock()
		defer mu.Unlock()
		inv.Resources = append(inv.Resources, rs...)
		inv.Failed = append(inv.Failed, fails...)
	}
	for vendor, fn := range map[string]func(context.Context) ([]resource, []listFailure){"aws": v.awsList, "hetzner": v.hetznerList, "latitude": v.latitudeList} {
		if !v.has(vendor) {
			continue
		}
		inv.Vendors[vendor] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			add(fn(ctx))
		}()
	}
	wg.Wait()
	slices.SortFunc(inv.Resources, func(a, b resource) int {
		return strings.Compare(a.Vendor+"/"+a.Region+"/"+a.Kind+"/"+a.ID, b.Vendor+"/"+b.Region+"/"+b.Kind+"/"+b.ID)
	})
	slices.SortFunc(inv.Failed, func(a, b listFailure) int { return strings.Compare(a.Vendor+a.Region, b.Vendor+b.Region) })
	return inv
}

// act returns one resource at its vendor: terminates, releases, deletes or cancels it.
func (v *vendors) act(ctx context.Context, r resource) error {
	switch r.Vendor {
	case "aws":
		return v.awsAct(ctx, r)
	case "hetzner":
		_, id, _ := strings.Cut(r.ID, ":")
		path := map[string]string{"server": "/servers/", "primary-ip": "/primary_ips/"}[r.Kind]
		return v.bearer(ctx, http.MethodDelete, v.hetznerURL+path+id, v.getenv("HETZNER_CLOUD_TOKEN"), nil)
	case "latitude":
		_, id, _ := strings.Cut(r.ID, ":")
		return v.bearer(ctx, http.MethodDelete, v.latitudeURL+"/servers/"+id, v.getenv("LATITUDE_API_KEY"), nil)
	}
	return fmt.Errorf("no way to return a %s %s", r.Vendor, r.Kind)
}

// bearer makes one request with a bearer token and decodes a JSON answer into out (nil: none read). An answer that
// is not 2xx is an error carrying the vendor's own words, never the token.
func (v *vendors) bearer(ctx context.Context, method, u, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := v.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %v", method, redactURL(u), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %v", method, redactURL(u), err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s: %s", method, redactURL(u), resp.Status, cut(oneLine(string(body)), 300))
	}
	if out == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s %s: the answer is not JSON (%v)", method, redactURL(u), err)
	}
	return nil
}

func redactURL(u string) string {
	if p, err := url.Parse(u); err == nil {
		p.RawQuery = ""
		return p.String()
	}
	return "(a vendor URL)"
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ---- Hetzner Cloud: servers and primary IPs ----

type hetznerPrice struct {
	Location string
	Hourly   struct{ Gross string } `json:"price_hourly"`
}

func (v *vendors) hetznerList(ctx context.Context) ([]resource, []listFailure) {
	tok := v.getenv("HETZNER_CLOUD_TOKEN")
	fail := func(err error) ([]resource, []listFailure) { return nil, []listFailure{{Vendor: "hetzner", Err: err}} }
	var pricing struct {
		Pricing struct {
			Currency   string
			PrimaryIPs []struct {
				Type   string
				Prices []hetznerPrice
			} `json:"primary_ips"`
		}
	}
	if err := v.bearer(ctx, http.MethodGet, v.hetznerURL+"/pricing", tok, &pricing); err != nil {
		return fail(err)
	}
	var out []resource
	for page := 1; page > 0; {
		var s struct {
			Servers []struct {
				ID        int64
				Name      string
				Status    string
				Created   time.Time
				PublicNet struct {
					IPv4 *struct {
						ID int64
						IP string
					}
				} `json:"public_net"`
				ServerType struct {
					Name   string
					Prices []hetznerPrice
				} `json:"server_type"`
				Datacenter struct{ Location struct{ Name string } }
			}
			Meta struct {
				Pagination struct {
					NextPage *int `json:"next_page"`
				}
			}
		}
		if err := v.bearer(ctx, http.MethodGet, fmt.Sprintf("%s/servers?per_page=50&page=%d", v.hetznerURL, page), tok, &s); err != nil {
			return fail(err)
		}
		for _, sv := range s.Servers {
			r := resource{Vendor: "hetzner", Kind: "server", ID: "server:" + strconv.FormatInt(sv.ID, 10), Region: sv.Datacenter.Location.Name,
				Name: sv.Name, State: sv.Status, Since: sv.Created, Currency: pricing.Pricing.Currency}
			if sv.PublicNet.IPv4 != nil {
				r.Public = sv.PublicNet.IPv4.IP
			}
			for _, p := range sv.ServerType.Prices {
				if p.Location == r.Region {
					r.Rate, r.RateKnown = parseRate(p.Hourly.Gross)
				}
			}
			out = append(out, r)
		}
		page = 0
		if n := s.Meta.Pagination.NextPage; n != nil {
			page = *n
		}
	}
	for page := 1; page > 0; {
		var s struct {
			PrimaryIPs []struct {
				ID           int64
				Name, IP     string
				Type         string
				AssigneeID   *int64 `json:"assignee_id"`
				AssigneeType string `json:"assignee_type"`
				Created      time.Time
				Datacenter   struct{ Location struct{ Name string } }
			} `json:"primary_ips"`
			Meta struct {
				Pagination struct {
					NextPage *int `json:"next_page"`
				}
			}
		}
		if err := v.bearer(ctx, http.MethodGet, fmt.Sprintf("%s/primary_ips?per_page=50&page=%d", v.hetznerURL, page), tok, &s); err != nil {
			return fail(err)
		}
		for _, ip := range s.PrimaryIPs {
			r := resource{Vendor: "hetzner", Kind: "primary-ip", ID: "primary_ip:" + strconv.FormatInt(ip.ID, 10), Region: ip.Datacenter.Location.Name,
				Name: ip.Name, Public: ip.IP, State: "unassigned", Since: ip.Created, Currency: pricing.Pricing.Currency}
			if ip.AssigneeID != nil && *ip.AssigneeID != 0 {
				r.State, r.Attached = "assigned", "server:"+strconv.FormatInt(*ip.AssigneeID, 10)
			}
			for _, t := range pricing.Pricing.PrimaryIPs {
				if t.Type != ip.Type {
					continue
				}
				for _, p := range t.Prices {
					if p.Location == r.Region {
						r.Rate, r.RateKnown = parseRate(p.Hourly.Gross)
					}
				}
			}
			out = append(out, r)
		}
		page = 0
		if n := s.Meta.Pagination.NextPage; n != nil {
			page = *n
		}
	}
	return out, nil
}

// ---- Latitude: servers ----

// latitudePage is the page size the server listing asks for; a shorter page is the last.
const latitudePage = 100

func (v *vendors) latitudeList(ctx context.Context) ([]resource, []listFailure) {
	tok := v.getenv("LATITUDE_API_KEY")
	var out []resource
	for page := 1; ; page++ {
		var s struct {
			Data []struct {
				ID         string
				Attributes struct {
					Hostname    string
					Status      string
					PrimaryIPv4 string    `json:"primary_ipv4"`
					CreatedAt   time.Time `json:"created_at"`
					Region      struct {
						Site struct{ Slug string }
					}
				}
			}
		}
		if err := v.bearer(ctx, http.MethodGet, fmt.Sprintf("%s/servers?page[size]=%d&page[number]=%d", v.latitudeURL, latitudePage, page), tok, &s); err != nil {
			return nil, []listFailure{{Vendor: "latitude", Err: err}}
		}
		for _, sv := range s.Data {
			a := sv.Attributes
			out = append(out, resource{Vendor: "latitude", Kind: "server", ID: "server:" + sv.ID, Region: a.Region.Site.Slug, Name: a.Hostname,
				State: a.Status, Public: a.PrimaryIPv4, Since: a.CreatedAt})
		}
		if len(s.Data) < latitudePage {
			return out, nil
		}
	}
}

// ---- AWS: EC2's query API, signed with Signature Version 4 ----

// awsRates are AWS's list prices in us-east-1, US dollars an hour (a GB-month price over 730 hours): an Elastic IP
// (every public IPv4 address, attached or not), and EBS storage per GB by volume type, and snapshot storage per GB.
// Other regions differ by a few percent; an instance's price is the record's, as no listing gives one.
var awsRates = map[string]float64{
	"eip":      0.005,
	"gp3":      0.08 / 730,
	"gp2":      0.10 / 730,
	"io1":      0.125 / 730,
	"io2":      0.125 / 730,
	"st1":      0.045 / 730,
	"sc1":      0.015 / 730,
	"standard": 0.05 / 730,
	"snapshot": 0.05 / 730,
}

// awsVersion is the EC2 API version the query calls name.
const awsVersion = "2016-11-15"

// awsError is EC2's error answer.
type awsError struct {
	Errors []struct{ Code, Message string } `xml:"Errors>Error"`
}

// awsCall makes one EC2 query call in region and decodes its XML answer into out.
func (v *vendors) awsCall(ctx context.Context, region, action string, params url.Values, out any) error {
	if params == nil {
		params = url.Values{}
	}
	params.Set("Action", action)
	params.Set("Version", awsVersion)
	body := params.Encode()
	endpoint := v.awsURL(region)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	awsSign(req, body, region, "ec2", v.getenv("AWS_ACCESS_KEY_ID"), v.getenv("AWS_SECRET_ACCESS_KEY"), v.getenv("AWS_SESSION_TOKEN"), v.now())
	resp, err := v.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s in %s: %v", action, region, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("%s in %s: read the answer: %v", action, region, err)
	}
	if resp.StatusCode/100 != 2 {
		var e awsError
		if xml.Unmarshal(raw, &e) == nil && len(e.Errors) > 0 {
			return fmt.Errorf("%s in %s: %s: %s", action, region, e.Errors[0].Code, oneLine(e.Errors[0].Message))
		}
		return fmt.Errorf("%s in %s: %s", action, region, resp.Status)
	}
	if out == nil {
		return nil
	}
	if err := xml.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s in %s: the answer is not EC2's XML (%v)", action, region, err)
	}
	return nil
}

// awsSign signs req with AWS Signature Version 4 (the host, content type and date headers, and the body's hash).
func awsSign(req *http.Request, body, region, service, key, secret, token string, at time.Time) {
	stamp := at.UTC().Format("20060102T150405Z")
	day := stamp[:8]
	req.Header.Set("X-Amz-Date", stamp)
	if token != "" {
		req.Header.Set("X-Amz-Security-Token", token)
	}
	sum := sha256.Sum256([]byte(body))
	signed := []string{"content-type", "host", "x-amz-date"}
	headers := "content-type:" + req.Header.Get("Content-Type") + "\nhost:" + req.URL.Host + "\nx-amz-date:" + stamp + "\n"
	if token != "" {
		signed = append(signed, "x-amz-security-token")
		headers += "x-amz-security-token:" + token + "\n"
	}
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, headers, strings.Join(signed, ";"), hex.EncodeToString(sum[:])}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	cs := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(cs[:])
	mac := func(k []byte, s string) []byte {
		h := hmac.New(sha256.New, k)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	k := mac(mac(mac(mac([]byte("AWS4"+secret), day), region), service), "aws4_request")
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/"+scope+", SignedHeaders="+strings.Join(signed, ";")+", Signature="+hex.EncodeToString(mac(k, toSign)))
}

type awsTag struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

func awsName(tags []awsTag) string {
	for _, t := range tags {
		if t.Key == "Name" {
			return t.Value
		}
	}
	return ""
}

func awsTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s) // ignored: a zero time is "not said"
	return t
}

// awsList lists every region EC2 says is enabled for the account, each at once.
func (v *vendors) awsList(ctx context.Context) ([]resource, []listFailure) {
	var regions struct {
		Names []string `xml:"regionInfo>item>regionName"`
	}
	if err := v.awsCall(ctx, "us-east-1", "DescribeRegions", nil, &regions); err != nil {
		return nil, []listFailure{{Vendor: "aws", Err: err}}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var out []resource
	var fails []listFailure
	for _, region := range regions.Names {
		if v.awsSkip[region] {
			fails = append(fails, listFailure{Vendor: "aws", Region: region, Err: fmt.Errorf("skipped"), Skipped: true})
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rs, err := v.awsRegion(ctx, region)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				fails = append(fails, listFailure{Vendor: "aws", Region: region, Err: err})
				return
			}
			out = append(out, rs...)
		}()
	}
	wg.Wait()
	return out, fails
}

// awsPages calls a paged action until it has no next token. page gives a fresh answer to decode into, where its
// next token lands, and what keeps the page once decoded.
func (v *vendors) awsPages(ctx context.Context, region, action string, params url.Values, page func() (any, *string, func())) error {
	for token := ""; ; {
		p := url.Values{}
		for k, vs := range params {
			p[k] = vs
		}
		if token != "" {
			p.Set("NextToken", token)
		}
		out, next, keep := page()
		if err := v.awsCall(ctx, region, action, p, out); err != nil {
			return err
		}
		keep()
		if token = *next; token == "" {
			return nil
		}
	}
}

// awsPaged lists every item of a paged action, decoded as T.
func awsPaged[T any](ctx context.Context, v *vendors, region, action string, params url.Values, items func(*T) ([]any, *string)) ([]any, error) {
	var all []any
	err := v.awsPages(ctx, region, action, params, func() (any, *string, func()) {
		t := new(T)
		_, next := items(t)
		return t, next, func() { got, _ := items(t); all = append(all, got...) }
	})
	return all, err
}

type awsInstance struct {
	ID     string   `xml:"instanceId"`
	Type   string   `xml:"instanceType"`
	State  string   `xml:"instanceState>name"`
	Launch string   `xml:"launchTime"`
	Public string   `xml:"ipAddress"`
	Spot   string   `xml:"spotInstanceRequestId"`
	Tags   []awsTag `xml:"tagSet>item"`
}

type awsVolume struct {
	ID     string `xml:"volumeId"`
	Size   int    `xml:"size"`
	Type   string `xml:"volumeType"`
	Status string `xml:"status"`
	Create string `xml:"createTime"`
	Attach []struct {
		Instance string `xml:"instanceId"`
	} `xml:"attachmentSet>item"`
	Tags []awsTag `xml:"tagSet>item"`
}

type awsSnapshot struct {
	ID     string   `xml:"snapshotId"`
	Size   int      `xml:"volumeSize"`
	Status string   `xml:"status"`
	Start  string   `xml:"startTime"`
	Desc   string   `xml:"description"`
	Tags   []awsTag `xml:"tagSet>item"`
}

type awsFleet struct {
	ID     string `xml:"spotFleetRequestId"`
	State  string `xml:"spotFleetRequestState"`
	Create string `xml:"createTime"`
}

type awsSpot struct {
	ID       string `xml:"spotInstanceRequestId"`
	State    string `xml:"state"`
	Instance string `xml:"instanceId"`
	Create   string `xml:"createTime"`
}

// awsRegion lists one region: instances (not terminated), Elastic IPs, volumes, the account's snapshots and images,
// spot fleets (not cancelled) and open or active spot requests.
func (v *vendors) awsRegion(ctx context.Context, region string) ([]resource, error) {
	var out []resource
	add := func(r resource) {
		r.Vendor, r.Region = "aws", region
		if r.Currency == "" {
			r.Currency = "usd"
		}
		out = append(out, r)
	}
	instances, err := awsPaged(ctx, v, region, "DescribeInstances", url.Values{"MaxResults": {"1000"}}, func(t *struct {
		Items []awsInstance `xml:"reservationSet>item>instancesSet>item"`
		Next  string        `xml:"nextToken"`
	}) ([]any, *string) {
		return anys(t.Items), &t.Next
	})
	if err != nil {
		return nil, err
	}
	for _, x := range instances {
		in := x.(awsInstance)
		if in.State == "terminated" {
			continue
		}
		fleet := in.Spot
		for _, t := range in.Tags {
			if t.Key == "aws:ec2spot:fleet-request-id" {
				fleet = t.Value
			}
		}
		add(resource{Kind: "instance", ID: in.ID, Name: awsName(in.Tags), State: in.State + " " + in.Type, Public: in.Public, Fleet: fleet, Since: awsTime(in.Launch)})
	}
	var addrs struct {
		Items []struct {
			Alloc    string   `xml:"allocationId"`
			IP       string   `xml:"publicIp"`
			Instance string   `xml:"instanceId"`
			Assoc    string   `xml:"associationId"`
			Tags     []awsTag `xml:"tagSet>item"`
		} `xml:"addressesSet>item"`
	}
	if err := v.awsCall(ctx, region, "DescribeAddresses", nil, &addrs); err != nil {
		return nil, err
	}
	for _, a := range addrs.Items {
		state := "unattached"
		if a.Assoc != "" {
			state = "attached"
		}
		add(resource{Kind: "eip", ID: a.Alloc, Name: awsName(a.Tags), Public: a.IP, State: state, Attached: a.Instance, Assoc: a.Assoc, Rate: awsRates["eip"], RateKnown: true})
	}
	volumes, err := awsPaged(ctx, v, region, "DescribeVolumes", url.Values{"MaxResults": {"500"}}, func(t *struct {
		Items []awsVolume `xml:"volumeSet>item"`
		Next  string      `xml:"nextToken"`
	}) ([]any, *string) {
		return anys(t.Items), &t.Next
	})
	if err != nil {
		return nil, err
	}
	for _, x := range volumes {
		vol := x.(awsVolume)
		r := resource{Kind: "volume", ID: vol.ID, Name: awsName(vol.Tags), State: vol.Status + " " + vol.Type + " " + strconv.Itoa(vol.Size) + "GB", Since: awsTime(vol.Create)}
		if p, ok := awsRates[vol.Type]; ok {
			r.Rate, r.RateKnown = p*float64(vol.Size), true
		}
		if len(vol.Attach) > 0 {
			r.Attached = vol.Attach[0].Instance
		}
		add(r)
	}
	snaps, err := awsPaged(ctx, v, region, "DescribeSnapshots", url.Values{"Owner.1": {"self"}, "MaxResults": {"1000"}}, func(t *struct {
		Items []awsSnapshot `xml:"snapshotSet>item"`
		Next  string        `xml:"nextToken"`
	}) ([]any, *string) {
		return anys(t.Items), &t.Next
	})
	if err != nil {
		return nil, err
	}
	for _, x := range snaps {
		sn := x.(awsSnapshot)
		add(resource{Kind: "snapshot", ID: sn.ID, Name: cmp.Or(awsName(sn.Tags), cut(sn.Desc, 60)), State: sn.Status + " " + strconv.Itoa(sn.Size) + "GB", Since: awsTime(sn.Start),
			Rate: awsRates["snapshot"] * float64(sn.Size), RateKnown: true})
	}
	var images struct {
		Items []struct {
			ID     string   `xml:"imageId"`
			Name   string   `xml:"name"`
			State  string   `xml:"imageState"`
			Create string   `xml:"creationDate"`
			Snaps  []string `xml:"blockDeviceMapping>item>ebs>snapshotId"`
		} `xml:"imagesSet>item"`
	}
	if err := v.awsCall(ctx, region, "DescribeImages", url.Values{"Owner.1": {"self"}}, &images); err != nil {
		return nil, err
	}
	for _, im := range images.Items {
		// an image bills as its snapshots, which are listed (and priced) themselves
		add(resource{Kind: "image", ID: im.ID, Name: im.Name, State: im.State, Parts: im.Snaps, Since: awsTime(im.Create), Rate: 0, RateKnown: true})
	}
	fleets, err := awsPaged(ctx, v, region, "DescribeSpotFleetRequests", url.Values{"MaxResults": {"1000"}}, func(t *struct {
		Items []awsFleet `xml:"spotFleetRequestConfigSet>item"`
		Next  string     `xml:"nextToken"`
	}) ([]any, *string) {
		return anys(t.Items), &t.Next
	})
	if err != nil {
		return nil, err
	}
	for _, x := range fleets {
		f := x.(awsFleet)
		if f.State == "cancelled" || f.State == "failed" {
			continue
		}
		// a fleet bills as its instances, which are listed themselves
		add(resource{Kind: "spot-fleet", ID: f.ID, State: f.State, Since: awsTime(f.Create), RateKnown: true})
	}
	spots, err := awsPaged(ctx, v, region, "DescribeSpotInstanceRequests", url.Values{"MaxResults": {"1000"}, "Filter.1.Name": {"state"}, "Filter.1.Value.1": {"open"}, "Filter.1.Value.2": {"active"}}, func(t *struct {
		Items []awsSpot `xml:"spotInstanceRequestSet>item"`
		Next  string    `xml:"nextToken"`
	}) ([]any, *string) {
		return anys(t.Items), &t.Next
	})
	if err != nil {
		return nil, err
	}
	for _, x := range spots {
		sp := x.(awsSpot)
		add(resource{Kind: "spot-request", ID: sp.ID, State: sp.State, Attached: sp.Instance, Since: awsTime(sp.Create), RateKnown: true})
	}
	return out, nil
}

func anys[T any](xs []T) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// awsAct returns one AWS resource: an instance is terminated, an Elastic IP disassociated (if attached) and released,
// a volume or snapshot deleted, an image deregistered, a spot fleet cancelled with its instances, a spot request
// cancelled.
func (v *vendors) awsAct(ctx context.Context, r resource) error {
	one := func(action, key, id string, extra ...string) error {
		p := url.Values{key: {id}}
		for i := 0; i+1 < len(extra); i += 2 {
			p.Set(extra[i], extra[i+1])
		}
		return v.awsCall(ctx, r.Region, action, p, nil)
	}
	switch r.Kind {
	case "instance":
		return one("TerminateInstances", "InstanceId.1", r.ID)
	case "eip":
		if r.Assoc != "" {
			if err := one("DisassociateAddress", "AssociationId", r.Assoc); err != nil {
				return err
			}
		}
		return one("ReleaseAddress", "AllocationId", r.ID)
	case "volume":
		return one("DeleteVolume", "VolumeId", r.ID)
	case "snapshot":
		return one("DeleteSnapshot", "SnapshotId", r.ID)
	case "image":
		return one("DeregisterImage", "ImageId", r.ID)
	case "spot-fleet":
		return one("CancelSpotFleetRequests", "SpotFleetRequestId.1", r.ID, "TerminateInstances", "true")
	case "spot-request":
		return one("CancelSpotInstanceRequests", "SpotInstanceRequestId.1", r.ID)
	}
	return fmt.Errorf("no way to return an aws %s", r.Kind)
}
