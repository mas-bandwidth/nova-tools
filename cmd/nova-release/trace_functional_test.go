//go:build functional

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFunctionalRunsAreBehavioursOfTheModels runs publish and watch on real git through the paths the models in tla/
// cover (a clean publish, a run that stopped after its push, one that stopped before its release, a refused push and
// its retry, a tag-only release, drift that is mailed, clears and returns, a failed send, a mirror stuck two runs in a
// row) and renders each ledger and mail decision the code made as tla/PublishLog.tla and tla/WatchLog.tla. The
// committed files must be the same; PublishTrace.tla and WatchTrace.tla check every row is the models' decision.
// RELEASE_UPDATE_LOG=1 rewrites them.
func TestFunctionalRunsAreBehavioursOfTheModels(t *testing.T) {
	t.Parallel()
	var pub []publishStep
	var wat []watchStep
	hook := func(f *fx) {
		f.r.e.tracePublish = func(s publishStep) { pub = append(pub, s) }
		f.r.e.traceWatch = func(s watchStep) { wat = append(wat, s) }
	}

	// A clean publish.
	f := newFx(t)
	hook(f)
	f.base(nil)
	f.tagAndPush(true)
	f.releaseRoutes()
	require.Equal(t, 0, f.publish(), f.r.err.String())

	// A run that stopped right after its push (what it leaves: GitHub holds the refs, the ledger the intent).
	f = newFx(t)
	hook(f)
	_, b := f.base(nil)
	f.tagAndPush(true)
	tagObj := f.git(f.work, "rev-parse", "refs/tags/v1.0.0")
	f.git(f.work, "push", "-q", "file://"+f.gh, "main", "refs/tags/v1.0.0")
	f.r.write("ledger.tsv", strings.Join([]string{
		"1970-01-01T00:00:01Z\texample-org/widget\trefs/heads/main\t" + f.git(f.work, "rev-parse", "HEAD~1") + "\tbaseline",
		"1970-01-01T00:00:02Z\texample-org/widget\trefs/heads/main\t" + b + "\tpublish v1.0.0 pending",
		"1970-01-01T00:00:02Z\texample-org/widget\trefs/tags/v1.0.0\t" + tagObj + "\tpublish v1.0.0 pending", ""}, "\n"))
	f.releaseRoutes()
	require.Equal(t, 0, f.publish(), f.r.err.String())

	// A run that stopped before its release, and the run that finishes it.
	f = newFx(t)
	hook(f)
	f.base(nil)
	f.tagAndPush(true)
	f.r.h.on("GET "+f.api("/repos/example-org/widget/releases/tags/v1.0.0"), 404, `{"message":"Not Found"}`)
	f.r.h.on("POST "+f.api("/repos/example-org/widget/releases"), 502, `{"message":"Bad Gateway"}`)
	require.Equal(t, 2, f.publish())
	f.releaseRoutes()
	require.Equal(t, 0, f.publish(), f.r.err.String())

	// A push GitHub refuses, and the run after it.
	f = newFx(t)
	hook(f)
	f.base(nil)
	f.tagAndPush(true)
	hookFile := filepath.Join(f.gh, "hooks", "pre-receive")
	require.NoError(t, os.WriteFile(hookFile, []byte("#!/bin/sh\nexit 1\n"), 0o755))
	f.releaseRoutes()
	require.Equal(t, 1, f.publish())
	require.NoError(t, os.Remove(hookFile))
	require.Equal(t, 0, f.publish(), f.r.err.String())

	// A tag whose commit GitHub's main holds already: only the tag is pushed.
	f = newFx(t)
	hook(f)
	f.base(nil)
	f.tagAndPush(true)
	f.git(f.work, "push", "-q", "file://"+f.gh, "main")
	require.Equal(t, 0, f.r.run("baseline", "example-org/widget", "--ledger", f.r.path("ledger.tsv"), "--github", f.ghBase), f.r.err.String())
	f.releaseRoutes()
	require.Equal(t, 0, f.publish(), f.r.err.String())

	// Drift: mailed to two recipients, still there, cleared, back again; then a send that fails and is retried.
	f = newFx(t)
	hook(f)
	f.base(nil)
	require.Equal(t, 0, f.r.run("baseline", "example-org/widget", "--ledger", f.r.path("ledger.tsv"), "--github", f.ghBase), f.r.err.String())
	watch := []string{"watch", "--ledger", f.r.path("ledger.tsv"), "--state", f.r.path("state"), "--switched", "example-org/widget", "--github", f.ghBase,
		"--to", "alice@example.com", "--to", "bob@example.com", "--from", "watch@example.com", "--smtp", "mail.example.com:587"}
	require.Equal(t, 0, f.r.run(watch...))
	f.git(f.work, "push", "-q", "file://"+f.gh, "HEAD:refs/heads/rogue")
	require.Equal(t, 1, f.r.run(watch...))
	require.Equal(t, 1, f.r.run(watch...))
	f.git(f.work, "push", "-q", "file://"+f.gh, ":refs/heads/rogue")
	require.Equal(t, 0, f.r.run(watch...))
	f.git(f.work, "push", "-q", "file://"+f.gh, "HEAD:refs/heads/rogue")
	require.Equal(t, 1, f.r.run(watch...))
	f.git(f.work, "push", "-q", "file://"+f.gh, "HEAD~1:refs/heads/other")
	f.r.mailErr = errors.New("connection refused")
	require.Equal(t, 2, f.r.run(watch...))
	f.r.mailErr = nil
	require.Equal(t, 1, f.r.run(watch...))

	// A mirror: GitHub ahead of the gate one run (a lag), two runs (stuck, mailed), then caught up.
	f = newFx(t)
	hook(f)
	f.base(nil)
	f.git(f.work, "push", "-q", "file://"+f.gh, "main")
	mirror := []string{"watch", "--ledger", f.r.path("ledger.tsv"), "--state", f.r.path("state"), "--mirrored", "example-org/widget=" + f.gateURL,
		"--github", f.ghBase, "--to", "alice@example.com", "--from", "watch@example.com", "--smtp", "mail.example.com:587"}
	require.Equal(t, 0, f.r.run(mirror...))
	require.Equal(t, 1, f.r.run(mirror...))
	require.Equal(t, 1, f.r.run(mirror...))
	f.git(f.work, "push", "-q", f.gateURL, "main")
	require.Equal(t, 0, f.r.run(mirror...))

	for file, got := range map[string]string{"tla/PublishLog.tla": publishLog(pub), "tla/WatchLog.tla": watchLog(wat)} {
		if os.Getenv("RELEASE_UPDATE_LOG") == "1" {
			require.NoError(t, os.WriteFile(file, []byte(got), 0o644))
			continue
		}
		want, err := os.ReadFile(file)
		require.NoError(t, err)
		if string(want) != got {
			t.Errorf("the decisions the code made are not the ones %s holds: the code and the model have drifted. "+
				"Change both together, then rewrite the log and run TLC on it; run: RELEASE_UPDATE_LOG=1 go test -tags functional -run TestFunctionalRunsAreBehavioursOfTheModels ./cmd/nova-release && tests/tla/check.sh <jar> cmd/nova-release/tla", file)
		}
	}
}

func tlaSet(items []string) string {
	sort.Strings(items)
	return "{" + strings.Join(items, ", ") + "}"
}

// publishLog renders each distinct decision, in the order first made, in the model's terms: a ref is "main" or "tag",
// a sha "target" (what publish writes there), "none" (absent) or "start" (anything else), a ledger line's kind "base",
// "pending" or "done".
func publishLog(steps []publishStep) string {
	name := func(ref string) string {
		if ref == "refs/heads/main" {
			return `"main"`
		}
		return `"tag"`
	}
	seen := map[string]bool{}
	var rows []string
	for _, s := range steps {
		want := map[string]string{}
		for _, t := range s.targets {
			want[t.ref] = t.sha
		}
		tok := func(ref, sha string) string {
			switch sha {
			case "":
				return `"none"`
			case want[ref]:
				return `"target"`
			}
			return `"start"`
		}
		newest := func(ref string) string {
			n, ok := s.newest[ref]
			if !ok {
				return `N("none", "none")`
			}
			kind := `"done"`
			if n.source == "baseline" {
				kind = `"base"`
			} else if isPending(n.source) {
				kind = `"pending"`
			}
			return "N(" + tok(ref, n.sha) + ", " + kind + ")"
		}
		var push, wrote []string
		for _, p := range s.push {
			push = append(push, name(p.ref))
		}
		for _, w := range s.wrote {
			wrote = append(wrote, name(w.ref))
		}
		main, tag := s.targets[0].ref, s.targets[1].ref
		row := fmt.Sprintf("P(%q, %s, %s, %s, %s, %s, %s)", s.stage, tok(main, s.github[main]), tok(tag, s.github[tag]),
			newest(main), newest(tag), tlaSet(push), tlaSet(wrote))
		if !seen[row] {
			seen[row] = true
			rows = append(rows, row)
		}
	}
	return `------------------------------ MODULE PublishLog ------------------------------
(* The ledger decisions publish made in trace_functional_test.go, distinct and in the order first made: the stage *)
(* ("plan" before the push, "confirm" after it), GitHub's main and tag as read, the ledger's newest line for each,  *)
(* the refs pushed and the refs a line was written for. Written by the test (RELEASE_UPDATE_LOG=1);                 *)
(* PublishTrace.tla checks each is the decision of Publish.tla.                                                     *)
N(sha, kind) == [sha |-> sha, kind |-> kind]
P(stage, gm, gt, nm, nt, push, wrote) == [stage |-> stage, github |-> [main |-> gm, tag |-> gt],
                                          newest |-> [main |-> nm, tag |-> nt], push |-> push, wrote |-> wrote]
PublishSteps == <<
    ` + strings.Join(rows, ",\n    ") + `
>>
=============================================================================
`
}

// watchLog renders each distinct run, in the order first made, with mirror differences, findings and recipients
// named by first appearance (d1, k1, r1, ...).
func watchLog(steps []watchStep) string {
	names := map[string]string{}
	count := map[string]int{}
	name := func(prefix, s string) string {
		if n, ok := names[prefix+s]; ok {
			return n
		}
		count[prefix]++
		n := fmt.Sprintf("%q", fmt.Sprintf("%s%d", prefix, count[prefix]))
		names[prefix+s] = n
		return n
	}
	set := func(prefix string, items []string) string {
		var out []string
		for _, i := range items {
			out = append(out, name(prefix, i))
		}
		return tlaSet(out)
	}
	pairs := func(items []string) string {
		var out []string
		for _, i := range items {
			k, r, _ := strings.Cut(i, "\t")
			out = append(out, "<<"+name("k", k)+", "+name("r", r)+">>")
		}
		return tlaSet(out)
	}
	seen := map[string]bool{}
	var rows []string
	for _, s := range steps {
		row := fmt.Sprintf("W(%s, %s, %s, %s, %s, %s, %s, %s, %s)", set("d", s.differBefore), set("d", s.differNow), set("d", s.stuck),
			set("k", s.current), set("r", s.recipients), pairs(s.mailedBefore), pairs(s.tried), pairs(s.sent), pairs(s.mailedAfter))
		if !seen[row] {
			seen[row] = true
			rows = append(rows, row)
		}
	}
	return `------------------------------- MODULE WatchLog -------------------------------
(* The runs watch made in trace_functional_test.go, distinct and in the order first made: the mirror differences  *)
(* seen the run before and this run, the ones found stuck, the findings, the recipients, what had been mailed, the *)
(* messages tried, the ones sent and what is recorded as mailed after. Written by the test (RELEASE_UPDATE_LOG=1); *)
(* WatchTrace.tla checks each is the decision of Watch.tla.                                                        *)
W(before, now, stuck, cur, rs, mailed, tried, sent, after) ==
    [before |-> before, now |-> now, stuck |-> stuck, cur |-> cur, rs |-> rs, mailed |-> mailed, tried |-> tried,
     sent |-> sent, after |-> after]
WatchRuns == <<
    ` + strings.Join(rows, ",\n    ") + `
>>
=============================================================================
`
}
