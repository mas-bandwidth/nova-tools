package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The policy fixture: a signing key may live only on the signer, DNS tokens only on the control node, model keys
// anywhere; everything else is unlisted.
const testPolicy = `# NAME-PATTERN SEAT-PATTERN[,SEAT-PATTERN...]
SIGN_*_PUB     *
SIGN_*         signer
DNS_API_TOKEN  control
MODEL_*        *
RETIRED_*      -
`

func (h *harness) policyRun(policy string) int {
	h.t.Helper()
	p := filepath.Join(h.t.TempDir(), "grant-policy")
	require.NoError(h.t, os.WriteFile(p, []byte(policy), 0o600))
	return h.main("policy", "--store", h.store, "--policy", p)
}

func (h *harness) seatFileNames(file string, names ...string) {
	h.t.Helper()
	values := map[string]string{}
	for _, n := range names {
		values[n] = "never read"
	}
	require.NoError(h.t, os.WriteFile(filepath.Join(h.store, file), sealed(values, pubA, pubRec), 0o600))
}

// TestPolicyFindsOverGrants: a signing key granted to a bench, a DNS token on a second admin's seat, a name no rule
// names and a retired name are each one finding; what the policy allows is not; no sops runs and no value is read.
func TestPolicyFindsOverGrants(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seatFileNames("signer.yaml", "SIGN_K1", "SIGN_K1_PUB")
	h.seatFileNames("control.yaml", "DNS_API_TOKEN", "MODEL_KEY")
	h.seatFileNames("bench-1.grants.yaml", "SIGN_K1", "SIGN_K1_PUB", "MODEL_KEY", "MYSTERY")
	h.seatFileNames("friendA.grants.yaml", "DNS_API_TOKEN", "RETIRED_TOKEN")
	assert.Equal(t, 2, h.policyRun(testPolicy))
	assert.Equal(t, "SECRETS POLICY FINDING seat=bench-1 name=MYSTERY file=bench-1.grants.yaml unlisted\n"+
		"SECRETS POLICY FINDING seat=bench-1 name=SIGN_K1 file=bench-1.grants.yaml over-grant rule=3\n"+
		"SECRETS POLICY FINDING seat=friendA name=DNS_API_TOKEN file=friendA.grants.yaml over-grant rule=4\n"+
		"SECRETS POLICY FINDING seat=friendA name=RETIRED_TOKEN file=friendA.grants.yaml over-grant rule=6\n", h.stdout.String())
	assert.Contains(t, h.stderr.String(), "SECRETS POLICY REFUSED reason=over-grant: 4 of 10 held name(s)")
	assert.Empty(t, h.calls, "policy reads plaintext keys only: no sops, no git")
}

// TestPolicyOK: a store the policy allows passes, with the count on stderr.
func TestPolicyOK(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seatFileNames("signer.yaml", "SIGN_K1", "SIGN_K1_PUB")
	h.seatFileNames("bench-1.grants.yaml", "SIGN_K1_PUB", "MODEL_KEY")
	assert.Equal(t, 0, h.policyRun(testPolicy))
	assert.Equal(t, "SECRETS POLICY OK seats=2 names=4\n", h.stderr.String())
}

// TestPolicyRefusesAMalformedPolicy: a line of the wrong shape, a bad pattern and an empty policy each refuse, so a
// typo never passes a store.
func TestPolicyRefusesAMalformedPolicy(t *testing.T) {
	t.Parallel()
	for policy, want := range map[string]string{
		"SIGN_* signer extra\n": "policy line 1: want NAME-PATTERN",
		"[ signer\n":            `policy line 1: name pattern "["`,
		"SIGN_* signer,\n":      `seat pattern "" is not a pattern`,
		"# only a comment\n":    "policy has no rules",
	} {
		h := newHarness(t)
		assert.Equal(t, 2, h.policyRun(policy), policy)
		assert.Contains(t, h.stderr.String(), want, policy)
	}
}

// TestPolicyNeedsAPolicy: no --policy is a usage refusal, never a pass.
func TestPolicyNeedsAPolicy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	assert.Equal(t, 2, h.main("policy", "--store", h.store))
	assert.Contains(t, h.stderr.String(), "missing --policy")
}
