package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	gateURL = "ssh://git.example.com/example-org/widget.git"
	ghURL   = "https://github.com/example-org/widget.git"
	relURL  = "https://github.com/example-org/widget/releases/tag/v1.0.0"
	relPath = "/repos/example-org/widget/releases/tags/v1.0.0"
)

var c1, c2, c3, t1 = sha(1), sha(2), sha(3), sha(0x71)

// publishRig: GitHub's main is c1; the gate's main is c3, tagged v1.0.0 (annotated, t1), whose
// tree holds docs/releases/v1.0.0.md and no workflow. Creating the release makes it exist.
func publishRig(t *testing.T) *rig {
	r := newRig(t)
	w := r.w
	w.commit(c1, nil, map[string]string{"README.md": "widget\n"})
	w.commit(c2, []string{c1}, map[string]string{"README.md": "widget\n", "main.go": "package main\n"},
		addedLine{file: "main.go", line: 1, text: "package main"})
	w.commit(c3, []string{c2}, map[string]string{"README.md": "widget\n", "main.go": "package main\n", "docs/releases/v1.0.0.md": "Widget 1.0.0.\n"},
		addedLine{file: "docs/releases/v1.0.0.md", line: 1, text: "Widget 1.0.0."})
	w.tags[t1] = c3
	w.remote(gateURL, map[string]string{"refs/heads/main": c3, "refs/tags/v1.0.0": t1})
	w.remote(ghURL, map[string]string{"refs/heads/main": c1})
	r.vars["GH_TOKEN"] = "tok-1"
	r.h.on("GET "+relPath, 404, `{"message":"Not Found"}`)
	r.h.routes["POST /repos/example-org/widget/releases"] = func(call) (int, string) {
		r.h.on("GET "+relPath, 200, `{"html_url":"`+relURL+`"}`)
		return 201, `{"html_url":"` + relURL + `"}`
	}
	return r
}

func publishArgs(r *rig, extra ...string) []string {
	return append([]string{"publish", "example-org/widget", "v1.0.0", "--gate", gateURL, "--ledger", r.path("ledger.tsv"), "--token-env", "GH_TOKEN"}, extra...)
}

// nothingWritten holds a refused run to its promise: no push, no ledger, no release.
func nothingWritten(t *testing.T, r *rig) {
	t.Helper()
	assert.Empty(t, r.w.pushes, "a refused publish pushes nothing")
	assert.Empty(t, r.readFile("ledger.tsv"), "a refused publish writes no ledger line")
	assert.Empty(t, r.h.made("POST", "/repos/example-org/widget/releases"), "a refused publish makes no release")
	assert.Equal(t, c1, r.w.remotes[ghURL]["refs/heads/main"])
}

func TestPublishFastForwardsMainPushesTheTagAndWritesTheLedger(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Empty(t, r.err.String())
	require.Len(t, r.w.pushes, 1)
	p := r.w.pushes[0]
	assert.Equal(t, ghURL, p.url)
	assert.True(t, p.atomic)
	assert.Equal(t, []string{c3 + ":refs/heads/main", "refs/tags/v1.0.0:refs/tags/v1.0.0"}, p.refspecs)
	for _, rs := range p.refspecs {
		assert.NotContains(t, rs, "+", "never a forced refspec")
	}
	assert.Equal(t, &auth{"tok-1"}, p.a)
	assert.Equal(t, c3, r.w.remotes[ghURL]["refs/heads/main"])
	assert.Equal(t, t1, r.w.remotes[ghURL]["refs/tags/v1.0.0"])
	assert.Equal(t, "1970-01-01T00:16:40Z\texample-org/widget\trefs/heads/main\t"+c3+"\tpublish v1.0.0 pending\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/tags/v1.0.0\t"+t1+"\tpublish v1.0.0 pending\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/heads/main\t"+c3+"\tpublish v1.0.0\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/tags/v1.0.0\t"+t1+"\tpublish v1.0.0\n", r.readFile("ledger.tsv"), "pending lines before the push, confirmations after")
	out := r.out.String()
	assert.Contains(t, out, "CI none: the tree at v1.0.0 defines no workflow")
	assert.Contains(t, out, "MAIN old="+c1+" new="+c3+"\n")
	assert.Contains(t, out, "PUBLISH OK repo=example-org/widget tag=v1.0.0 sha="+c3+" release="+relURL+"\n")
	rel := r.h.made("POST", "/repos/example-org/widget/releases")
	require.Len(t, rel, 1)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(rel[0].body), &body))
	assert.Equal(t, map[string]any{"tag_name": "v1.0.0", "name": "v1.0.0", "body": "Widget 1.0.0.\n", "prerelease": false, "draft": false}, body)
	assert.Equal(t, "Bearer tok-1", rel[0].auth)
	assert.Equal(t, gateURL+" refs/heads/main:refs/gate/main", r.w.fetched[0])
	assert.Nil(t, r.w.lsAuth[gateURL][0], "the gate is read with the operator's own git configuration")
}

func TestPublishPrereleaseMarksTheRelease(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	require.Equal(t, 0, r.run(publishArgs(r, "--prerelease")...), r.err.String())
	assert.Contains(t, r.h.made("POST", "/repos/example-org/widget/releases")[0].body, `"prerelease":true`)
}

func TestPublishTokenReachesGitOnlyThroughTheEnvironment(t *testing.T) {
	t.Parallel()
	secret := "tok-" + "never-in-argv"
	args := gitArgs(&auth{secret}, "push", "--atomic", ghURL, c3+":refs/heads/main")
	for _, a := range args {
		assert.NotContains(t, a, secret)
	}
	assert.Equal(t, []string{"-c", "core.quotePath=false", "-c", "credential.helper=", "-c", "credential.helper=" + credentialHelper}, args[:6])
	assert.NotContains(t, credentialHelper, secret)
	assert.Contains(t, credentialHelper, "$"+tokenVar)
	env := gitEnv([]string{"PATH=/bin", tokenVar + "=stale", "GIT_DIR=/elsewhere"}, &auth{secret})
	assert.Equal(t, []string{"PATH=/bin", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", tokenVar + "=" + secret}, env)
	// Anonymous: configured helpers are cleared and no token is set.
	assert.Equal(t, []string{"-c", "core.quotePath=false", "-c", "credential.helper=", "ls-remote"}, gitArgs(&auth{}, "ls-remote"))
	assert.NotContains(t, strings.Join(gitEnv([]string{"PATH=/bin"}, &auth{}), " "), tokenVar)
	// The gate: the operator's own configuration.
	assert.Equal(t, []string{"-c", "core.quotePath=false", "fetch"}, gitArgs(nil, "fetch"))
}

func TestPublishRefusesALightweightTag(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.w.remotes[gateURL]["refs/tags/v1.0.0"] = c3
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "nova-release publish: v1.0.0 on the gate is a lightweight tag (it names commit "+c3[:12]+"); a release tag is annotated; run: git tag --force --annotate")
	nothingWritten(t, r)
}

func TestPublishRefusesATagOffMain(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	side := r.w.commit(sha(9), []string{c2}, map[string]string{"docs/releases/v1.0.0.md": "x\n"})
	r.w.tags[t1] = side
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "is not on the gate's main")
	nothingWritten(t, r)
}

func TestPublishRefusesATagTheGateLacks(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	delete(r.w.remotes[gateURL], "refs/tags/v1.0.0")
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Equal(t, "nova-release publish: the gate has no tag v1.0.0; run: git ls-remote --tags "+gateURL+"\n", r.err.String())
	nothingWritten(t, r)
}

func TestPublishRefusesANonFastForward(t *testing.T) {
	t.Parallel()
	for name, ghMain := range map[string]string{"a commit the gate lacks": sha(0xbad), "a commit beside the tag's": sha(8)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := publishRig(t)
			r.w.commit(sha(8), []string{c1}, nil)
			r.w.remotes[ghURL]["refs/heads/main"] = ghMain
			assert.Equal(t, 1, r.run(publishArgs(r)...))
			assert.Contains(t, r.err.String(), "is not an ancestor of v1.0.0 ("+c3[:12]+"): publish only fast-forwards and never forces")
			assert.Empty(t, r.w.pushes)
			assert.Empty(t, r.readFile("ledger.tsv"))
		})
	}
}

func TestPublishRefusesAnEmptyGitHubRepository(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.w.remotes[ghURL] = map[string]string{}
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "GitHub's example-org/widget is empty; publish only fast-forwards a main GitHub already has")
	assert.Empty(t, r.w.pushes)
}

func TestPublishRefusesATagGitHubHoldsElsewhere(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.w.remotes[ghURL]["refs/tags/v1.0.0"] = sha(0x72)
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "a published tag is never moved")
	nothingWritten(t, r)
}

func TestPublishRefusesWithoutNotes(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	delete(r.w.files[c3], "docs/releases/v1.0.0.md")
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Equal(t, "nova-release publish: no release notes for v1.0.0: no --notes, no docs/releases/v1.0.0.md in the tree and no \"## v1.0.0\" section in CHANGELOG.md; run: nova-release help publish\n", r.err.String())
	nothingWritten(t, r)
}

func TestPublishTakesNotesFromTheChangelogOrAFile(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	delete(r.w.files[c3], "docs/releases/v1.0.0.md")
	r.w.files[c3]["CHANGELOG.md"] = "# Changes\n\n## [v1.0.0] - 2026-12-01\n\nFirst.\n\n## v0.9.0\n\nOld.\n"
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Contains(t, r.out.String(), "NOTES from=CHANGELOG.md credits=0")
	assert.Contains(t, r.h.made("POST", "/repos/example-org/widget/releases")[0].body, `"body":"First."`)

	r = publishRig(t)
	notes := r.write("notes.md", "From a file.\n")
	require.Equal(t, 0, r.run(publishArgs(r, "--notes", notes)...), r.err.String())
	assert.Contains(t, r.h.made("POST", "/repos/example-org/widget/releases")[0].body, `"body":"From a file.\n"`)
}

func TestChangelogSection(t *testing.T) {
	t.Parallel()
	log := "# Changes\n\n## v2.0.0\n\nTwo.\n\n## [1.5.0] - 2026-01-01\n\nOne and a half.\n## v1.0.0 (first)\r\n\r\nOne.\n"
	assert.Equal(t, "Two.", changelogSection(log, "v2.0.0"))
	assert.Equal(t, "One and a half.", changelogSection(log, "v1.5.0"))
	assert.Equal(t, "One.", changelogSection(log, "v1.0.0"))
	assert.Equal(t, "", changelogSection(log, "v1.0"), "v1.0 is not v1.0.0")
	assert.Equal(t, "", changelogSection("## v3.0.0\n\n## v2.0.0\n", "v3.0.0"), "an empty section is no notes")
}

// fakeSecrets are one sample of each pattern, built from parts so that no scanner, GitHub's push
// protection included, sees a credential in this file.
func fakeSecrets() map[string]string {
	x := func(s string, n int) string { return strings.Repeat(s, n) }
	return map[string]string{
		"github-token":              "token = " + "gh" + "p_" + x("a1B2", 9),
		"github-fine-grained-token": "github" + "_pat_" + x("11AB", 20),
		"aws-access-key-id":         "id: " + "AK" + "IA" + x("Q7", 8),
		"private-key":               "-----BEGIN " + "OPENSSH PRIVATE" + " KEY-----",
		"age-secret-key":            "AGE-SECRET" + "-KEY-1" + x("QPZRY9X8GF", 6),
		"slack-token":               "xo" + "xb-" + x("1234567890", 2),
		"anthropic-key":             "sk-" + "ant-" + "api03-" + x("Ab_9", 10),
		"openai-project-key":        "sk-" + "proj-" + x("Ab9-", 10),
		"openai-key":                "sk-" + x("Ab9", 16),
		"google-api-key":            "AI" + "za" + x("Sy0123456_", 3) + "abcde",
		"stripe-live-key":           "sk" + "_live_" + x("4eC39", 6),
	}
}

func TestScanMatchesEachPatternAndNotOrdinaryText(t *testing.T) {
	t.Parallel()
	for name, text := range fakeSecrets() {
		found := scan([]addedLine{{commit: c2, file: "f", line: 3, text: text}})
		require.Len(t, found, 1, name)
		assert.Equal(t, finding{c2, "f", 3, name}, found[0])
	}
	for _, text := range []string{
		"func ghp_helper() {}", "sk-learn is a library", "AKIA is how such ids start", "-----BEGIN PUBLIC KEY-----",
		"password = os.Getenv(\"PASSWORD\")", "token: ${{ secrets.GITHUB_TOKEN }}", "xoxb-", "AGE-SECRET-KEY-1 goes here",
		"see sk-ant-docs", "https://example.com/" + strings.Repeat("a", 60),
	} {
		assert.Empty(t, scan([]addedLine{{text: text}}), text)
	}
}

func TestPublishSecretScanNamesFileLineAndPatternNeverTheText(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	key := fakeSecrets()["github-token"]
	r.w.adds[c2] = append(r.w.adds[c2], addedLine{commit: c2, file: "config/dev.env", line: 7, text: key})
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Contains(t, r.out.String(), "SECRET commit="+c2+" file=config/dev.env line=7 pattern=github-token\n")
	assert.Contains(t, r.err.String(), "the secret scan matched 1 added lines in "+c1[:12]+".."+c3[:12]+" (listed above, without their text); nothing was pushed; run: git show "+c2+" -- config/dev.env")
	assert.NotContains(t, r.out.String()+r.err.String(), key[4:])
	nothingWritten(t, r)
}

func TestPublishScansOnlyTheReleaseRange(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.w.adds[c1] = []addedLine{{commit: c1, file: "old.txt", line: 1, text: fakeSecrets()["aws-access-key-id"]}}
	require.Equal(t, 0, r.run(publishArgs(r)...), "GitHub holds c1 already: its lines are not this release's")
}

func ciRig(t *testing.T) *rig {
	r := publishRig(t)
	r.w.files[c3][".github/workflows/ci.yml"] = "on: push\n"
	r.vars["FJ_TOKEN"] = "fj-1"
	return r
}

const statusPath = "/api/v1/repos/example-org/widget/commits/0000000000000000000000000000000000000003/status"

func TestPublishCIMustBeGreenOnForgejoWhenTheTreeDefinesWorkflows(t *testing.T) {
	t.Parallel()
	r := ciRig(t)
	assert.Equal(t, 2, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "the tree at v1.0.0 defines workflows (.github/workflows/ci.yml), so its CI must be green on Forgejo: give --forgejo and --forgejo-token-env")
	nothingWritten(t, r)

	fj := []string{"--forgejo", "https://forge.example.com", "--forgejo-token-env", "FJ_TOKEN"}
	for _, bad := range []string{`{"state":"pending","total_count":1}`, `{"state":"failure","total_count":3}`, `{"state":"success","total_count":0,"statuses":[]}`, `{"state":"","total_count":0}`} {
		r := ciRig(t)
		r.h.on("GET "+statusPath, 200, bad)
		assert.Equal(t, 1, r.run(publishArgs(r, fj...)...), bad)
		assert.Contains(t, r.err.String(), "a release needs success with at least one; run: curl -sH \"Authorization: token $FJ_TOKEN\" https://forge.example.com"+statusPath)
		nothingWritten(t, r)
	}

	r = ciRig(t)
	r.h.on("GET "+statusPath, 200, `{"state":"success","total_count":2,"statuses":[{"context":"ci/unit","status":"success"},{"context":"ci/lint","status":"success"}]}`)
	require.Equal(t, 0, r.run(publishArgs(r, fj...)...), r.err.String())
	assert.Contains(t, r.out.String(), "CI success sha="+c3[:12]+" statuses=2\n")
	assert.Equal(t, "token fj-1", r.h.made("GET", statusPath)[0].auth)
}

func TestPublishDryRunChecksEverythingAndWritesNothing(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	require.Equal(t, 0, r.run(publishArgs(r, "--dry-run")...), r.err.String())
	assert.Contains(t, r.out.String(), "DRY-RUN push='"+c3+":refs/heads/main refs/tags/v1.0.0:refs/tags/v1.0.0' release=create comments=0\n")
	assert.Contains(t, r.out.String(), "PUBLISH DRY-RUN OK")
	nothingWritten(t, r)
	assert.Empty(t, r.h.made("GET", relPath))
}

func TestPublishRerunAfterAPartialRunFinishesWithoutPushingAgain(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.h.on("POST /repos/example-org/widget/releases", 502, `{"message":"Bad Gateway"}`)
	assert.Equal(t, 2, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "creating the release: POST /repos/example-org/widget/releases: HTTP 502 Bad Gateway; run publish again to finish; run: nova-release publish example-org/widget v1.0.0")
	require.Len(t, r.w.pushes, 1)
	ledger := r.readFile("ledger.tsv")
	require.Equal(t, 4, strings.Count(ledger, "\n"))

	r.h.routes["POST /repos/example-org/widget/releases"] = func(call) (int, string) {
		r.h.on("GET "+relPath, 200, `{"html_url":"`+relURL+`"}`)
		return 201, `{"html_url":"` + relURL + `"}`
	}
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Len(t, r.w.pushes, 1, "the second run pushes nothing")
	assert.Contains(t, r.out.String(), "PUSHED none: GitHub holds main at "+c3[:12]+" and v1.0.0 already\n")
	assert.Contains(t, r.out.String(), "LEDGER pending=0")
	assert.Contains(t, r.out.String(), "LEDGER confirmed=0")
	assert.Equal(t, ledger, r.readFile("ledger.tsv"))
	assert.Contains(t, r.out.String(), "RELEASE created url="+relURL)

	// A third run finds the release and changes nothing.
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Contains(t, r.out.String(), "RELEASE exists url="+relURL)
	assert.Len(t, r.h.made("POST", "/repos/example-org/widget/releases"), 2)
}

func TestPublishRerunWritesALedgerLineThePushOutran(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.w.remotes[ghURL]["refs/heads/main"] = c3
	r.w.remotes[ghURL]["refs/tags/v1.0.0"] = t1
	r.write("ledger.tsv", "1970-01-01T00:00:01Z\texample-org/widget\trefs/heads/main\t"+c1+"\tbaseline\n")
	r.w.adds[c2] = append(r.w.adds[c2], addedLine{commit: c2, file: "k", line: 1, text: fakeSecrets()["private-key"]})
	assert.Equal(t, 1, r.run(publishArgs(r)...), "the range is the ledger's main..commit: the scan still sees it")
	r.w.adds[c2] = r.w.adds[c2][:1]
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Empty(t, r.w.pushes)
	assert.Contains(t, r.readFile("ledger.tsv"), "refs/heads/main\t"+c3+"\tpublish v1.0.0\n")
	assert.Contains(t, r.readFile("ledger.tsv"), "refs/tags/v1.0.0\t"+t1+"\tpublish v1.0.0\n")
}

func TestPublishReleaseByWorkflowWaitsBoundedForTheRelease(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	polls := 0
	r.h.routes["GET "+relPath] = func(call) (int, string) {
		polls++
		if polls < 4 {
			return 404, `{"message":"Not Found"}`
		}
		return 200, `{"html_url":"` + relURL + `"}`
	}
	require.Equal(t, 0, r.run(publishArgs(r, "--release-by-workflow")...), r.err.String())
	assert.Contains(t, r.out.String(), "RELEASE by-workflow url="+relURL+" waited=45s\n")
	assert.Empty(t, r.h.made("POST", "/repos/example-org/widget/releases"))

	r = publishRig(t)
	require.Equal(t, 1, r.run(publishArgs(r, "--release-by-workflow", "--wait", "2m")...))
	assert.Contains(t, r.err.String(), "the tag workflow made no release v1.0.0 within 2m0s; main and the tag are pushed and in the ledger")
	assert.Equal(t, time.Unix(1000, 0).Add(2*time.Minute).UTC(), r.clock, "the wait is the bound, on the injected clock")
	assert.Len(t, r.w.pushes, 1)
}

func intakeLedger(r *rig, lines ...string) string {
	return r.write("intake.tsv", strings.Join(lines, "\n")+"\n")
}

func TestPublishCreditsEachPullRequestBroughtIn(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	in := intakeLedger(r,
		"1970-01-01T00:00:01Z\texample-org/widget\t7\talice\t"+c2,
		"1970-01-01T00:00:02Z\texample-org/widget\t3\tbob\t"+c1, // on GitHub already: an earlier release
		"1970-01-01T00:00:03Z\texample-org/other\t9\tcarol\t"+c2,
		"1970-01-01T00:00:04Z\texample-org/widget\t11\tdave\t"+sha(0xdead), // never merged
	)
	assert.Equal(t, 1, r.run(publishArgs(r, "--intake-ledger", in)...))
	assert.Equal(t, "nova-release publish: the notes (docs/releases/v1.0.0.md) do not credit @alice #7, brought in by intake and in this release; name each @login and #<pr>; run: grep -n @alice docs/releases/v1.0.0.md\n", r.err.String())
	nothingWritten(t, r)

	r.w.files[c3]["docs/releases/v1.0.0.md"] = "Widget 1.0.0.\n\nThanks: @alice (#7).\n"
	r.h.on("GET /repos/example-org/widget/issues/7/comments", 200, `[]`)
	r.h.on("POST /repos/example-org/widget/issues/7/comments", 201, `{}`)
	require.Equal(t, 0, r.run(publishArgs(r, "--intake-ledger", in)...), r.err.String())
	assert.Contains(t, r.out.String(), "NOTES from=docs/releases/v1.0.0.md credits=1\n")
	posted := r.h.made("POST", "/repos/example-org/widget/issues/7/comments")
	require.Len(t, posted, 1)
	assert.Contains(t, posted[0].body, relURL)
	assert.Contains(t, r.out.String(), "COMMENTED pr=#7\n")

	r.h.on("GET /repos/example-org/widget/issues/7/comments", 200, `[{"body":"Released in v1.0.0: `+relURL+`"}]`)
	r.w.remotes[ghURL]["refs/heads/main"] = c1 // as if pushed again by hand: the comment is still not repeated
	r.w.remotes[ghURL]["refs/tags/v1.0.0"] = t1
	require.Equal(t, 0, r.run(publishArgs(r, "--intake-ledger", in)...), r.err.String())
	assert.Contains(t, r.out.String(), "COMMENTED pr=#7 already\n")
	assert.Len(t, r.h.made("POST", "/repos/example-org/widget/issues/7/comments"), 1)
}

func TestMentionsIsAWholeToken(t *testing.T) {
	t.Parallel()
	assert.True(t, mentions("Thanks @alice (#7).", "@alice"))
	assert.True(t, mentions("example-org/widget#7", "#7"))
	assert.False(t, mentions("@alice2", "@alice"))
	assert.False(t, mentions("bob@alice.example", "@alice"))
	assert.False(t, mentions("#71", "#7"))
}

func TestPublishMintsAnAppTokenForTheOneRepository(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	r := publishRig(t)
	r.vars["APP_KEY"] = string(pem.EncodeToMemory(&pem.Block{Type: "RSA " + "PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	r.h.on("GET /repos/example-org/widget/installation", 200, `{"id":55}`)
	minted := 0
	r.h.routes["POST /app/installations/55/access_tokens"] = func(call) (int, string) {
		minted++
		return 201, `{"token":"inst-` + string(rune('0'+minted)) + `"}`
	}
	args := []string{"publish", "example-org/widget", "v1.0.0", "--gate", gateURL, "--ledger", r.path("ledger.tsv"), "--app-id", "42", "--app-key-env", "APP_KEY"}
	require.Equal(t, 0, r.run(args...), r.err.String())

	inst := r.h.made("GET", "/repos/example-org/widget/installation")
	require.NotEmpty(t, inst)
	jwt := strings.TrimPrefix(inst[0].auth, "Bearer ")
	parts := strings.Split(jwt, ".")
	require.Len(t, parts, 3)
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"iat":940,"exp":1540,"iss":42}`, string(claims))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	assert.NoError(t, rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig))

	mints := r.h.made("POST", "/app/installations/55/access_tokens")
	require.Len(t, mints, 2)
	assert.JSONEq(t, `{"repositories":["widget"],"permissions":{"contents":"read"}}`, mints[0].body)
	assert.JSONEq(t, `{"repositories":["widget"],"permissions":{"contents":"write"}}`, mints[1].body)
	assert.Equal(t, &auth{"inst-1"}, r.w.lsAuth[ghURL][0])
	assert.Equal(t, &auth{"inst-2"}, r.w.pushes[0].a)
	assert.Equal(t, "Bearer inst-2", r.h.made("POST", "/repos/example-org/widget/releases")[0].auth)
	assert.NotContains(t, r.out.String()+r.err.String(), "inst-")
}

func TestPublishAsksForWorkflowsWriteWhenTheRangeChangesAWorkflow(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	r := ciRig(t)
	r.w.adds[c3] = append(r.w.adds[c3], addedLine{commit: c3, file: ".github/workflows/ci.yml", line: 1, text: "on: push"})
	r.vars["APP_KEY"] = string(pem.EncodeToMemory(&pem.Block{Type: "RSA " + "PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	r.h.on("GET /repos/example-org/widget/installation", 200, `{"id":55}`)
	r.h.on("POST /app/installations/55/access_tokens", 201, `{"token":"inst"}`)
	r.h.on("GET "+statusPath, 200, `{"state":"success","total_count":1}`)
	args := []string{"publish", "example-org/widget", "v1.0.0", "--gate", gateURL, "--ledger", r.path("ledger.tsv"), "--app-id", "42", "--app-key-env", "APP_KEY",
		"--forgejo", "https://forge.example.com", "--forgejo-token-env", "FJ_TOKEN"}
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.JSONEq(t, `{"repositories":["widget"],"permissions":{"contents":"write","workflows":"write"}}`, r.h.made("POST", "/app/installations/55/access_tokens")[1].body)
}

func TestPublishMissingInputsAreNamedTogether(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	assert.Equal(t, 2, r.run("publish"))
	assert.Equal(t, "nova-release publish: missing <owner>/<repo>, <tag>, --gate, --ledger, a GitHub writer (--token-env, or --app-id with --app-key-env); run: nova-release publish -h\n", r.err.String())
	assert.Empty(t, r.out.String())
	for args, want := range map[string]string{
		"--token-env T --app-id 1 --app-key-env K": "give --token-env, or --app-id with --app-key-env, not both",
		"--app-id 1":                        "--app-id and --app-key-env go together",
		"--token-env T --forgejo https://f": "--forgejo and --forgejo-token-env go together",
		"--token-env T --wait soon":         "--wait soon is not a positive duration",
		"--token-env bad-name":              "--token-env \"bad-name\" is not an environment variable name",
		"--token-env UNSET":                 "--token-env names UNSET, which is not set or empty",
	} {
		a := append([]string{"publish", "example-org/widget", "v1.0.0", "--gate", gateURL, "--ledger", r.path("l")}, strings.Fields(args)...)
		assert.Equal(t, 2, r.run(a...), args)
		assert.Contains(t, r.err.String(), want, args)
	}
	assert.Equal(t, 2, r.run("publish", "example-org", "v1", "--gate", "g", "--ledger", "l", "--token-env", "T"))
	assert.Contains(t, r.err.String(), "example-org is not <owner>/<repo>")
	assert.Equal(t, 2, r.run("publish", "example-org/widget", "v1..2", "--gate", "g", "--ledger", "l", "--token-env", "T"))
	assert.Contains(t, r.err.String(), "v1..2 is not a tag name")
}

func TestPublishRefusesAMalformedLedgerLoudly(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	ledger := r.write("ledger.tsv", "1970-01-01T00:00:01Z\texample-org/widget\trefs/heads/main\t"+c1+"\tbaseline\nnot a ledger line\n")
	assert.Equal(t, 2, r.run(publishArgs(r)...))
	assert.Equal(t, "nova-release publish: "+ledger+" line 2 is malformed (1 fields, want 5); a ledger is appended by nova-release only; run: sed -n '2p' "+ledger+"\n", r.err.String())
	assert.Empty(t, r.w.pushes)
	assert.Empty(t, r.w.fetched, "the ledger is read before any remote")

	r.write("ledger.tsv", "1970-01-01T00:00:01Z\texample-org/widget\trefs/heads/main\t"+c1+"\tbaseline")
	assert.Equal(t, 2, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "line 1 is malformed (the last line has no line end: a write was cut short)")
}

func TestLedgerFieldsAreChecked(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	good := []string{"2026-12-01T00:00:00Z", "example-org/widget", "refs/heads/main", c1, "publish v1.0.0"}
	for i, bad := range []string{"2026-12-01 00:00", "widget", "refs/pull/1/head", "abc", "pushed by hand"} {
		f := append([]string{}, good...)
		f[i] = bad
		p := r.write("l.tsv", strings.Join(f, "\t")+"\n")
		_, _, err := readLedger(p)
		assert.Error(t, err, bad)
	}
	p := r.write("l.tsv", strings.Join(good, "\t")+"\n")
	lines, missing, err := readLedger(p)
	require.NoError(t, err)
	assert.False(t, missing)
	assert.Equal(t, []ledgerLine{{time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "example-org/widget", "refs/heads/main", c1, "publish v1.0.0"}}, lines)
	_, missing, err = readLedger(r.path("none.tsv"))
	assert.NoError(t, err)
	assert.True(t, missing)
}

func TestForgejoRepoIsTheGatePathsLastTwoParts(t *testing.T) {
	t.Parallel()
	for gate, want := range map[string]string{
		"git@git.example.com:example-org/widget.git":       "example-org/widget",
		"ssh://git@git.example.com/srv/example-org/widget": "example-org/widget",
		"file:///tmp/x/example-org/widget.git/":            "example-org/widget",
		"https://git.example.com/example-org/widget.git":   "example-org/widget",
	} {
		got, ok := forgejoRepo(gate)
		assert.True(t, ok, gate)
		assert.Equal(t, want, got, gate)
	}
	_, ok := forgejoRepo("widget.git")
	assert.False(t, ok)
}

func TestGitHubBases(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "https://api.github.com", githubAPI("https://github.com/"))
	assert.Equal(t, "https://ghe.example.com/api/v3", githubAPI("https://ghe.example.com"))
	assert.Equal(t, "https://github.com/example-org/widget.git", githubGit("https://github.com", "example-org/widget"))
}

func TestPublishWritesItsIntentBeforeThePushAndConfirmsAfter(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	var steps []publishStep
	r.e.tracePublish = func(s publishStep) { steps = append(steps, s) }
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	require.Len(t, steps, 2)
	assert.Equal(t, "plan", steps[0].stage)
	assert.Equal(t, []target{{"refs/heads/main", c3}, {"refs/tags/v1.0.0", t1}}, steps[0].push)
	assert.Len(t, steps[0].wrote, 2)
	assert.Equal(t, "confirm", steps[1].stage)
	assert.Equal(t, "publish v1.0.0 pending", steps[1].newest["refs/heads/main"].source)
	assert.Len(t, steps[1].wrote, 2)
	out := r.out.String()
	assert.Less(t, strings.Index(out, "LEDGER pending=2"), strings.Index(out, "PUSHED "), "the intent is on disk before the push")
	assert.Less(t, strings.Index(out, "PUSHED "), strings.Index(out, "LEDGER confirmed=2"))
}

func TestPublishAfterACrashBetweenThePushAndTheConfirmation(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	// What a run that died right after its push leaves: GitHub holds both refs, the ledger only the intent.
	r.w.remotes[ghURL]["refs/heads/main"] = c3
	r.w.remotes[ghURL]["refs/tags/v1.0.0"] = t1
	r.write("ledger.tsv", "1970-01-01T00:00:01Z\texample-org/widget\trefs/heads/main\t"+c1+"\tbaseline\n"+
		"1970-01-01T00:00:02Z\texample-org/widget\trefs/heads/main\t"+c3+"\tpublish v1.0.0 pending\n"+
		"1970-01-01T00:00:02Z\texample-org/widget\trefs/tags/v1.0.0\t"+t1+"\tpublish v1.0.0 pending\n")
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Empty(t, r.w.pushes, "GitHub holds the refs: no second push")
	assert.Contains(t, r.out.String(), "LEDGER pending=0")
	assert.Contains(t, r.out.String(), "LEDGER confirmed=2")
	assert.True(t, strings.HasSuffix(r.readFile("ledger.tsv"), "refs/heads/main\t"+c3+"\tpublish v1.0.0\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/tags/v1.0.0\t"+t1+"\tpublish v1.0.0\n"))
	assert.Contains(t, r.out.String(), "NOTES from=", "the range is the ledger's confirmed main..commit")
}

func TestPublishAfterARefusedPushReusesItsIntent(t *testing.T) {
	t.Parallel()
	r := publishRig(t)
	r.w.pushErr = errors.New("remote rejected")
	assert.Equal(t, 1, r.run(publishArgs(r)...))
	assert.Contains(t, r.err.String(), "GitHub refused the push: remote rejected; GitHub is unchanged, and the ledger's pending lines are reused by the next run")
	assert.Equal(t, 2, strings.Count(r.readFile("ledger.tsv"), "pending\n"))
	require.Equal(t, 0, r.run(publishArgs(r)...), r.err.String())
	assert.Len(t, r.w.pushes, 2, "the refused push landed nothing, so the second run pushes once")
	assert.Equal(t, 2, strings.Count(r.readFile("ledger.tsv"), "pending\n"), "the intent is not written twice")
	assert.Equal(t, 4, strings.Count(r.readFile("ledger.tsv"), "\n"))
}

func TestIntentAndConfirmLines(t *testing.T) {
	t.Parallel()
	at := time.Unix(1000, 0).UTC()
	main := target{"refs/heads/main", c3}
	tag := target{"refs/tags/v1.0.0", t1}
	l := func(ref, sha, source string) ledgerLine {
		return ledgerLine{at, "example-org/widget", ref, sha, source}
	}
	base := []ledgerLine{l("refs/heads/main", c1, "baseline")}
	assert.Equal(t, []ledgerLine{l(main.ref, c3, "publish v1.0.0 pending"), l(tag.ref, t1, "publish v1.0.0 pending")},
		intentLines(base, "example-org/widget", "v1.0.0", []target{main, tag}, at))
	pend := append(append([]ledgerLine{}, base...), l(main.ref, c3, "publish v1.0.0 pending"))
	assert.Equal(t, []ledgerLine{l(tag.ref, t1, "publish v1.0.0 pending")}, intentLines(pend, "example-org/widget", "v1.0.0", []target{main, tag}, at))
	gh := map[string]string{main.ref: c3}
	assert.Equal(t, []ledgerLine{l(main.ref, c3, "publish v1.0.0")}, confirmLines(pend, "example-org/widget", "v1.0.0", []target{main, tag}, gh, at),
		"only what GitHub holds is confirmed")
	done := append(pend, l(main.ref, c3, "publish v1.0.0"))
	assert.Empty(t, confirmLines(done, "example-org/widget", "v1.0.0", []target{main}, gh, at))
}
