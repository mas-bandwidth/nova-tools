package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// stubSumsEv is the -e every other test of this package sees for a release's verified SHA256SUMS: TestMain replaces
// releaseSums so that no test reaches the network. The tests below restore the real one and run it on file:// fixtures.
const stubSumsFile = "/verified/SHA256SUMS"

var stubSumsEv = `{"nova_tools_sums_file":"` + stubSumsFile + `"}`

func TestMain(m *testing.M) {
	releaseSums = func(base, repo, tag string) (string, func(), error) { return stubSumsFile, func() {}, nil }
	releaseFetch = func(raw string) ([]byte, error) {
		if !strings.HasPrefix(raw, "file://") {
			panic("a test fetched " + raw + ": tests use file:// fixtures only")
		}
		return fetchFile(raw)
	}
	os.Exit(m.Run())
}

// fetchFile is the file:// half of the real releaseFetch.
func fetchFile(raw string) ([]byte, error) {
	f, err := os.Open(strings.TrimPrefix(raw, "file://"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readLimited(f)
}

func sha(b []byte) string {
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// release lays out base/<tag>/ as a GitHub release is: one asset and its SHA256SUMS. It returns the file:// base, the
// SHA256SUMS bytes and the release directory.
func release(t *testing.T, tag string, asset []byte) (string, []byte, string) {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, tag)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "nova-fleet_" + tag + "_linux_amd64"
	if err := os.WriteFile(filepath.Join(dir, name), asset, 0o644); err != nil {
		t.Fatal(err)
	}
	sums := []byte(sha(asset) + "  " + name + "\n")
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), sums, 0o644); err != nil {
		t.Fatal(err)
	}
	return "file://" + base, sums, dir
}

// assetMatches is the play's get_url check, here: the asset's bytes are the digest the verified SHA256SUMS names.
func assetMatches(t *testing.T, base, tag string, sums []byte) bool {
	t.Helper()
	name := "nova-fleet_" + tag + "_linux_amd64"
	b, err := releaseFetch(base + "/" + tag + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == name {
			return f[0] == sha(b)
		}
	}
	return false
}

func pinLine(repo, tag string, sums []byte) []byte {
	return []byte("# a comment\n\n" + repo + " " + tag + " " + sha(sums) + "\n")
}

// A pinned release verifies, and its asset is the bytes the pinned SHA256SUMS names.
func TestReleasePinned(t *testing.T) {
	base, sums, _ := release(t, "v1.2.3", []byte("the real binary"))
	got, how, err := verifyReleaseSums(base, "o/tools", "v1.2.3", pinLine("o/tools", "v1.2.3", sums), nil)
	if err != nil || string(got) != string(sums) || how != "pinned "+sha(sums) {
		t.Fatalf("pinned release: %q %q %v", got, how, err)
	}
	if !assetMatches(t, base, "v1.2.3", got) {
		t.Error("the fixture's asset is not the bytes its SHA256SUMS names")
	}
}

// An asset swapped on the release with its SHA256SUMS line rewritten (what a release-writer can do) is refused: the
// release's own SHA256SUMS still matches the swapped asset, so only the pin catches it.
func TestReleaseSwappedAfterPinFails(t *testing.T) {
	base, sums, dir := release(t, "v1.2.3", []byte("the real binary"))
	pins := pinLine("o/tools", "v1.2.3", sums)
	evil := []byte("a swapped binary")
	name := "nova-fleet_v1.2.3_linux_amd64"
	if err := os.WriteFile(filepath.Join(dir, name), evil, 0o644); err != nil {
		t.Fatal(err)
	}
	forged := []byte(sha(evil) + "  " + name + "\n")
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), forged, 0o644); err != nil {
		t.Fatal(err)
	}
	if !assetMatches(t, base, "v1.2.3", forged) {
		t.Fatal("fixture: the forged SHA256SUMS should match the swapped asset (same-origin sums prove nothing)")
	}
	if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", pins, nil); err == nil || !strings.Contains(err.Error(), "changed after it was pinned") {
		t.Fatalf("swapped release: %v, want the pin refusal", err)
	}
}

// Fail closed: no pin and no signer, a missing SHA256SUMS, an empty or malformed one, a bad pins file.
func TestReleaseFailsClosed(t *testing.T) {
	base, sums, dir := release(t, "v1.2.3", []byte("bin"))
	pins := pinLine("o/tools", "v1.2.3", sums)
	for _, tc := range []struct {
		name, base, repo, tag string
		pins, signers         []byte
		want                  string
	}{
		{"unpinned, no signer", base, "o/tools", "v1.2.3", pinLine("o/tools", "v1.2.2", sums), []byte("# none\n"), "not pinned"},
		{"other repo's pin", base, "o/other", "v1.2.3", pins, nil, "not pinned"},
		{"missing SHA256SUMS", base, "o/tools", "v9.9.9", pinLine("o/tools", "v9.9.9", sums), nil, "SHA256SUMS"},
		{"bad tag", base, "o/tools", "latest", pins, nil, "want OWNER/NAME"},
		{"bad pins line", base, "o/tools", "v1.2.3", []byte("o/tools v1.2.3 nothex\n"), nil, "is not <owner/repo>"},
		{"two pins", base, "o/tools", "v1.2.3", append(pins, []byte("o/tools v1.2.3 "+strings.Repeat("0", 64)+"\n")...), nil, "twice"},
	} {
		if _, _, err := verifyReleaseSums(tc.base, tc.repo, tc.tag, tc.pins, tc.signers); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error naming %q", tc.name, err, tc.want)
		}
	}
	for name, body := range map[string]string{"empty": "", "malformed": "not a sums line\n"} {
		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", pinLine("o/tools", "v1.2.3", []byte(body)), nil); err == nil {
			t.Errorf("%s SHA256SUMS: verified, want an error", name)
		}
	}
}

// keygen makes an ssh key and its allowed_signers line in namespace ns. ssh-keygen runs locally: no network, no clock.
func keygen(t *testing.T, ns string) (key string, signers []byte) {
	t.Helper()
	k, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Fatalf("ssh-keygen: %v (the signature path needs it on the control node too)", err)
	}
	key = filepath.Join(t.TempDir(), "release")
	if out, err := exec.Command(k, "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	return key, []byte("# test\nrelease@test namespaces=\"" + ns + "\" " + strings.TrimSpace(string(pub)) + "\n")
}

func sign(t *testing.T, key, ns, file string) {
	t.Helper()
	_ = os.Remove(file + ".sig")
	if out, err := exec.Command("ssh-keygen", "-q", "-Y", "sign", "-f", key, "-n", ns, file).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -Y sign: %v %s", err, out)
	}
}

// The signature path: an unpinned release with a good SHA256SUMS.sig by a release signer verifies; a missing
// signature, one by another key, one in another namespace, or a pin that disagrees, fails.
func TestReleaseSigned(t *testing.T) {
	base, sums, dir := release(t, "v1.2.3", []byte("bin"))
	file := filepath.Join(dir, "SHA256SUMS")
	key, signers := keygen(t, releaseNamespace)
	if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", nil, signers); err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") {
		t.Fatalf("no signature: %v, want the missing-signature refusal", err)
	}
	sign(t, key, releaseNamespace, file)
	got, how, err := verifyReleaseSums(base, "o/tools", "v1.2.3", nil, signers)
	if err != nil || string(got) != string(sums) || !strings.HasPrefix(how, "signed ") {
		t.Fatalf("signed release: %q %v", how, err)
	}
	if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", []byte("o/tools v1.2.3 "+strings.Repeat("a", 64)+"\n"), signers); err == nil {
		t.Error("a good signature let a release through that its pin disagrees with")
	}
	other, _ := keygen(t, releaseNamespace)
	sign(t, other, releaseNamespace, file)
	if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", nil, signers); err == nil {
		t.Error("a signature by a key not in release-signers verified")
	}
	sign(t, key, "file", file)
	if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", nil, signers); err == nil {
		t.Error("a signature in another namespace verified")
	}
	sign(t, key, releaseNamespace, file)
	if err := os.WriteFile(file, append(sums, []byte(sha([]byte("x"))+"  nova-evil_v1.2.3_linux_amd64\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := verifyReleaseSums(base, "o/tools", "v1.2.3", nil, signers); err == nil {
		t.Error("a SHA256SUMS changed after it was signed verified")
	}
}

// install hands the play the verified file, from the binary's own pins (never the command line), and refuses a
// nova_tools_sums_file given to it; a local directory, help and a listing pass unchanged.
func TestReleaseSumsArgs(t *testing.T) {
	stub, emb := releaseSums, readEmbedded
	t.Cleanup(func() { releaseSums, readEmbedded = stub, emb })
	releaseSums = releaseSumsFile
	base, sums, _ := release(t, "v1.2.3", []byte("bin"))
	pins := pinLine("o/tools", "v1.2.3", sums)
	readEmbedded = func(name string) []byte {
		if name == releasePinsFile {
			return pins
		}
		return nil
	}
	in := []string{"--", "-e", `{"nova_tools_repo":"o/tools","nova_tools_version":"v1.2.3","nova_tools_release_url":"` + base + `"}`, "-l", "x"}
	out, done, err := releaseSumsArgs(in)
	if err != nil || len(out) != len(in)+2 || !slices.Equal(out[:len(in)], in) || out[len(in)] != "-e" {
		t.Fatalf("releaseSumsArgs = %q, %v", out, err)
	}
	var ev map[string]string
	if err := json.Unmarshal([]byte(out[len(in)+1]), &ev); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(ev["nova_tools_sums_file"]); err != nil || string(b) != string(sums) {
		t.Fatalf("the play's SHA256SUMS: %q %v", b, err)
	}
	done()
	if _, err := os.Stat(ev["nova_tools_sums_file"]); !os.IsNotExist(err) {
		t.Errorf("the verified file outlived the run: %v", err)
	}
	// k=v words, the form the guide shows, are read too
	if out, done, err := releaseSumsArgs([]string{"--", "-e", "nova_tools_repo=o/tools nova_tools_version=v1.2.3 nova_tools_release_url=" + base}); err != nil || !strings.Contains(strings.Join(out, " "), "nova_tools_sums_file") {
		t.Errorf("k=v form: %q %v", out, err)
	} else {
		done()
	}
	for _, refused := range [][]string{
		{"--", "-e", `{"nova_tools_repo":"o/tools","nova_tools_version":"v1.2.4","nova_tools_release_url":"` + base + `"}`},
		{"--", "-e", "nova_tools_version=v1.2.3", "-e", "nova_tools_sums_file=/tmp/mine"},
	} {
		if _, _, err := releaseSumsArgs(refused); err == nil {
			t.Errorf("releaseSumsArgs(%q): no error", refused)
		}
	}
	for _, same := range [][]string{
		{"--", "-e", "nova_tools_version=local", "-e", "nova_tools_local_dir=/d"},
		{"--", "-e", "nova_tools_version=v1.2.3", "-e", "nova_tools_local_dir=/d"},
		{"-h"},
		{"--", "--list-tasks", "-e", "nova_tools_version=v1.2.3"},
	} {
		if out, _, err := releaseSumsArgs(same); err != nil || !slices.Equal(out, same) {
			t.Errorf("releaseSumsArgs(%q) = %q, %v; want it unchanged", same, out, err)
		}
	}
}

// The shipped pins file reads whole, pins the release the control node runs, and the signers file is a comment only
// until a key is minted; the play takes SHA256SUMS only from nova_tools_sums_file and checks the pin itself.
func TestShippedPinsAndPlay(t *testing.T) {
	if pin, err := releasePin(readEmbedded(releasePinsFile), "mas-bandwidth/nova-tools", "v2.0.148"); err != nil || pin != "8ec3b2b1b7fcf35ddde9c95d745e6655e8508c5915aadc42d93f69757bc9b3c5" {
		t.Errorf("release-pins.txt v2.0.148: %q %v", pin, err)
	}
	if s := stripComments(readEmbedded(releaseSignersFile)); len(s) != 0 {
		for _, l := range strings.Split(string(s), "\n") {
			if !strings.Contains(l, `namespaces="`+releaseNamespace+`"`) || !strings.Contains(l, "ssh-mldsa") {
				t.Errorf("release-signers line %q: want a post-quantum key limited to namespace %s", l, releaseNamespace)
			}
		}
	}
	play, err := embedded.ReadFile("roles/nova-tools-install/tasks/main.yml")
	if err != nil {
		t.Fatal(err)
	}
	p := string(play)
	if strings.Contains(p, "ansible.builtin.uri") || strings.Contains(p, `/SHA256SUMS"`) {
		t.Error("the role fetches SHA256SUMS from the release itself")
	}
	for _, want := range []string{"nova_tools_sums_file | default('') | length > 0", "files/release-pins.txt", "hash('sha256')", "rstrip=False"} {
		if !strings.Contains(p, want) {
			t.Errorf("the role lacks %q", want)
		}
	}
}
