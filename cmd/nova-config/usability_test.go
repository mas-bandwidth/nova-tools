package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every verb path takes -h, --help and help <verb>: its usage, exit 0, nothing on stderr, no store needed.
func TestVerbHelp(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.env = map[string]string{}
	paths := [][]string{{"machine"}, {"service"}, {"friend"}, {"history"}, {"inventory"}, {"schema"}, {"help"}}
	for _, k := range []string{"machine", "service", "friend", "provider", "model"} {
		for _, op := range kindOps {
			paths = append(paths, []string{k, op})
		}
	}
	for _, p := range paths {
		want := "usage: nova-config " + p[0]
		for _, form := range [][]string{append(append([]string{}, p...), "-h"), append(append([]string{}, p...), "--help"), append([]string{"help"}, p...)} {
			code, out, errs := h.run(t, form...)
			assert.Equal(t, 0, code, "%v", form)
			assert.Empty(t, errs, "%v", form)
			assert.Contains(t, out, want, "%v", form)
		}
	}
	_, out, _ := h.run(t, "machine", "add", "--help")
	assert.Contains(t, out, "machine fields: name, address, public, user, os, arch, cores, roles, routes, runners, runner_scopes, windows_runners, windows_admin_runners, runner_env, runner_deploy_keys, admin, wsl_host, note")
	assert.Contains(t, out, "--user <text>")
	for _, p := range paths[6:] { // the banner names each verb path
		assert.Contains(t, usage, "nova-config "+strings.Join(p, " "))
	}
	code, _, errs := h.run(t, "help", "machine", "frobnicate")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "unknown verb")
}

func TestUsageErrorsAreOneLine(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	for _, args := range [][]string{{"machine", "list", "--nope"}, {"inventory", "--nope"}, {"history", "--nope"}, {"schema", "--nope"}, {"machine", "list", "--json", "--max", "3"}, {"history", "--since"}, {"history", "--max", "abc"}, {"history", "--max", "-1"},
		{"machine", "add", "x", "--actor", "a"}, {"machine"}, {"service", "wat"}, {"nonsense"}} {
		code, out, errs := h.run(t, args...)
		assert.Equal(t, 2, code, "%v", args)
		assert.Empty(t, out, "%v", args)
		assert.Equal(t, 1, strings.Count(errs, "\n"), "%v: %q", args, errs)
		assert.NotContains(t, errs, "Usage of")
		assert.NotContains(t, errs, "flag provided")
		assert.Contains(t, errs, "; run: nova-config", "%v", args)
	}
	_, _, errs := h.run(t, "nonsense")
	assert.Contains(t, errs, "machine, service, friend, harness, provider, model, rented, history, inventory, dash, schema, help; run: nova-config help")
}

// What is printed can be pasted back: argv is JSON, = is never escaped, free text is a JSON string.
func TestArgvAndValuesRoundTrip(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	argv := []string{"/bin/sh", "-c", "A=b echo \"x y\" <z> \u202e & \t"}
	raw, err := json.Marshal(argv)
	require.NoError(t, err)
	h.ok(t, "service", "add", "rt", "--machine", "bench-a", "--argv", string(raw), "--every", "5", "--actor", "t")
	out := h.ok(t, "service", "show", "rt")
	line := out[strings.Index(out, "argv=")+5:]
	line = line[:strings.Index(line, " seat=")]
	var back []string
	require.NoError(t, json.Unmarshal([]byte(line), &back), line)
	assert.Equal(t, argv, back)
	assert.NotContains(t, out, `\x3d`)
	assert.NotContains(t, out, "\u202e", "bidi controls are escaped")
	assert.Equal(t, `"" -> "the first"`, strings.TrimPrefix(strings.TrimSpace(strings.Split(h.ok(t, "machine", "set", "bench-a", "--note", "the first", "--actor", "t", "--dry-run"), "\n")[1]), "note: "))
	h.ok(t, "machine", "set", "bench-a", "--note", "k=v \"q\"", "--actor", "t")
	assert.Contains(t, h.ok(t, "machine", "list"), `note="k=v \"q\""`)
	assert.Equal(t, "-", value(""))
	assert.Equal(t, `"-"`, value("-"))
	assert.Equal(t, "a=b", value("a=b"))
	assert.Equal(t, `"a b"`, value("a b"))
}

func TestEnvAndLog(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "service", "add", "e1", "--machine", "bench-a", "--argv", `["sh","-c","echo ${#HOME} {# x #} {{ y }}"]`, "--every", "5", "--env", `{"B_VAR":"2","A_VAR":"x=y z"}`, "--log", "/var/log/e1.log", "--actor", "t")
	assert.Equal(t, `{"A_VAR":"x=y z","B_VAR":"2"}`, h.st.rows["service"]["e1"].F["env"], "keys sorted, canonical")
	_, out, _ := h.run(t, "inventory", "--host", "bench-a")
	assert.JSONEq(t, `{"ansible_host":"bench-a","ansible_user":"nova","runners":0,"nova_services":[{"name":"e1","argv":[{"__ansible_unsafe":"sh"},{"__ansible_unsafe":"-c"},{"__ansible_unsafe":"echo ${#HOME} {# x #} {{ y }}"}],"seat":"","keys":[],"every":5,"keepalive":false,"enabled":true,
		"env":{"A_VAR":{"__ansible_unsafe":"x=y z"},"B_VAR":{"__ansible_unsafe":"2"}},"log":{"__ansible_unsafe":"/var/log/e1.log"},"user":""}]}`, out)
	h.ok(t, "service", "set", "e1", "--env", "{}", "--log", "", "--actor", "t")
	_, out, _ = h.run(t, "inventory", "--host", "bench-a")
	assert.Contains(t, out, `"__ansible_unsafe": "~/.local/state/nova/services/e1.log"`)
	for _, bad := range []string{`{"1A":"1"}`, `{"A-B":"1"}`, `{"A":1}`, `["A"]`, `A=1`, `{"A":"1"} x`} {
		code, _, errs := h.run(t, "service", "set", "e1", "--env", bad, "--actor", "t")
		assert.Equal(t, 2, code, bad)
		assert.Contains(t, errs, "--env", bad)
	}
	code, _, errs := h.run(t, "service", "set", "e1", "--log", "relative.log", "--actor", "t")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "--log")
	assert.NoError(t, func() error { _, err := kinds["service"].fields[7].canonical(`{"_X9":"v"}`); return err }())
}

func TestHistory(t *testing.T) {
	t.Parallel()
	h := fleet(t) // writes 1..3: add bench-a, add bench-b, add service member-b
	h.ok(t, "service", "set", "member-b", "--enabled", "false", "--actor", "a1", "--reason", "rest it")
	h.ok(t, "machine", "remove", "bench-a", "--actor", "a2")
	out := h.ok(t, "history", "service")
	assert.Equal(t, "HISTORY at=2026-01-02T00:00:04Z actor=a1 kind=service name=member-b op=set rev=4\n  enabled: true -> false\n  reason: \"rest it\"\n"+
		"HISTORY at=2026-01-02T00:00:03Z actor=t kind=service name=member-b op=add rev=3\n"+
		"  machine: \"bench-b\"\n  argv: [\"/usr/bin/env\",\"A=b\",\"prog\"]\n  seat: \"s-b\"\n  keys: \"A_KEY,B_KEY\"\n  every: 0\n  keepalive: true\n  enabled: true\n  env: {}\n  log: \"\"\n  url: \"\"\n  aliases: \"\"\n  description: \"\"\n  user: \"\"\n"+
		"CONFIG HISTORY rows=2\n", out)
	out = h.ok(t, "history")
	assert.True(t, strings.HasPrefix(out, "HISTORY at=2026-01-02T00:00:05Z actor=a2 kind=machine name=bench-a op=remove rev=5\n  address: \"\"\n  public: \"\"\n  user: \"nova\"\n"), out)
	assert.Equal(t, 5, strings.Count(out, "HISTORY at="))
	assert.Equal(t, 1, strings.Count(h.ok(t, "history", "machine", "bench-b"), "HISTORY at="))
	assert.Equal(t, 2, strings.Count(h.ok(t, "history", "--since", "2026-01-02T00:00:04Z"), "HISTORY at="), "RFC 3339 since")
	assert.Equal(t, 5, strings.Count(h.ok(t, "history", "--since", "24h"), "HISTORY at="), "the harness's now is 2026-01-03T00:00:00Z")
	assert.Equal(t, 0, strings.Count(h.ok(t, "history", "--since", "1m"), "HISTORY at="))
	out = h.ok(t, "history", "--max", "2")
	assert.Equal(t, 2, strings.Count(out, "HISTORY at="))
	assert.Contains(t, out, "CONFIG HISTORY rows=2 more=true")
	assert.Contains(t, h.ok(t, "history", "--max", "5"), "CONFIG HISTORY rows=5\n")
	assert.Contains(t, h.ok(t, "history", "--max", "0"), "CONFIG HISTORY rows=5\n")
	_, _, errs := h.run(t, "history", "--max", "abc")
	assert.Equal(t, "nova-config history: --max \"abc\": not a valid value; "+historyHint+"; run: nova-config history -h\n", errs)
	for _, args := range [][]string{{"history", "--since", "yesterday"}, {"history", "agent"}, {"history", "service", "a", "b"}} {
		code, _, errs := h.run(t, args...)
		assert.Equal(t, 2, code, "%v", args)
		assert.Contains(t, errs, "nova-config history: ")
	}
}

// A history row of a kind this tool does not know prints like any other: its kind as stored, its fields as text.
func TestHistoryPrintsARowOfAnUnknownKind(t *testing.T) {
	t.Parallel()
	h := fleet(t) // writes 1..3
	h.st.history = append(h.st.history, change{"gadget", "g1", "set", "t", map[string]string{"size": "1"}, map[string]string{"size": "2", "reason": "grow it"}})
	out := h.ok(t, "history")
	assert.True(t, strings.HasPrefix(out, "HISTORY at=2026-01-02T00:00:04Z actor=t kind=gadget name=g1 op=set rev=4\n  size: \"1\" -> \"2\"\n  reason: \"grow it\"\n"+
		"HISTORY at=2026-01-02T00:00:03Z actor=t kind=service name=member-b op=add rev=3\n"), out)
	assert.True(t, strings.HasSuffix(out, "CONFIG HISTORY rows=4\n"), out)
	assert.Equal(t, 4, strings.Count(out, "HISTORY at="))
}

func TestParseSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"90m": now.Add(-90 * time.Minute), "24h": now.Add(-24 * time.Hour), "7d": now.Add(-7 * 24 * time.Hour),
		"2026-03-01T00:00:00Z": time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
	} {
		got, err := parseSince(in, now)
		require.NoError(t, err, in)
		assert.True(t, want.Equal(got), in)
	}
	for _, bad := range []string{"", "0h", "-5m", "xd", "2026-03-01", "soon"} {
		_, err := parseSince(bad, now)
		assert.Error(t, err, bad)
	}
}

// pe is a constructed pgconn.PgError, the way the driver returns one.
func pe(code, msg string) *pgconn.PgError {
	return &pgconn.PgError{Severity: "ERROR", Code: code, Message: msg}
}

func TestOpenPGRefusesABadDSN(t *testing.T) {
	t.Parallel()
	_, err := openPG(t.Context(), "postgres://u:secret@h:99999/x", "")
	assert.EqualError(t, err, "the postgres dsn is wrong: port 99999 out of range")
}

func TestDiagnose(t *testing.T) {
	t.Parallel()
	service := kinds["service"]
	machine := kinds["machine"]
	after := Row{Name: "l1", F: map[string]string{"machine": "ghost"}}
	err := diagnose(pe("23503", "insert violates foreign key"), service, "add", "l1", after, []string{"a", "b", "c"}, nil)
	assert.EqualError(t, err, "no machine ghost; the machines are a,b,c; run: nova-config machine add ghost --user <user>")
	assert.EqualError(t, diagnose(pe("23503", "x"), service, "set", "l1", after, nil, nil), "no machine ghost; the machines are (none); run: nova-config machine add ghost --user <user>")
	err = diagnose(pe("23503", "delete violates foreign key"), machine, "remove", "m1", Row{}, nil, []string{"l1", "l2"})
	assert.EqualError(t, err, "machine m1 still runs services l1,l2; remove them first: nova-config service remove l1 --actor <you>")
	err = diagnose(pe("23505", "duplicate key value violates unique constraint"), machine, "add", "m1", Row{}, nil, nil)
	assert.EqualError(t, err, "machine m1 exists; use: nova-config machine set m1")
	err = diagnose(pe("23514", "new row violates\ncheck constraint \"x\""), machine, "add", "m1", Row{}, nil, nil)
	assert.EqualError(t, err, `machine m1: the store refused the row: new row violates check constraint "x"; read the constraint, then give a value it takes; run: psql "$NOVA_PG_DSN" -c '\d config.machines'`)
	for _, e := range []error{err, diagnose(pe("23503", "x"), machine, "remove", "m1", Row{}, nil, []string{"l1"})} {
		var r refusal
		assert.True(t, errors.As(e, &r), "a constraint is a refusal, exit 1")
	}
}

func TestOneLine(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "a b c", oneLine("a\n  b\tc\n"))
}

// A set with a malformed value names that value and nothing else: the row is checked once the values are on it.
func TestSetNamesOnlyTheValuesGiven(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "friend", "add", "friend-a", "--harness", "h", "--actor", "t")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"friend", "set", "friend-a", "--enabled", "abc", "--actor", "t"}, `nova-config friend set: --enabled "abc": want true or false; ` + kinds["friend"].fieldsLine() + "; run: nova-config friend set -h\n"},
		{[]string{"service", "set", "member-b", "--keepalive", "true", "--env", "nope", "--actor", "t"},
			`nova-config service set: --env: want a JSON object of NAME to value strings: '{"NAME":"value"}'; ` + kinds["service"].fieldsLine() + "; run: nova-config service set -h\n"},
	} {
		code, out, errs := h.run(t, c.args...)
		assert.Equal(t, 2, code, "%v", c.args)
		assert.Empty(t, out, "%v", c.args)
		assert.Equal(t, c.want, errs, "%v", c.args)
	}
}

// A set that changes nothing writes nothing: no history row, and it says so.
func TestNoOpSetWritesNothing(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	n := len(h.st.history)
	assert.Equal(t, "CONFIG SET kind=machine name=bench-a changed=none rev=unchanged\n", h.ok(t, "machine", "set", "bench-a", "--user", "nova", "--actor", "a"))
	assert.Equal(t, "CONFIG SET kind=machine name=bench-a changed=none rev=unchanged\n", h.ok(t, "machine", "set", "bench-a", "--roles", "services,bench", "--cores", "default", "--actor", "a"), "canonical values compare, not the text given")
	assert.Len(t, h.st.history, n)
	out := h.ok(t, "machine", "set", "bench-a", "--user", "nova", "--note", "x", "--actor", "a")
	assert.Equal(t, "CONFIG SET kind=machine name=bench-a rev=4 changed=note\n", out, "only the field that differs is named")
	assert.Len(t, h.st.history, n+1)
}

func TestDSNPasswordRefused(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.env["NOVA_PG_DSN"] = "postgres://u:hunter2@db/x"
	code, out, errs := h.run(t, "machine", "list")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Equal(t, "nova-config machine list: NOVA_PG_DSN carries a password; remove it and set NOVA_PG_PASSWORD; run: nova-config machine list -h\n", errs)
	h.env["NOVA_PG_DSN"] = "postgres://u@db/x?password=hunter2"
	code, _, errs = h.run(t, "inventory")
	assert.Equal(t, 2, code)
	assert.NotContains(t, errs, "hunter2")
	assert.Contains(t, errs, "nova-config inventory: NOVA_PG_DSN carries a password")
}

// TestABadBooleanIsRefusedInTheToolsWords: a boolean flag given a value that is not one is
// refused as any bad value is, never in the flag package's words.
func TestABadBooleanIsRefusedInTheToolsWords(t *testing.T) {
	t.Parallel()
	h := newHarness()
	code, _, errs := h.run(t, "machine", "list", "--json=maybe")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "nova-config machine list: --json \"maybe\": not a valid value; ")
}
