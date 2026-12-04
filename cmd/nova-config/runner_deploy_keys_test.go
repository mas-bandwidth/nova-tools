package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deployKeys is a machine's runner_deploy_keys as the record carries it (cmd/nova-fleet/README.md, "Deploy keys").
const deployKeys = "https://github.com/owner-a/fixed.git=GITHUB_DEPLOY_KEY_FIXED_B,https://github.com/owner-a/frame.git=GITHUB_DEPLOY_KEY_FRAME_B"

// TestRunnerDeployKeysRoundTrip: a value is stored in its canonical form (sorted by url), shows and lists as that,
// writes nothing when set again, and the inventory carries every entry as {url, secret} for the github-runners play's
// github_runner_deploy_keys; cleared is none.
func TestRunnerDeployKeysRoundTrip(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "set", "bench-b", "--runner_deploy_keys",
		" https://github.com/owner-a/frame.git=GITHUB_DEPLOY_KEY_FRAME_B, https://github.com/owner-a/fixed.git=GITHUB_DEPLOY_KEY_FIXED_B", "--actor", "t")
	assert.Contains(t, h.ok(t, "machine", "show", "bench-b"), " runner_deploy_keys="+deployKeys+" ")
	assert.Contains(t, h.ok(t, "machine", "list"), " runner_deploy_keys="+deployKeys+" ")
	assert.Contains(t, h.ok(t, "machine", "show", "bench-b", "--json"), `"runner_deploy_keys":"`+deployKeys+`"`)
	assert.Contains(t, h.ok(t, "machine", "set", "bench-b", "--runner_deploy_keys", deployKeys, "--actor", "t"), "changed=none")

	_, inv, _ := h.run(t, "inventory", "--host", "bench-b")
	assert.Contains(t, strings.Join(strings.Fields(inv), ""), `"nova_runner_deploy_keys":[`+
		`{"url":"https://github.com/owner-a/fixed.git","secret":"GITHUB_DEPLOY_KEY_FIXED_B"},`+
		`{"url":"https://github.com/owner-a/frame.git","secret":"GITHUB_DEPLOY_KEY_FRAME_B"}]`)
	_, inv, _ = h.run(t, "inventory", "--host", "bench-a")
	assert.NotContains(t, inv, "nova_runner_deploy_keys", "an empty field is left out of the inventory")

	h.ok(t, "machine", "set", "bench-b", "--runner_deploy_keys", "", "--actor", "t")
	assert.Contains(t, h.ok(t, "machine", "show", "bench-b"), " runner_deploy_keys=- ")
	_, inv, _ = h.run(t, "inventory", "--host", "bench-b")
	assert.NotContains(t, inv, "nova_runner_deploy_keys", "cleared is none")
}

func TestRunnerDeployKeysCanonical(t *testing.T) {
	t.Parallel()
	f := kinds["machine"].findField("runner_deploy_keys")
	for in, want := range map[string]string{
		"":         "",
		"   ":      "",
		deployKeys: deployKeys,
		"https://github.com/o/z.git=B https://github.com/o/a.git=A": "https://github.com/o/a.git=A,https://github.com/o/z.git=B",
		"https://github.com/mas-bandwidth/serialize.rs.git=K_1":     "https://github.com/mas-bandwidth/serialize.rs.git=K_1",
	} {
		got, err := f.canonical(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{
		"https://github.com/o/r.git",                                // no secret
		"https://github.com/o/r.git=",                               // an empty secret
		"https://github.com/o/r=K",                                  // no .git: the play rewrites the clone URL exactly
		"https://github.com/o.git=K",                                // an organization
		"https://github.com/o/r/x.git=K",                            // too deep
		"http://github.com/o/r.git=K",                               // not https
		"https://gitlab.com/o/r.git=K",                              // not github.com: no host key for it
		"https://github.com/o/r.git=1K",                             // a name starting with a digit
		"https://github.com/o/r.git=K-1",                            // a dash
		"https://github.com/o/r.git=K,https://github.com/o/r.git=L", // one repository twice
		"https://github.com/o/r.git=K,https://github.com/O/R.git=L", // twice, whatever its case
	} {
		_, err := f.canonical(bad)
		assert.Error(t, err, bad)
	}
}

// A refused value is never quoted back: what was pasted in place of a name may be the key itself.
func TestRunnerDeployKeysRefusalQuotesNothing(t *testing.T) {
	t.Parallel()
	_, err := kinds["machine"].findField("runner_deploy_keys").canonical("https://github.com/o/r.git=LS0tLS1C/RUdJTiBP+UEVOU1NI==")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "LS0tLS1C")
	assert.Contains(t, err.Error(), "--runner_deploy_keys entry 1: want <url>=<SECRET>")
}
