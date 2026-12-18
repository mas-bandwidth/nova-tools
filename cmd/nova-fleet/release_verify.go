package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// A release's SHA256SUMS comes from the same place as its assets (the GitHub release), so on its own it proves only
// that a download was not damaged on the way: anyone who can write the release (an admin, a token with contents:
// write, the release workflow) can swap an asset and its line together, and GitHub releases are mutable unless the
// repository turns immutable releases on. install therefore takes a release's SHA256SUMS only when it is
//
//   - pinned: its SHA-256 is the line "<owner/repo> <tag> <sha256>" of roles/nova-tools-install/files/release-pins.txt,
//     in this repository and embedded in this binary (no -e can replace it); or
//   - signed: SHA256SUMS.sig, an ssh-keygen -Y sign signature in namespace nova-tools-release, is good for a key in
//     roles/nova-tools-install/files/release-signers (an allowed_signers file, embedded the same way).
//
// A pin that disagrees fails even when a signature is good. No pin and no good signature fails. A missing or
// unreadable SHA256SUMS, or a SHA256SUMS.sig that is needed and missing, fails. There is no switch that skips it: the
// verified file is handed to the play as nova_tools_sums_file, the play refuses a release without it and checks the
// pin again itself, and nova_tools_sums_file from the command line is refused.

const (
	releasePinsFile    = "roles/nova-tools-install/files/release-pins.txt"
	releaseSignersFile = "roles/nova-tools-install/files/release-signers"
	releaseNamespace   = "nova-tools-release"
	releaseSumsLimit   = 1 << 20
)

var (
	releaseTag   = regexp.MustCompile(`^v[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.]+)?$`)
	releaseRepo  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	releaseHex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sumsLine     = regexp.MustCompile(`^[0-9a-f]{64} [ *][^\s/]+$`)
)

// releaseFetch reads one release file: file:// from disk (tests and local mirrors), https:// over the network. A
// missing file is an error, never an empty body. Tests replace it.
var releaseFetch = func(raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "file":
		f, err := os.Open(u.Path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readLimited(f)
	case "https":
		c := &http.Client{Timeout: 60 * time.Second}
		resp, err := c.Get(raw)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: HTTP %d", raw, resp.StatusCode)
		}
		return readLimited(resp.Body)
	}
	return nil, fmt.Errorf("%s: only https:// or file:// release URLs", raw)
}

func readLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, releaseSumsLimit+1))
	if err == nil && len(b) > releaseSumsLimit {
		err = errors.New("larger than 1 MiB")
	}
	return b, err
}

// releaseVerifySig checks sig over sums with ssh-keygen -Y verify against the allowed signers. Tests replace it.
var releaseVerifySig = func(signers, sums, sig []byte) error {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		return fmt.Errorf("no ssh-keygen to check SHA256SUMS.sig: %w", err)
	}
	dir, err := os.MkdirTemp("", "nova-release-sig-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	as, sf := filepath.Join(dir, "allowed_signers"), filepath.Join(dir, "SHA256SUMS.sig")
	if err := os.WriteFile(as, signers, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(sf, sig, 0o600); err != nil {
		return err
	}
	// The principal is the one the signers file names for this namespace; find-principals says which key signed.
	find := exec.Command(keygen, "-Y", "find-principals", "-f", as, "-s", sf)
	find.Stdin = bytes.NewReader(sums)
	who, err := find.Output()
	if err != nil {
		return errors.New("SHA256SUMS.sig is by no key in release-signers")
	}
	principal := strings.TrimSpace(strings.SplitN(string(who), "\n", 2)[0])
	verify := exec.Command(keygen, "-Y", "verify", "-f", as, "-I", principal, "-n", releaseNamespace, "-s", sf)
	verify.Stdin = bytes.NewReader(sums)
	if out, err := verify.CombinedOutput(); err != nil {
		return fmt.Errorf("SHA256SUMS.sig does not verify: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// releasePin is the pinned SHA-256 of repo's tag's SHA256SUMS, "" when none is pinned. A malformed line is an error:
// a pins file that cannot be read whole cannot vouch for anything.
func releasePin(pins []byte, repo, tag string) (string, error) {
	pin := ""
	for i, line := range strings.Split(string(pins), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 || !releaseRepo.MatchString(f[0]) || !releaseTag.MatchString(f[1]) || !releaseHex64.MatchString(f[2]) {
			return "", fmt.Errorf("%s line %d is not <owner/repo> <tag> <sha256>", releasePinsFile, i+1)
		}
		if f[0] == repo && f[1] == tag {
			if pin != "" && pin != f[2] {
				return "", fmt.Errorf("%s pins %s %s twice, differently", releasePinsFile, repo, tag)
			}
			pin = f[2]
		}
	}
	return pin, nil
}

// verifyReleaseSums fetches base/tag/SHA256SUMS and returns it when it is pinned or signed (see above), with how.
func verifyReleaseSums(base, repo, tag string, pins, signers []byte) ([]byte, string, error) {
	if !releaseRepo.MatchString(repo) || !releaseTag.MatchString(tag) {
		return nil, "", fmt.Errorf("release %s %s: want OWNER/NAME and vX.Y.Z", repo, tag)
	}
	base = strings.TrimSuffix(base, "/") + "/" + tag + "/"
	sums, err := releaseFetch(base + "SHA256SUMS")
	if err != nil {
		return nil, "", fmt.Errorf("%s %s SHA256SUMS: %w", repo, tag, err)
	}
	if len(bytes.TrimSpace(sums)) == 0 {
		return nil, "", fmt.Errorf("%s %s SHA256SUMS is empty", repo, tag)
	}
	for i, line := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		if !sumsLine.MatchString(line) {
			return nil, "", fmt.Errorf("%s %s SHA256SUMS line %d is not <sha256>  <asset>", repo, tag, i+1)
		}
	}
	d := sha256.Sum256(sums)
	got := hex.EncodeToString(d[:])
	pin, err := releasePin(pins, repo, tag)
	if err != nil {
		return nil, "", err
	}
	if pin != "" {
		if pin != got {
			return nil, "", fmt.Errorf("%s %s SHA256SUMS is sha256 %s, but %s pins %s: the release changed after it was pinned", repo, tag, got, releasePinsFile, pin)
		}
		return sums, "pinned " + got, nil
	}
	if len(bytes.TrimSpace(stripComments(signers))) == 0 {
		return nil, "", fmt.Errorf("%s %s is not pinned in %s and release-signers names no key: add the line \"%s %s <sha256 of a SHA256SUMS you checked>\"", repo, tag, releasePinsFile, repo, tag)
	}
	sig, err := releaseFetch(base + "SHA256SUMS.sig")
	if err != nil {
		return nil, "", fmt.Errorf("%s %s is not pinned and its SHA256SUMS.sig cannot be read: %w", repo, tag, err)
	}
	if err := releaseVerifySig(signers, sums, sig); err != nil {
		return nil, "", fmt.Errorf("%s %s: %w", repo, tag, err)
	}
	return sums, "signed " + got, nil
}

func stripComments(b []byte) []byte {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, t)
		}
	}
	return []byte(strings.Join(out, "\n"))
}

// releaseVars reads the variables the -e arguments after -- set, as far as they can be read: a JSON object, or
// name=value words. An -e @file cannot be read here; unknown reports it.
func releaseVars(args []string) (vars map[string]string, unknown bool) {
	vars = map[string]string{}
	after := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			after = true
			continue
		}
		if !after {
			continue
		}
		var v string
		switch {
		case (a == "-e" || a == "--extra-vars") && i+1 < len(args):
			i++
			v = args[i]
		case strings.HasPrefix(a, "--extra-vars="):
			v = strings.TrimPrefix(a, "--extra-vars=")
		case strings.HasPrefix(a, "-e") && len(a) > 2:
			v = a[2:]
		default:
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(v, "@"):
			unknown = true
		case strings.HasPrefix(v, "{"):
			var m map[string]any
			if json.Unmarshal([]byte(v), &m) != nil {
				unknown = true
				continue
			}
			for k, x := range m {
				vars[k] = fmt.Sprint(x)
			}
		default:
			for _, w := range strings.Fields(v) {
				if k, x, ok := strings.Cut(w, "="); ok {
					vars[k] = strings.Trim(x, `"'`)
				}
			}
		}
	}
	return vars, unknown
}

// releaseSums is releaseSumsFile; the package's tests replace it (release_verify_test.go TestMain), so no test reaches
// the network.
var releaseSums = releaseSumsFile

// releaseSumsFile verifies a release's SHA256SUMS and writes it to a private file for the play. It returns the
// file, and a func that removes it.
func releaseSumsFile(base, repo, tag string) (string, func(), error) {
	sums, _, err := verifyReleaseSums(base, repo, tag, readEmbedded(releasePinsFile), readEmbedded(releaseSignersFile))
	if err != nil {
		return "", func() {}, err
	}
	dir, err := os.MkdirTemp("", "nova-release-sums-")
	if err != nil {
		return "", func() {}, err
	}
	p := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(p, sums, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", func() {}, err
	}
	return p, func() { _ = os.RemoveAll(dir) }, nil
}

// readEmbedded reads a file of the binary itself (never the tree tests swap): the pins are this build's.
var readEmbedded = func(name string) []byte {
	b, _ := embedded.ReadFile(name)
	return b
}

// releaseSumsArgs is install's release check: for a release named by tag (not a local directory, not help or a
// listing), the release's SHA256SUMS is verified and handed to the play as nova_tools_sums_file. A
// nova_tools_sums_file on the command line is refused. What cannot be read here (-e @file) is left to the play,
// which refuses a release with no nova_tools_sums_file.
func releaseSumsArgs(args []string) ([]string, func(), error) {
	none := func() {}
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "--syntax-check" || strings.HasPrefix(a, "--list-") {
			return args, none, nil
		}
		if strings.Contains(a, "nova_tools_sums_file") {
			return nil, none, errors.New("nova_tools_sums_file is set by nova-fleet after it verifies the release; leave it out")
		}
	}
	vars, _ := releaseVars(args)
	tag := vars["nova_tools_version"]
	if vars["nova_tools_local_dir"] != "" || !releaseTag.MatchString(tag) {
		return args, none, nil
	}
	repo := vars["nova_tools_repo"]
	if repo == "" {
		repo = "mas-bandwidth/nova-tools"
	}
	base := vars["nova_tools_release_url"]
	if base == "" || strings.Contains(base, "{{") {
		base = "https://github.com/" + repo + "/releases/download"
	}
	p, done, err := releaseSums(base, repo, tag)
	if err != nil {
		return nil, none, err
	}
	ev, _ := json.Marshal(map[string]string{"nova_tools_sums_file": p})
	if !containsDashDash(args) {
		args = append(args, "--")
	}
	return append(args, "-e", string(ev)), done, nil
}

func containsDashDash(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return true
		}
	}
	return false
}
