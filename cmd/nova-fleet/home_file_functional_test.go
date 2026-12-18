//go:build functional

package main

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// home_file_functional_test.go runs roles/authorized-keys/files/home-file.sh for real, as this test's user, over a
// home of the test's own (HOME_FILE_PASSWD) whose path holds a space: authorized_keys by key, any type, every state;
// what it refuses; the runuser branch (HOME_FILE_FORCE_AS, a fake runuser that logs its calls); a race between the
// checks and the write (HOME_FILE_RACE_HOOK); and, for each guard, a copy of the script with that guard taken out,
// which must then do the harm the guard stops. Cold reviews of the 2026-12-17 drift series.

const hfPQ2 = "ssh-mldsa44-ed25519 AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAOtherOtherOther other@node"

type hfRun struct {
	t                     *testing.T
	script, dir, home, pw string
	env                   []string
}

func newHFRun(t *testing.T, script string) *hfRun {
	t.Helper()
	me, err := user.Current()
	require.NoError(t, err)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(dir, "a home") // a space in a part of the path: links() must walk it as one part
	require.NoError(t, os.MkdirAll(home, 0o700))
	pw := filepath.Join(dir, "passwd")
	require.NoError(t, os.WriteFile(pw, []byte(me.Username+":x:1:1::"+home+":/bin/sh\n"), 0o600))
	return &hfRun{t: t, script: script, dir: dir, home: home, pw: pw}
}

func (r *hfRun) keysPath() string { return filepath.Join(r.home, ".ssh", "authorized_keys") }

func (r *hfRun) run(args ...string) (string, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{r.script}, args...)...)
	cmd.Env = append(append(os.Environ(), "HOME_FILE_PASSWD="+r.pw), r.env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "TIMEOUT " + string(out), ctx.Err()
	}
	return strings.TrimSpace(string(out)), err
}

func (r *hfRun) read() string { b, _ := os.ReadFile(r.keysPath()); return string(b) }

func (r *hfRun) seed(content string) {
	r.t.Helper()
	require.NoError(r.t, os.MkdirAll(filepath.Join(r.home, ".ssh"), 0o700))
	require.NoError(r.t, os.WriteFile(r.keysPath(), []byte(content), 0o600))
}

func hfB64(lines ...string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n") + "\n"))
}

func hfScript(t *testing.T) string {
	t.Helper()
	s, err := filepath.Abs("roles/authorized-keys/files/home-file.sh")
	require.NoError(t, err)
	return s
}

// hfMutant is the script with one guard taken out (the text must be there exactly once, so the test follows the script)
func hfMutant(t *testing.T, script string, cuts ...[2]string) string {
	t.Helper()
	b, err := os.ReadFile(script)
	require.NoError(t, err)
	s := string(b)
	for _, c := range cuts {
		require.Equal(t, 1, strings.Count(s, c[0]), "the guard is in the script: %q", c[0])
		s = strings.Replace(s, c[0], c[1], 1)
	}
	p := filepath.Join(t.TempDir(), "home-file.sh")
	require.NoError(t, os.WriteFile(p, []byte(s), 0o755))
	return p
}

func TestFunctionalHomeFileKeysByKeyAnyType(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	r := newHFRun(t, hfScript(t))
	keys := r.keysPath()

	out, err := r.run("keys", "exact", me.Username, "-", "check", hfB64(testControlKeyMLDSA44, "", "# a comment", testFirstKey))
	require.NoError(t, err, out)
	assert.Equal(t, "HOME-FILE "+me.Username+" "+keys+" would-change added=2 removed=0 replaced=0 dropped=0", out)
	assert.NoFileExists(t, keys, "check mode writes nothing")

	out, err = r.run("keys", "exact", me.Username, "-", "write", hfB64(testControlKeyMLDSA44, testFirstKey))
	require.NoError(t, err, out)
	assert.Contains(t, out, " changed added=2 ")
	assert.Equal(t, testControlKeyMLDSA44+"\n"+testFirstKey+"\n", r.read())
	fi, err := os.Stat(keys)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	fi, err = os.Stat(filepath.Dir(keys))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	out, err = r.run("keys", "exact", me.Username, "-", "write", hfB64(testControlKeyMLDSA44, testFirstKey))
	require.NoError(t, err, out)
	assert.Contains(t, out, " unchanged ")

	out, err = r.run("keys", "present", me.Username, keys, "write", hfB64(hfPQ2, testControlKeyMLDSA44))
	require.NoError(t, err, out)
	assert.Contains(t, out, " changed added=1 removed=0 replaced=0 dropped=0")
	assert.Equal(t, testControlKeyMLDSA44+"\n"+testFirstKey+"\n"+hfPQ2+"\n", r.read())

	// absent by the key alone: the line's options and comment do not matter
	out, err = r.run("keys", "absent", me.Username, "-", "write", hfB64("ssh-mldsa44-ed25519 AAAAE3NzaC1tbGRzYTQ0LWVkMjU1MTkAAAVAOtherOtherOther"))
	require.NoError(t, err, out)
	assert.Contains(t, out, " changed added=0 removed=1 ")
	assert.Equal(t, testControlKeyMLDSA44+"\n"+testFirstKey+"\n", r.read())
}

// present puts the given line in place of one of the same key whose options or comment differ: the control node's key
// left as from=... command=... would keep its login restricted, and Tailscale SSH then goes off (a lock-out).
func TestFunctionalHomeFilePresentReplacesARestrictedLineOfTheSameKey(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	r := newHFRun(t, hfScript(t))
	restricted := `from="10.9.9.9",command="/bin/false" ` + testControlKeyMLDSA44
	r.seed(testFirstKey + "\n" + restricted + "\n" + restricted + "\n")
	out, err := r.run("keys", "present", me.Username, "-", "check", hfB64(testControlKeyMLDSA44))
	require.NoError(t, err, out)
	assert.Contains(t, out, " would-change added=0 removed=0 replaced=1 dropped=1", "--check shows the replace and the duplicate dropped")
	out, err = r.run("keys", "present", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
	require.NoError(t, err, out)
	assert.Equal(t, testFirstKey+"\n"+testControlKeyMLDSA44+"\n", r.read())
}

// exact counts every line it drops, comments and lines it cannot read included, and --check shows it
func TestFunctionalHomeFileExactCountsWhatItDrops(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	r := newHFRun(t, hfScript(t))
	r.seed("# old comment\nnot a key line at all\n" + testFirstKey + "\n" + testControlKeyMLDSA44 + "\n")
	out, err := r.run("keys", "exact", me.Username, "-", "check", hfB64(testControlKeyMLDSA44))
	require.NoError(t, err, out)
	assert.Contains(t, out, " would-change added=0 removed=0 replaced=0 dropped=3")
	assert.Contains(t, r.read(), "not a key line at all", "check writes nothing")
}

// a type and blob quoted inside command="..." are never the key: only the key after the options is
func TestFunctionalHomeFileOptionsAreParsedWhole(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	r := newHFRun(t, hfScript(t))
	inner := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIinnerKeyInsideTheCommand"
	line := `command="echo \"` + inner + `\" x",restrict ` + testControlKeyMLDSA44
	r.seed(line + "\n")
	out, err := r.run("keys", "absent", me.Username, "-", "write", hfB64(inner))
	require.NoError(t, err, out)
	assert.Contains(t, out, " unchanged ", "the quoted key is not the line's key")
	assert.Equal(t, line+"\n", r.read())
	out, err = r.run("keys", "absent", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
	require.NoError(t, err, out)
	assert.Contains(t, out, " removed=1 ")
	assert.Equal(t, "", r.read())
}

func TestFunctionalHomeFileRefuses(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		args []string
		prep func(r *hfRun)
		want string
	}{
		"empty list":           {[]string{"keys", "absent", me.Username, "-", "write", hfB64("")}, nil, "no key line given"},
		"only comments":        {[]string{"keys", "exact", me.Username, "-", "write", hfB64("# x", "")}, nil, "no key line given"},
		"not base64":           {[]string{"keys", "absent", me.Username, "-", "write", "not*base64!!"}, nil, "not base64"},
		"base64 of junk":       {[]string{"keys", "absent", me.Username, "-", "write", "AAAA"}, nil, "no key line given"},
		"bad padding":          {[]string{"keys", "absent", me.Username, "-", "write", "QUJD=A"}, nil, "HOME-FILE-REFUSED"},
		"a line it can't read": {[]string{"keys", "exact", me.Username, "-", "write", hfB64("ssh-mldsa44-ed25519 notbase64 x")}, nil, "BADLINE 1"},
		"outside .ssh":         {[]string{"keys", "exact", me.Username, "/etc/passwd", "write", hfB64(testFirstKey)}, nil, "not in "},
		"not directly in .ssh": {[]string{"keys", "exact", me.Username, "SUB", "write", hfB64(testFirstKey)}, nil, "not directly in "},
		"unreadable file": {[]string{"keys", "absent", me.Username, "-", "write", hfB64(testFirstKey)},
			func(r *hfRun) { r.seed(testFirstKey + "\n"); require.NoError(t, os.Chmod(r.keysPath(), 0)) }, "cannot read it"},
		"a FIFO": {[]string{"keys", "absent", me.Username, "-", "write", hfB64(testFirstKey)},
			func(r *hfRun) {
				require.NoError(t, os.MkdirAll(filepath.Join(r.home, ".ssh"), 0o700))
				require.NoError(t, syscall.Mkfifo(r.keysPath(), 0o600))
			}, "cannot read it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHFRun(t, hfScript(t))
			r.seed(testFirstKey + "\n")
			if tc.prep != nil {
				require.NoError(t, os.Remove(r.keysPath()))
				tc.prep(r)
			}
			args := append([]string{}, tc.args...)
			for i := range args {
				if args[i] == "SUB" {
					args[i] = filepath.Join(r.home, ".ssh", "sub", "authorized_keys")
				}
			}
			out, err := r.run(args...)
			require.Error(t, err, out)
			assert.NotContains(t, out, "TIMEOUT")
			assert.Contains(t, out, "HOME-FILE-REFUSED")
			assert.Contains(t, out, tc.want)
			assert.Contains(t, out, "nothing was written")
			if tc.prep == nil {
				assert.Equal(t, testFirstKey+"\n", r.read(), "the file is as it was")
			}
		})
	}
}

// the runuser branch: every read and write of the login's files goes through runuser -u <login> --
func TestFunctionalHomeFileGoesThroughRunuser(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	r := newHFRun(t, hfScript(t))
	bin := filepath.Join(r.dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	log := filepath.Join(r.dir, "runuser.log")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "runuser"), []byte("#!/bin/sh\necho \"$*\" >> "+log+"\n[ \"$1\" = -u ] && [ \"$3\" = -- ] || exit 9\nshift 3\nexec \"$@\"\n"), 0o755))
	r.env = []string{"HOME_FILE_FORCE_AS=1", "PATH=" + bin + ":" + os.Getenv("PATH")}
	r.seed(testFirstKey + "\n")
	out, err := r.run("keys", "present", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
	require.NoError(t, err, out)
	b, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Contains(t, string(b), "-u "+me.Username+" -- cat "+r.keysPath(), "the read is the login's")
	assert.Contains(t, string(b), "-u "+me.Username+" -- sh -c", "the write is the login's")
	assert.Equal(t, testFirstKey+"\n"+testControlKeyMLDSA44+"\n", r.read())
}

// a race: ~/.ssh swapped for a link to a directory outside after the checks
func hfSwap(r *hfRun, point, outside string) {
	r.env = append(r.env, "HOME_FILE_RACE_HOOK=[ \"$HOME_FILE_POINT\" = "+point+" ] && mv '"+filepath.Join(r.home, ".ssh")+"' '"+filepath.Join(r.dir, "moved")+"' && ln -s '"+outside+"' '"+filepath.Join(r.home, ".ssh")+"'; true")
}

func TestFunctionalHomeFileRaces(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	t.Run("swapped before the write: the login's write refuses the link", func(t *testing.T) {
		t.Parallel()
		r := newHFRun(t, hfScript(t))
		outside := t.TempDir()
		r.seed(testFirstKey + "\n")
		hfSwap(r, "before-write", outside)
		out, err := r.run("keys", "present", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
		require.Error(t, err, out)
		assert.Contains(t, out, "HOME-FILE-REFUSED")
		e, _ := os.ReadDir(outside)
		assert.Empty(t, e, "nothing written through the link")
	})
	t.Run("swapped after the write: the re-check refuses", func(t *testing.T) {
		t.Parallel()
		r := newHFRun(t, hfScript(t))
		r.seed(testFirstKey + "\n")
		hfSwap(r, "after-write", t.TempDir())
		out, err := r.run("keys", "present", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
		require.Error(t, err, out)
		assert.Contains(t, out, "became a link during the write")
	})
}

// each guard taken out: the harm it stops then happens (or the refusal goes), so every guard is load-bearing
func TestFunctionalHomeFileEachGuardIsNeeded(t *testing.T) {
	t.Parallel()
	me, err := user.Current()
	require.NoError(t, err)
	script := hfScript(t)
	t.Run("the login's own link check in the write", func(t *testing.T) {
		t.Parallel()
		r := newHFRun(t, hfMutant(t, script, [2]string{"\t\t[ ! -L \"$d\" ]\n", "\n"}))
		outside := t.TempDir()
		r.seed(testFirstKey + "\n")
		hfSwap(r, "before-write", outside)
		_, _ = r.run("keys", "present", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
		e, _ := os.ReadDir(outside)
		assert.NotEmpty(t, e, "without it the write goes through the link")
	})
	t.Run("the re-check after the write", func(t *testing.T) {
		t.Parallel()
		r := newHFRun(t, hfMutant(t, script, [2]string{`	l=$(links "$login" "$rel") || refused "$login $path became a link during the write: $(printf '%s' "$l" | tr '\n' ' ')"`, "\t:"}))
		r.seed(testFirstKey + "\n")
		hfSwap(r, "after-write", t.TempDir())
		out, err := r.run("keys", "present", me.Username, "-", "write", hfB64(testControlKeyMLDSA44))
		assert.NoError(t, err, out)
	})
	t.Run("not directly in .ssh", func(t *testing.T) {
		t.Parallel()
		r := newHFRun(t, hfMutant(t, script, [2]string{`	case "${rel#.ssh/}" in */*|"") refused "$login $path: not directly in $home/.ssh" ;; esac`, "\t:"}))
		p := filepath.Join(r.home, ".ssh", "sub", "authorized_keys")
		out, err := r.run("keys", "exact", me.Username, p, "write", hfB64(testFirstKey))
		assert.NoError(t, err, out)
		assert.FileExists(t, p)
	})
	t.Run("the above-the-home rule", func(t *testing.T) {
		t.Parallel()
		// the home reached through a link this test's user owns: refused; with the rule out, written
		for _, mutant := range []bool{false, true} {
			s := script
			if mutant {
				s = hfMutant(t, script, [2]string{`*) [ -n "$(find "$q" -maxdepth 0 -user 0 2>/dev/null)" ] || { echo "LINKED $login $q (above the home, not root's)"; bad=1; } ;;`, `*) : ;;`})
			}
			r := newHFRun(t, s)
			real := filepath.Join(r.dir, "real")
			require.NoError(t, os.Rename(r.home, real))
			via := filepath.Join(r.dir, "via")
			require.NoError(t, os.Symlink(real, via))
			r.home = filepath.Join(via, filepath.Base(r.home))
			require.NoError(t, os.MkdirAll(r.home, 0o700))
			require.NoError(t, os.WriteFile(r.pw, []byte(me.Username+":x:1:1::"+r.home+":/bin/sh\n"), 0o600))
			out, err := r.run("keys", "exact", me.Username, "-", "write", hfB64(testFirstKey))
			if mutant {
				assert.NoError(t, err, out)
			} else {
				require.Error(t, err, out)
				assert.Contains(t, out, "(above the home, not root's)")
			}
		}
	})
	t.Run("the want file is told by its name, not by FNR == NR", func(t *testing.T) {
		t.Parallel()
		noChecks := [][2]string{
			{`	grep -v '^[[:space:]]*#' "$tmp/want" | grep -q '[^[:space:]]' || refused "$login $path: no key line given"`, "\t:"},
			{`			if (nw == 0) { print "NOKEY: no key line given" > cnt; exit 2 }`, ""},
			// and the alphabet check, so an empty argument decodes to a zero-byte want (what the macOS fallback made of
			// a bad list before the decode was from a file)
			{`	LC_ALL=C grep -q '^[A-Za-z0-9+/=]*$' "$tmp/want.b64" || refused "$login $path: the key lines are not base64"`, "\t:"},
		}
		// with the empty-list checks out, a zero-byte absent still leaves the file: the existing lines are never wanted
		r := newHFRun(t, hfMutant(t, script, noChecks...))
		r.seed(testFirstKey + "\n")
		out, err := r.run("keys", "absent", me.Username, "-", "write", "")
		require.NoError(t, err, out)
		assert.Equal(t, testFirstKey+"\n", r.read())
		// and with FNR == NR, a zero-byte want makes every existing line wanted: absent removes them all
		r = newHFRun(t, hfMutant(t, script, append(noChecks, [2]string{"FILENAME == ARGV[1] {", "FNR == NR {"})...))
		r.seed(testFirstKey + "\n")
		out, err = r.run("keys", "absent", me.Username, "-", "write", "")
		require.NoError(t, err, out)
		assert.Equal(t, "", r.read(), "FNR == NR wipes the file")
	})
	t.Run("an empty list", func(t *testing.T) {
		t.Parallel()
		r := newHFRun(t, hfMutant(t, script,
			[2]string{`	grep -v '^[[:space:]]*#' "$tmp/want" | grep -q '[^[:space:]]' || refused "$login $path: no key line given"`, "\t:"},
			[2]string{`			if (nw == 0) { print "NOKEY: no key line given" > cnt; exit 2 }`, ""}))
		r.seed(testFirstKey + "\n")
		out, err := r.run("keys", "exact", me.Username, "-", "write", hfB64(""))
		assert.NoError(t, err, out)
		assert.Equal(t, "", r.read(), "without both checks an empty list wipes the file")
	})
}
