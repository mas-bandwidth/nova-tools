package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBaselineRecordsGitHubsRefsOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.w.remote(ghURL, map[string]string{"refs/heads/main": c1, "refs/heads/dev": c2, "refs/tags/v0.9.0": t1})
	args := []string{"baseline", "example-org/widget", "--ledger", r.path("ledger.tsv")}
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.Equal(t, "BASELINE OK repo=example-org/widget refs=3 wrote=3 file="+r.path("ledger.tsv")+"\n", r.out.String())
	assert.Equal(t, "1970-01-01T00:16:40Z\texample-org/widget\trefs/heads/dev\t"+c2+"\tbaseline\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/heads/main\t"+c1+"\tbaseline\n"+
		"1970-01-01T00:16:40Z\texample-org/widget\trefs/tags/v0.9.0\t"+t1+"\tbaseline\n", r.readFile("ledger.tsv"))
	assert.Equal(t, &auth{}, r.w.lsAuth[ghURL][0], "GitHub is read with no stored credential")
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.Contains(t, r.out.String(), "wrote=0")
	assert.Equal(t, 3, strings.Count(r.readFile("ledger.tsv"), "\n"))
	assert.Empty(t, r.w.pushes)
}

// watchRig: GitHub's widget holds main and v1.0.0 as the ledger wrote them.
func watchRig(t *testing.T) (*rig, []string) {
	r := newRig(t)
	r.w.remote(ghURL, map[string]string{"refs/heads/main": c3, "refs/tags/v1.0.0": t1, "refs/pull/4/head": sha(4)})
	r.write("ledger.tsv", "1970-01-01T00:00:01Z\texample-org/widget\trefs/heads/main\t"+c1+"\tbaseline\n"+
		"1970-01-01T00:00:02Z\texample-org/widget\trefs/heads/main\t"+c3+"\tpublish v1.0.0\n"+
		"1970-01-01T00:00:02Z\texample-org/widget\trefs/tags/v1.0.0\t"+t1+"\tpublish v1.0.0\n")
	r.vars["SMTP_PASSWORD"] = "pw-1"
	return r, []string{"watch", "--ledger", r.path("ledger.tsv"), "--state", r.path("state"), "--switched", "example-org/widget",
		"--to", "alice@example.com", "--to", "bob@example.com", "--from", "watch@example.com", "--smtp", "mail.example.com:587",
		"--smtp-user", "watch@example.com", "--smtp-password-env", "SMTP_PASSWORD"}
}

func TestWatchIsQuietWhenGitHubIsWhatTheLedgerWrote(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	require.Equal(t, 0, r.run(args...), r.err.String())
	assert.Equal(t, "WATCH OK repos=1 findings=0 mailed=0\n", r.out.String())
	assert.Empty(t, r.err.String())
	assert.Empty(t, r.sent)
}

func TestWatchFlagsARefTheLedgerDidNotWriteAndMailsEachRecipientOnce(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	r.w.remotes[ghURL]["refs/heads/rogue"] = c2
	assert.Equal(t, 1, r.run(args...))
	assert.Equal(t, "DRIFT repo=example-org/widget ref=refs/heads/rogue github="+c2+" ledger=-\nWATCH FOUND repos=1 findings=1 mailed=2\n", r.out.String())
	assert.Equal(t, "nova-release watch: 1 findings (listed on stdout); run: nova-release help watch\n", r.err.String())
	require.Len(t, r.sent, 2)
	for i, to := range []string{"alice@example.com", "bob@example.com"} {
		m := r.sent[i]
		assert.Equal(t, to, m.to, "one message per recipient")
		assert.Equal(t, "mail.example.com:587", m.addr)
		assert.Equal(t, "watch@example.com", m.user)
		assert.Equal(t, "pw-1", m.password, "the password comes from the named variable")
		assert.Contains(t, string(m.msg), "To: "+to+"\r\n")
		assert.Contains(t, string(m.msg), "Subject: nova-release watch: DRIFT example-org/widget refs/heads/rogue\r\n")
		assert.Contains(t, string(m.msg), "GitHub holds refs/heads/rogue at "+c2+", and the ledger never wrote it.")
	}

	assert.Equal(t, 1, r.run(args...), "still drifted")
	assert.Len(t, r.sent, 2, "a finding already mailed is not mailed again")
	assert.Contains(t, r.out.String(), "mailed=0")

	delete(r.w.remotes[ghURL], "refs/heads/rogue")
	require.Equal(t, 0, r.run(args...), r.err.String())
	r.w.remotes[ghURL]["refs/heads/rogue"] = c2
	assert.Equal(t, 1, r.run(args...))
	assert.Len(t, r.sent, 4, "a finding that cleared and came back is mailed again")
	assert.Empty(t, r.w.pushes, "watch never writes to GitHub")
	assert.Empty(t, r.h.calls)
}

func TestWatchFlagsAMovedAndADeletedRef(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	r.w.remotes[ghURL]["refs/heads/main"] = sha(0x99)
	delete(r.w.remotes[ghURL], "refs/tags/v1.0.0")
	assert.Equal(t, 1, r.run(args...))
	assert.Contains(t, r.out.String(), "DRIFT repo=example-org/widget ref=refs/heads/main github="+sha(0x99)+" ledger="+c3+"\n")
	assert.Contains(t, r.out.String(), "DRIFT repo=example-org/widget ref=refs/tags/v1.0.0 github=- ledger="+t1+"\n")
	assert.Len(t, r.sent, 4)
	assert.Contains(t, string(r.sent[0].msg), "the ledger's newest line for it is "+c3)
}

func TestWatchRetriesAMessageThatWasNotSent(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	r.w.remotes[ghURL]["refs/heads/rogue"] = c2
	r.mailErr = errors.New("connection refused")
	assert.Equal(t, 2, r.run(args...))
	assert.Equal(t, "nova-release watch: 2 messages were not sent (alice@example.com: connection refused; bob@example.com: connection refused); they are sent next run; run: nc -vz mail.example.com 587\n", r.err.String())
	r.mailErr = nil
	assert.Equal(t, 1, r.run(args...))
	assert.Len(t, r.sent, 2)
}

func TestWatchMirroredIsStuckOnlyOnTheSecondRunAtTheSameSha(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gate := "ssh://git.example.com/example-org/widget.git"
	r.w.remote(ghURL, map[string]string{"refs/heads/main": c3, "refs/tags/v1.0.0": t1})
	r.w.remote(gate, map[string]string{"refs/heads/main": c2, "refs/tags/v1.0.0": t1, "refs/heads/intake/gh-7": c1})
	args := []string{"watch", "--ledger", r.path("ledger.tsv"), "--state", r.path("state"), "--mirrored", "example-org/widget=" + gate, "--to", "alice@example.com", "--from", "watch@example.com", "--smtp", "mail.example.com:587"}
	require.Equal(t, 0, r.run(args...), "a first difference is a mirror lagging, not stuck")
	assert.Equal(t, "differ\texample-org/widget refs/heads/main "+c3+"\n", r.readFile("state"))
	assert.Equal(t, 1, r.run(args...))
	assert.Equal(t, "STUCK repo=example-org/widget ref=refs/heads/main github="+c3+" gate="+c2+"\nWATCH FOUND repos=1 findings=1 mailed=1\n", r.out.String())
	require.Len(t, r.sent, 1)
	assert.Equal(t, "", r.sent[0].user, "no --smtp-user: no login")

	r.w.remotes[ghURL]["refs/heads/main"] = sha(0x44)
	require.Equal(t, 0, r.run(args...), "GitHub moved on: a new difference starts over")
	r.w.remotes[gate]["refs/heads/main"] = sha(0x44)
	require.Equal(t, 0, r.run(args...))
	assert.Equal(t, "", r.readFile("state"))
}

func TestWatchRefusesBadInputs(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	assert.Equal(t, 2, r.run("watch"))
	assert.Equal(t, "nova-release watch: missing --ledger, --state, a repository (--switched or --mirrored); run: nova-release watch -h\n", r.err.String())
	assert.Equal(t, 2, r.run("watch", "--ledger", "l", "--state", "s", "--switched", "example-org/widget", "--to", "a@example.com"))
	assert.Contains(t, r.err.String(), "missing --smtp, --from")
	assert.Equal(t, 2, r.run("watch", "--ledger", "l", "--state", "s", "--switched", "example-org/widget", "--smtp-password", "x"))
	assert.Contains(t, r.err.String(), "unknown flag --smtp-password for watch", "a password is never a flag")
	assert.Equal(t, 2, r.run("watch", "--ledger", r.path("none.tsv"), "--state", "s", "--switched", "example-org/widget"))
	assert.Equal(t, "nova-release watch: the ledger "+r.path("none.tsv")+" does not exist; a switched repository needs its baseline first; run: nova-release baseline example-org/widget --ledger "+r.path("none.tsv")+"\n", r.err.String())
	delete(r.vars, "SMTP_PASSWORD")
	assert.Equal(t, 2, r.run(args...))
	assert.Contains(t, r.err.String(), "--smtp-password-env names SMTP_PASSWORD, which is not set or empty")
	r.vars["SMTP_PASSWORD"] = "pw"
	r.write("state", "garbage\n")
	assert.Equal(t, 2, r.run(args...))
	assert.Contains(t, r.err.String(), "state line 1 is malformed")
	assert.Contains(t, r.err.String(), "the state file is written by nova-release only")
}

func TestWatchReportsARepositoryItCouldNotRead(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	args = append(args, "--switched", "example-org/gone")
	r.w.remotes[ghURL]["refs/heads/rogue"] = c2
	assert.Equal(t, 2, r.run(args...))
	assert.Contains(t, r.out.String(), "DRIFT repo=example-org/widget ref=refs/heads/rogue", "the readable repositories are still watched")
	assert.Len(t, r.sent, 2)
	assert.Equal(t, "nova-release watch: could not read example-org/gone on GitHub (repository https://github.com/example-org/gone.git not found); run: git ls-remote https://github.com/example-org/gone.git\n", r.err.String())
}

func TestWatchCountsAPendingLineAsKnown(t *testing.T) {
	t.Parallel()
	r, args := watchRig(t)
	// A publish of v1.1.0 wrote its intent; whether or not its push landed, GitHub holds a sha the ledger accounts for.
	r.write("ledger.tsv", r.readFile("ledger.tsv")+
		"1970-01-01T00:00:03Z\texample-org/widget\trefs/heads/main\t"+sha(0x9)+"\tpublish v1.1.0 pending\n"+
		"1970-01-01T00:00:03Z\texample-org/widget\trefs/tags/v1.1.0\t"+sha(0x72)+"\tpublish v1.1.0 pending\n")
	require.Equal(t, 0, r.run(args...), "the push did not land: GitHub holds the confirmed main, and lacks the pending tag")
	r.w.remotes[ghURL]["refs/heads/main"] = sha(0x9)
	r.w.remotes[ghURL]["refs/tags/v1.1.0"] = sha(0x72)
	require.Equal(t, 0, r.run(args...), "the push landed and the run stopped before it confirmed: still accounted for")
	r.w.remotes[ghURL]["refs/heads/main"] = sha(0x10)
	assert.Equal(t, 1, r.run(args...))
	assert.Contains(t, r.out.String(), "DRIFT repo=example-org/widget ref=refs/heads/main github="+sha(0x10)+" ledger="+c3+"\n")
}
