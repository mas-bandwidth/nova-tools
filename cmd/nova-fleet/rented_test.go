package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// at is the tests' clock: 1000 seconds after the Unix epoch.
var at = time.Unix(1000, 0).UTC()

func stamp(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

// rentedRows is a record with one box of each kind a listing meets.
func rentedRows() []rentedRow {
	return []rentedRow{
		{Name: "spill-1", Provider: "aws", ProviderID: "i-0abc", Market: "spot", Price: "0.60", PriceFrom: "provider", Purpose: "load rows",
			RentedBy: "alice", RentedAt: stamp(-90 * time.Minute), ReturnBy: stamp(time.Hour)},
		{Name: "bench-x", Provider: "latitude", ProviderID: "sv_1", Price: "4.06", PriceFrom: "recalled", Purpose: "XDP pair",
			RentedBy: "alice", RentedAt: stamp(-3 * time.Hour), ReturnBy: stamp(-time.Minute)},
		{Name: "spill-2", Provider: "aws", Market: "on-demand", Purpose: "mutation", RentedBy: "alice", RentedAt: stamp(-30 * time.Minute)},
		{Name: "spill-3", Provider: "aws", Market: "on-demand", Price: "0.0049", PriceFrom: "recalled", Purpose: "a row edited by hand", RentedBy: "alice"},
	}
}

// The listing names every rented machine with its age, rate, cost so far and whether it is past its return-by, and a
// total.
func TestRentedListsCostAgeAndPast(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, listRented(rentedRows(), at, false, &out))
	assert.Equal(t, `RENTED spill-1 provider=aws id=i-0abc market=spot age=1h30m rate=0.60 price_from=provider cost=0.90 return_by=1970-01-01T01:16:40Z purpose="load rows"
RENTED bench-x provider=latitude id=sv_1 market=- age=3h00m rate=4.06 price_from=recalled cost=12.18 return_by=1970-01-01T00:15:40Z PAST purpose="XDP pair"
RENTED spill-2 provider=aws id=- market=on-demand age=0h30m rate=- price_from=- cost=unknown return_by=- purpose="mutation"
RENTED spill-3 provider=aws id=- market=on-demand age=0h00m rate=0.0049 price_from=recalled cost=unknown return_by=- purpose="a row edited by hand"
RENTED TOTAL machines=4 rate=4.6649 cost=13.08 unknown=2 past=1
`, out.String())
}

// --json is the same listing as one object.
func TestRentedJSON(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, listRented(rentedRows(), at, true, &out))
	var v struct {
		Machines []bill
		Total    struct {
			Machines, Unknown, Past int
			Rate, Cost              float64
		}
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &v))
	require.Len(t, v.Machines, 4)
	assert.True(t, v.Machines[1].Past)
	assert.InDelta(t, 12.18, v.Machines[1].Cost, 0.001)
	assert.Equal(t, 4, v.Total.Machines)
	assert.Equal(t, 2, v.Total.Unknown)
	assert.InDelta(t, 4.6649, v.Total.Rate, 0.00001)
	assert.False(t, v.Machines[2].Known)
}

// No rented machine is a total of none, not an empty answer.
func TestRentedNone(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, listRented(nil, at, false, &out))
	assert.Equal(t, "RENTED TOTAL machines=0 rate=0 cost=0.00 unknown=0 past=0\n", out.String())
}

// The record is read through nova-config; a failed read carries its cause.
func TestRecordReadsNovaConfig(t *testing.T) {
	t.Parallel()
	var got []string
	run := func(bin string, args, env []string) (string, string, int) {
		got = append([]string{bin}, args...)
		return `{"items":[{"fields":{"name":"spill-1","provider":"aws","price":"0.59"}}]}`, "", 0
	}
	rows, err := record("/bin/nova-config", run)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/nova-config", "rented", "list", "--json"}, got)
	assert.Equal(t, []rentedRow{{Name: "spill-1", Provider: "aws", Price: "0.59"}}, rows)

	_, err = record("/bin/nova-config", func(string, []string, []string) (string, string, int) {
		return "", "nova-config: unknown verb \"rented\"; run: nova-config help", 2
	})
	assert.EqualError(t, err, "nova-config rented list --json exit 2: nova-config: unknown verb \"rented\"; run: nova-config help", "an older nova-config, with no rented rows, is refused: never a fleet with none rented")
	_, err = record("/bin/nova-config", func(string, []string, []string) (string, string, int) { return "MACHINE", "", 0 })
	assert.ErrorContains(t, err, "printed no JSON")
	_, err = record("/bin/nova-config", func(string, []string, []string) (string, string, int) { return "", "", 2 })
	assert.EqualError(t, err, "nova-config rented list --json exit 2: (nothing on stderr)")
}

// A record with its closed line written is a returned box: it is not listed, not counted in the total and never PAST,
// though its return_by has gone by.
func TestRentedClosedRecordIsNotListed(t *testing.T) {
	t.Parallel()
	run := func(string, []string, []string) (string, string, int) {
		return `{"items":[` +
			`{"fields":{"name":"spill-1","provider":"aws","price":"0.60","rented_at":"` + stamp(-2*time.Hour) + `","return_by":"` + stamp(-time.Hour) + `"}},` +
			`{"fields":{"name":"spill-2","provider":"aws","price":"0.50","rented_at":"` + stamp(-2*time.Hour) + `","return_by":"` + stamp(-time.Hour) + `","closed":"returned by hand"}}` +
			`]}`, "", 0
	}
	rows, err := record("/bin/nova-config", run)
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, listRented(rows, at, false, &out))
	assert.NotContains(t, out.String(), "spill-2")
	assert.Contains(t, out.String(), "RENTED spill-1 ")
	assert.Contains(t, out.String(), "RENTED TOTAL machines=1 rate=0.6 cost=1.20 unknown=0 past=1\n")
	if d := due(rows, at); assert.Len(t, d, 1, "reap returns only the open record") {
		assert.Equal(t, "spill-1", d[0].Name)
	}
}

// An argument rented does not take is refused, naming it; -h prints the help.
func TestRentedArguments(t *testing.T) {
	t.Parallel()
	var o, e bytes.Buffer
	assert.Equal(t, 2, runRented([]string{"--all"}, &o, &e))
	assert.Equal(t, "nova-fleet rented: unexpected argument --all; run: nova-fleet rented -h\n", e.String())
	o.Reset()
	assert.Equal(t, 0, runRented([]string{"-h"}, &o, &e))
	assert.Equal(t, rentedHelp, o.String())
}

// A hetzner box kept standing has no return_by: it is listed with its cost like any box, and is never PAST.
func TestRentedHetznerWithoutReturnBy(t *testing.T) {
	t.Parallel()
	rows := []rentedRow{{Name: "virtualgo", Provider: "hetzner", ProviderID: "12345678", Price: "0.016", PriceFrom: "recalled",
		Purpose: "Virtual Go game backend", RentedBy: "alice", RentedAt: stamp(-2 * time.Hour)}}
	var out bytes.Buffer
	require.NoError(t, listRented(rows, at, false, &out))
	assert.Equal(t, `RENTED virtualgo provider=hetzner id=12345678 market=- age=2h00m rate=0.016 price_from=recalled cost=0.03 return_by=- purpose="Virtual Go game backend"
RENTED TOTAL machines=1 rate=0.016 cost=0.03 unknown=0 past=0
`, out.String())
	b := billOf(rows[0], at.Add(24*365*time.Hour))
	assert.False(t, b.Past, "a year on, still not past")
	assert.True(t, b.Known)
}
