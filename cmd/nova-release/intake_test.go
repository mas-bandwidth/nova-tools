package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var c5 = sha(5)

const pullsPath = "/api/v1/repos/example-org/widget/pulls"

// intakeRig: GitHub's pull request 7 by alice has head c5; the gate has no intake branch.
func intakeRig(t *testing.T) (*rig, []string) {
	r := newRig(t)
	r.w.commit(c1, nil, nil)
	r.w.commit(c5, []string{c1}, nil)
	r.w.remote(ghURL, map[string]string{"refs/heads/main": c1, "refs/pull/7/head": c5})
	r.w.remote(gateURL, map[string]string{"refs/heads/main": c1})
	r.h.on("GET /repos/example-org/widget/pulls/7", 200, `{"title":"Fix the frobnicator","html_url":"https://github.com/example-org/widget/pull/7","user":{"login":"alice"},"head":{"sha":"`+c5+`"}}`)
	r.h.on("POST "+pullsPath, 201, `{"html_url":"https://forge.example.com/example-org/widget/pulls/3"}`)
	r.vars["FJ_TOKEN"] = "fj-1"
	return r, []string{"intake", "example-org/widget", "7", "--gate", gateURL, "--forgejo", "https://forge.example.com",
		"--forgejo-token-env", "FJ_TOKEN", "--intake-ledger", r.path("intake.tsv")}
}

func TestIntakePushesTheHeadUnchangedAndOpensAForgejoPullRequest(t *testing.T) {
	t.Parallel()
	r, args := intakeRig(t)
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.Equal(t, []string{ghURL + " refs/pull/7/head:refs/intake/7"}, r.w.fetched)
	require.Len(t, r.w.pushes, 1)
	assert.Equal(t, pushed{url: gateURL, a: nil, atomic: false, refspecs: []string{c5 + ":refs/heads/intake/gh-7"}}, r.w.pushes[0])
	assert.Equal(t, c5, r.w.remotes[gateURL]["refs/heads/intake/gh-7"])
	assert.Equal(t, c1, r.w.remotes[ghURL]["refs/heads/main"], "GitHub is only read")
	assert.Equal(t, "1970-01-01T00:16:40Z\texample-org/widget\t7\talice\t"+c5+"\n", r.readFile("intake.tsv"))
	made := r.h.made("POST", pullsPath)
	require.Len(t, made, 1)
	assert.Equal(t, "token fj-1", made[0].auth)
	var body map[string]string
	require.NoError(t, json.Unmarshal([]byte(made[0].body), &body))
	assert.Equal(t, "intake/gh-7", body["head"])
	assert.Equal(t, "main", body["base"])
	assert.Equal(t, "Fix the frobnicator (from GitHub example-org/widget#7)", body["title"])
	assert.Contains(t, body["body"], "https://github.com/example-org/widget/pull/7")
	assert.Contains(t, body["body"], "@alice")
	assert.Contains(t, body["body"], "merge commit only, never a rebase or a squash")
	assert.Contains(t, r.out.String(), "INTAKE OK repo=example-org/widget pr=7 login=alice sha="+c5+" branch=intake/gh-7 forgejo=https://forge.example.com/example-org/widget/pulls/3 waited=0s\n")
	assert.Equal(t, "", r.h.made("GET", "/repos/example-org/widget/pulls/7")[0].auth, "no --token-env: GitHub is read anonymously")
}

func TestIntakeWaitsBoundedForForgejoToSeeTheBranch(t *testing.T) {
	t.Parallel()
	r, args := intakeRig(t)
	tries := 0
	r.h.routes["POST "+pullsPath] = func(call) (int, string) {
		tries++
		if tries < 3 {
			return 404, `{"message":"branch not found"}`
		}
		return 201, `{"html_url":"https://forge.example.com/example-org/widget/pulls/3"}`
	}
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.Contains(t, r.out.String(), "WAITING for Forgejo to see intake/gh-7, which its sync carries from the gate (up to 10m0s)\n")
	assert.Contains(t, r.out.String(), "waited=30s\n")

	r, args = intakeRig(t)
	r.h.on("POST "+pullsPath, 404, `{"message":"branch not found"}`)
	assert.Equal(t, 1, r.run(append(args, "--wait", "1m")...))
	assert.Contains(t, r.err.String(), "Forgejo did not see intake/gh-7 within 1m0s (the sync carries gate pushes to Forgejo; last answer: POST /repos/example-org/widget/pulls: HTTP 404 branch not found); the branch is on the gate and in the ledger")
	assert.Equal(t, 5, len(r.h.made("POST", pullsPath)), "one try at 0s, then every 15s up to the bound")
	assert.Contains(t, r.readFile("intake.tsv"), "\t7\talice\t")
}

func TestIntakeAgainChangesNothing(t *testing.T) {
	t.Parallel()
	r, args := intakeRig(t)
	require.Equal(t, 0, r.run(args...), r.err.String())
	r.h.on("POST "+pullsPath, 409, `{"message":"pull request already exists for these targets"}`)
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.Len(t, r.w.pushes, 1)
	assert.Contains(t, r.out.String(), "PUSHED none: the gate holds intake/gh-7 at "+c5[:12]+" already\n")
	assert.Contains(t, r.out.String(), "forgejo=open-already")
	assert.Equal(t, 1, strings.Count(r.readFile("intake.tsv"), "\n"))
}

func TestIntakeNeverMovesABranchTheGateHolds(t *testing.T) {
	t.Parallel()
	r, args := intakeRig(t)
	r.w.remotes[gateURL]["refs/heads/intake/gh-7"] = c1
	assert.Equal(t, 1, r.run(args...))
	assert.Equal(t, "nova-release intake: the gate holds intake/gh-7 at "+c1[:12]+", not the pull request's head "+c5[:12]+"; intake never forces; run: git ls-remote "+gateURL+" refs/heads/intake/gh-7\n", r.err.String())
	assert.Empty(t, r.w.pushes)
	assert.Empty(t, r.readFile("intake.tsv"))
}

func TestIntakeRefusesAHeadThatMoved(t *testing.T) {
	t.Parallel()
	r, args := intakeRig(t)
	r.w.commit(sha(6), []string{c5}, nil)
	r.w.remotes[ghURL]["refs/pull/7/head"] = sha(6)
	assert.Equal(t, 1, r.run(args...))
	assert.Contains(t, r.err.String(), "the pull request's head moved while it was read")
	assert.Empty(t, r.w.pushes)
}

func TestIntakeRefusesBadInputs(t *testing.T) {
	t.Parallel()
	r, args := intakeRig(t)
	assert.Equal(t, 2, r.run("intake"))
	assert.Equal(t, "nova-release intake: missing <owner>/<repo>, <pr>, --gate, --forgejo, --forgejo-token-env, --intake-ledger; run: nova-release intake -h\n", r.err.String())
	bad := append([]string{}, args...)
	bad[2] = "7a"
	assert.Equal(t, 2, r.run(bad...))
	assert.Contains(t, r.err.String(), "7a is not a pull request number")
	r.h.on("GET /repos/example-org/widget/pulls/7", 404, `{"message":"Not Found"}`)
	assert.Equal(t, 1, r.run(args...))
	assert.Contains(t, r.err.String(), "GitHub has no pull request example-org/widget#7")
}
