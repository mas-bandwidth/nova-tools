//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// github_runner_macos_guard_functional_test.go runs two pieces of the macOS runner login's shell under /bin/sh on
// fixtures: the guard's lsof-to-ports pipeline (guard_ports, macos-login.yml) and the proof's exact-path WRITABLE filter
// (writable_ok, files/macos-runner-login-proof.sh).

func between(t *testing.T, text, begin, end string) string {
	t.Helper()
	a := strings.Index(text, begin)
	b := strings.Index(text, end)
	require.True(t, a >= 0 && b > a, "markers %q .. %q", begin, end)
	body := text[a:b]
	require.NotContains(t, body, "{{", "no template left in the piece")
	return body
}

func TestFunctionalMacGuardPortsFromLsof(t *testing.T) {
	t.Parallel()
	guard := asText(runnerTask(t, roleTaskFile(t, "macos-login.yml"), "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	fn := between(t, guard, "# BEGIN guard_ports", "# END guard_ports")
	// lsof -F Lcn: a process (p), its command (c) and login (L), then each socket's name (n)
	fixture := strings.Join([]string{
		"p1", "claunchd", "Lroot", "n*:22", "n*:3031",
		"p2", "cControlCenter", "Lglenn", "n*:5000", "n*:7000",
		"p3", "cnova-sprint", "Lglenn", "n127.0.0.1:61180",
		"p4", "cpython3", "Lghrunner", "n127.0.0.1:47000",
		"p5", "cmDNSResponder", "L_mdnsresponder", "n*:5353", "n192.168.1.21:50000->140.82.112.3:443",
		"p6", "cAirPlay XPC Helper", "Lglenn", "n[::1]:9000",
		"p7", "ctailscaled", "Lroot", "n[fd7a:115c:a1e0::373b:5961]:58544",
		"p8", "c", "Lglenn", "n127.0.0.1:41000",
	}, "\n") + "\n"
	sh := "u=ghrunner\nok='root launchd 22'\n" + fn + "\nguard_ports"
	cmd := exec.Command("/bin/sh", "-c", sh)
	cmd.Stdin = strings.NewReader(fixture)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, "3031 5000 5353 7000 9000 41000 58544 61180 ", string(out),
		"every other login's port (IPv4, IPv6 and wildcard), once each, sorted; not sshd (listen_ok), not the login's own, not a connected socket's")

	empty := exec.Command("/bin/sh", "-c", sh)
	empty.Stdin = strings.NewReader("")
	out, err = empty.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, "", strings.TrimSpace(string(out)), "nothing listed, no port (the guard then blocks every port: closed)")
	assert.Contains(t, guard, "block=all", "lsof failing or listing nothing blocks every port of the machine")
}

func TestFunctionalMacProofWritableFilterIsExact(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/files/macos-runner-login-proof.sh")
	require.NoError(t, err)
	piece := between(t, string(b), "# BEGIN writable_ok", "# END writable_ok")
	dir := t.TempDir()
	for _, name := range []string{"caches", "caches/x", "a b", "cache"} {
		if strings.HasSuffix(name, "s") {
			require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
		} else {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o644))
		}
	}
	me, err := exec.Command("id", "-un").Output()
	require.NoError(t, err)
	u := strings.TrimSpace(string(me))
	found := filepath.Join(t.TempDir(), "found")
	require.NoError(t, os.WriteFile(found, []byte(strings.Join([]string{
		"RC 0",
		"/nonexistent-data" + dir + "/caches",
		"/nonexistent-data" + dir + "/caches/x",
		"/nonexistent-data" + dir + "/a b",
		"/nonexistent-data" + dir + "/cache",
	}, "\n")+"\n"), 0o600))
	sh := "data=/nonexistent-data\nnl='\n'\nfound=" + found + "\n" + piece
	cmd := exec.Command("/bin/sh", "-c", sh)
	cmd.Env = append(os.Environ(), "PROOF_WRITABLE_OK="+u+":"+dir+"/caches\n"+u+":"+dir+"/a b\nsomeone-else:"+dir+"/cache")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Equal(t, []string{
		"WRITABLE " + dir + "/caches/x",
		"WRITABLE " + dir + "/cache",
	}, strings.Split(strings.TrimSpace(string(out)), "\n"),
		"exact paths only (no prefix, no partial name; a space matches whole), and only while the owner it was judged with owns it")
}

// The guard as launchd runs it: the script, with the play's variables put in, is valid sh.
func TestFunctionalMacGuardIsValidSh(t *testing.T) {
	t.Parallel()
	guard := asText(runnerTask(t, roleTaskFile(t, "macos-login.yml"), "the guard, root's")["ansible.builtin.copy"].(map[string]any)["content"])
	for k, v := range map[string]string{
		"{{ github_runner_macos_tailscaled_socket | quote }}":       "/var/run/tailscaled.socket",
		"{{ github_runner_macos_tailscaled_group | quote }}":        "admin",
		"{{ github_runner_macos_tailscaled_group }}":                "admin",
		"{{ github_runner_macos_pf_anchor | quote }}":               "com.apple/900.nova-runner-login",
		"{{ github_runner_user | quote }}":                          "ghrunner",
		"{{ github_runner_macos_listen_ok | join('\\n') | quote }}": "'root launchd 22'",
		"{{ github_runner_macos_guard_interval }}":                  "60",
	} {
		guard = strings.ReplaceAll(guard, k, v)
	}
	require.NotContains(t, guard, "{{", "every variable of the guard is given")
	out, err := exec.Command("/bin/sh", "-n", "-c", guard).CombinedOutput()
	require.NoError(t, err, "sh -n: %s", out)
}
