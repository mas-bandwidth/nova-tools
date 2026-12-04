//go:build functional && !windows

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trial_assets_functional_test.go runs the trial-assets play (trial_assets_play_test.go is the structural half) on
// localhost as a bench, against two local repositories standing in for schema-referee and schema (file://, so no
// credential), a Go module proxy made here (file://, so no network) serving schema's one dependency, and an SDK whose
// go is this machine's and whose scala-cli is a stand-in that checks the environment it is given, fills
// COURSIER_CACHE online and needs it offline; and files/tree.py, which the control node and a bench share.

func trialGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// trialCommit writes files (a body starting -> is a link to what follows; #! is executable) and commits them.
func trialCommit(t *testing.T, repo string, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		_ = os.Remove(p)
		if target, ok := strings.CutPrefix(body, "->"); ok {
			require.NoError(t, os.Symlink(target, p))
			continue
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(body, "#!") {
			mode = 0o755
		}
		require.NoError(t, os.WriteFile(p, []byte(body), mode))
	}
	trialGit(t, repo, "add", "-A")
	trialGit(t, repo, "commit", "-q", "-m", "c")
	return trialGit(t, repo, "rev-parse", "HEAD")
}

func trialRepo(t *testing.T, dir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	trialGit(t, dir, "init", "-q")
	trialGit(t, dir, "config", "uploadpack.allowAnySHA1InWant", "true") // a fetch by hash, as GitHub serves one
	return dir
}

func needTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed on this machine", tool)
		}
	}
}

func treePy(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("python3", append([]string{"-I", trialAssetsRole + "/files/tree.py"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func writeTar(t *testing.T, path string, hdrs ...tar.Header) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	w := tar.NewWriter(f)
	for i := range hdrs {
		require.NoError(t, w.WriteHeader(&hdrs[i]))
	}
	require.NoError(t, w.Close())
	require.NoError(t, f.Close())
}

func TestFunctionalTrialAssetsTreePy(t *testing.T) {
	t.Parallel()
	needTools(t, "python3", "git")
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", tmp).Run() })
	repo := trialRepo(t, filepath.Join(tmp, "repo"))
	a := trialCommit(t, repo, map[string]string{"README.md": "referee\n", "run-referee.sh": "#!/bin/sh\necho ok\n",
		"scala/x/Case.scala": "object Case\n", "latest": "->scala/x"})
	b := trialCommit(t, repo, map[string]string{"run-referee.sh": "#!/bin/sh\necho changed\n"})
	archive := func(commit string) string {
		p := filepath.Join(tmp, commit+".tar")
		trialGit(t, repo, "archive", "--format=tar", "-o", p, commit)
		return p
	}
	digestOf := func(commit, dest string) string {
		_, err := treePy(t, "extract", archive(commit), dest)
		require.NoError(t, err)
		d, err := treePy(t, "digest", dest)
		require.NoError(t, err)
		require.Regexp(t, `^[0-9a-f]{64}$`, d)
		return d
	}

	t.Run("digest", func(t *testing.T) {
		a1, a2 := digestOf(a, filepath.Join(tmp, "a1")), digestOf(a, filepath.Join(tmp, "a2"))
		assert.Equal(t, a1, a2, "the same commit unpacks to the same digest")
		assert.NotEqual(t, a1, digestOf(b, filepath.Join(tmp, "b")), "another commit's differs")
		st, err := os.Stat(filepath.Join(tmp, "a1", "run-referee.sh"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), st.Mode().Perm())
		target, err := os.Readlink(filepath.Join(tmp, "a1", "latest"))
		require.NoError(t, err)
		assert.Equal(t, "scala/x", target)
		// a tree changed in place, or its executable bit, is another digest; a skipped top-level entry is not counted
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "a2", "README.md"), []byte("edited\n"), 0o644))
		d, _ := treePy(t, "digest", filepath.Join(tmp, "a2"))
		assert.NotEqual(t, a1, d)
		require.NoError(t, os.Chmod(filepath.Join(tmp, "a1", "run-referee.sh"), 0o644))
		d, _ = treePy(t, "digest", filepath.Join(tmp, "a1"))
		assert.NotEqual(t, a1, d)
		require.NoError(t, os.Chmod(filepath.Join(tmp, "a1", "run-referee.sh"), 0o755))
		require.NoError(t, os.Mkdir(filepath.Join(tmp, "a1", ".nova-schema"), 0o755))
		d, _ = treePy(t, "digest", filepath.Join(tmp, "a1"), ".nova-schema")
		assert.Equal(t, a1, d)
		d, _ = treePy(t, "digest", filepath.Join(tmp, "none"))
		assert.Equal(t, "missing", d)
	})

	t.Run("extract refuses", func(t *testing.T) {
		require.NoError(t, os.Mkdir(filepath.Join(tmp, "exists"), 0o755))
		_, err := treePy(t, "extract", archive(a), filepath.Join(tmp, "exists"))
		assert.Error(t, err, "an existing destination")
		for name, hdrs := range map[string][]tar.Header{
			"dotdot":   {{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644}},
			"absolute": {{Name: "/tmp/evil", Typeflag: tar.TypeReg, Mode: 0o644}},
			"linkout":  {{Name: "out", Typeflag: tar.TypeSymlink, Linkname: "../../etc"}},
			"device":   {{Name: "dev", Typeflag: tar.TypeChar}},
			"newline":  {{Name: "a\nb", Typeflag: tar.TypeReg, Mode: 0o644}},
			// each link's target is inside the tree as written, but the chain resolves outside it
			"chain": {{Name: "x/", Typeflag: tar.TypeDir, Mode: 0o755}, {Name: "x/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
				{Name: "out", Typeflag: tar.TypeSymlink, Linkname: "x/up/.."}},
			"under-link": {{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "."}, {Name: "l/f", Typeflag: tar.TypeReg, Mode: 0o644}},
		} {
			p := filepath.Join(tmp, name+".tar")
			writeTar(t, p, hdrs...)
			dest := filepath.Join(tmp, "x-"+name)
			out, err := treePy(t, "extract", p, dest)
			assert.Error(t, err, name)
			assert.Contains(t, out, "TRIAL-ASSETS tree.py: ", name)
			assert.NoDirExists(t, dest, "%s: a refusal removes what was unpacked", name)
		}
	})

	t.Run("where", func(t *testing.T) {
		me, err := user.Current()
		require.NoError(t, err)
		home, sdk := filepath.Join(tmp, "home"), filepath.Join(tmp, "home", "sdk")
		require.NoError(t, os.MkdirAll(sdk, 0o755))
		require.NoError(t, os.Mkdir(filepath.Join(home, "plain"), 0o700))
		require.NoError(t, os.Symlink(sdk, filepath.Join(home, "linked")))
		require.NoError(t, os.WriteFile(filepath.Join(home, "file"), nil, 0o600))
		for _, c := range []struct{ dest, home, login, want string }{
			{home + "/schema-referee", home, me.Username, "ok"},
			{home + "/plain", home, me.Username, "ok"},
			{"/opt/nova/schema-referee", home, me.Username, "refused: its directory /opt/nova is not the login's home"},
			{tmp + "/elsewhere/schema-referee", home, me.Username, "refused: its directory"},
			{home + "/linked", home, me.Username, "is a link"},
			{home + "/file", home, me.Username, "is not a directory"},
			{home + "/plain", home, "someone-else", "is owned by " + me.Username + ", not the login someone-else"},
			{sdk + "/schema-referee", sdk, me.Username, "refused: it is in the SDK"},
			{home + "/sdk", home, me.Username, "refused: it is in the SDK"},
			{home + "/.hidden", home, me.Username, "refused: not an absolute path to a plain name"},
		} {
			out, err := treePy(t, "where", c.dest, c.home, sdk, c.login)
			assert.Contains(t, out, c.want, c.dest)
			assert.Equal(t, c.want == "ok", err == nil, c.dest)
		}
		if runtime.GOOS == "darwin" {
			// macOS: the home compared case-folded, as its filesystem does
			out, _ := treePy(t, "where", strings.ToUpper(home)+"/schema-referee", home, sdk, me.Username)
			assert.Equal(t, "ok", out)
		}
	})

	t.Run("place, sweep and lock", func(t *testing.T) {
		dir := filepath.Join(tmp, "place")
		makeTree(t, dir, []string{"c/x", ".c.stage-1/y", ".c.old-2/z", ".c.work-3", ".other.stage-4"}, nil, nil)
		require.NoError(t, exec.Command("chmod", "-R", "a-w", dir+"/c", dir+"/.c.stage-1", dir+"/.c.old-2").Run())
		// read-only directories are exchanged in one rename: the stage then holds the old tree
		out, err := treePy(t, "place", dir+"/.c.stage-1", dir+"/c")
		require.NoError(t, err, out)
		assert.Equal(t, dir+"/.c.stage-1", out)
		assert.DirExists(t, dir+"/c/y")
		assert.DirExists(t, dir+"/.c.stage-1/x")
		out, err = treePy(t, "place", dir+"/.c.work-3", dir+"/new")
		require.NoError(t, err)
		assert.Empty(t, out, "nothing was there")
		// the sweep names (--dry) and removes only what is beside this destination
		out, _ = treePy(t, "sweep", "--dry", dir+"/c")
		assert.Equal(t, dir+"/.c.old-2\n"+dir+"/.c.stage-1", out)
		assert.DirExists(t, dir+"/.c.old-2")
		_, err = treePy(t, "sweep", dir+"/c")
		require.NoError(t, err)
		assert.NoDirExists(t, dir+"/.c.old-2")
		assert.NoDirExists(t, dir+"/.c.stage-1")
		assert.DirExists(t, dir+"/.other.stage-4")
		// without an exchange (a filesystem with none; TRIAL_ASSETS_TEST_NO_EXCHANGE, the tests' switch), two renames:
		// the old one aside in its own directory, then the stage in place
		makeTree(t, dir, []string{".n.stage-1/new", "n/old"}, nil, nil)
		require.NoError(t, exec.Command("chmod", "-R", "a-w", dir+"/n", dir+"/.n.stage-1").Run())
		cmd := exec.Command("python3", "-I", trialAssetsRole+"/files/tree.py", "place", dir+"/.n.stage-1", dir+"/n")
		cmd.Env = append(os.Environ(), "TRIAL_ASSETS_TEST_NO_EXCHANGE=1")
		b, err := cmd.CombinedOutput()
		require.NoError(t, err, string(b))
		old := strings.TrimSpace(string(b))
		assert.Regexp(t, `/\.n\.old-[0-9a-f]{8}$`, old)
		assert.DirExists(t, dir+"/n/new")
		assert.DirExists(t, old+"/old")
		assert.NoDirExists(t, dir+"/.n.stage-1")

		// two runs' work directories: the sweep removes the one no live run holds, and leaves the held one
		makeTree(t, dir, []string{".w.work-live", ".w.work-dead", ".w.work-old"}, []string{".w.work-dead/.held"}, nil)
		_, err = treePy(t, "hold", dir+"/.w.work-live/.held", "60")
		require.NoError(t, err)
		_, err = treePy(t, "hold", dir+"/.w.work-live/.held", "60")
		assert.Error(t, err, "a held lock is not taken twice")
		out, _ = treePy(t, "sweep", "--dry", dir+"/w")
		assert.Equal(t, dir+"/.w.work-dead\nheld "+dir+"/.w.work-live\n"+dir+"/.w.work-old", out)
		out, _ = treePy(t, "sweep", dir+"/w")
		assert.Equal(t, dir+"/.w.work-dead\nheld "+dir+"/.w.work-live\n"+dir+"/.w.work-old", out)
		assert.DirExists(t, dir+"/.w.work-live")
		assert.NoDirExists(t, dir+"/.w.work-dead")
		assert.NoDirExists(t, dir+"/.w.work-old")
		// the holder lets go once its directory is gone
		require.NoError(t, os.RemoveAll(dir+"/.w.work-live"))
		require.NoError(t, os.Mkdir(dir+"/.w.work-live", 0o755))
		require.Eventually(t, func() bool {
			_, err := treePy(t, "hold", dir+"/.w.work-live/.held", "1")
			return err == nil
		}, 10*time.Second, 200*time.Millisecond)

		// a link in a lock's place is refused, never followed
		require.NoError(t, os.Symlink(dir+"/target", dir+"/.l.lock"))
		_, err = treePy(t, "lock", dir+"/.l.lock", "true")
		assert.Error(t, err)
		assert.NoFileExists(t, dir+"/target")

		// a second holder of the lock waits for the first
		lock := dir + "/.c.lock"
		first := exec.Command("python3", "-I", trialAssetsRole+"/files/tree.py", "lock", lock, "sh", "-c", "sleep 2")
		require.NoError(t, first.Start())
		time.Sleep(500 * time.Millisecond)
		start := time.Now()
		_, err = treePy(t, "lock", lock, "true")
		require.NoError(t, err)
		assert.Greater(t, time.Since(start), time.Second)
		require.NoError(t, first.Wait())
	})

	t.Run("pinned", func(t *testing.T) {
		cache := filepath.Join(tmp, "pinned")
		repo := filepath.Join(cache, "https", "repo1.maven.org", "maven2")
		makeTree(t, repo, []string{"g/a/1", "g/b/1"}, nil, nil)
		write := func(rel, body string) {
			require.NoError(t, os.WriteFile(filepath.Join(repo, rel), []byte(body), 0o644))
		}
		write("g/a/1/a-1.jar", "a\n")
		write("g/b/1/b-1.pom", "b\n")
		lock := filepath.Join(tmp, "pinned.lock")
		require.NoError(t, os.WriteFile(lock, []byte("# a comment\n\n"+sha256Hex("a\n")+"  g/a/1/a-1.jar\n"+sha256Hex("b\n")+"  g/b/1/b-1.pom\n"), 0o644))
		pinned := func() string {
			out, err := treePy(t, "pinned", lock, cache)
			if out == "ok" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			return out
		}
		assert.Equal(t, "ok", pinned())

		// coursier's own records of a download and a version listing are not artifacts; .nova-schema is the role's
		write("g/a/1/.a-1.jar__sha1", "x")
		write("g/a/maven-metadata.xml", "<metadata/>")
		makeTree(t, cache, []string{".nova-schema"}, []string{".nova-schema/PIN"}, nil)
		assert.Equal(t, "ok", pinned())

		// a jar the lock does not name, a changed one, a missing one, a link, a file outside the repository
		write("g/a/1/extra.jar", "x")
		assert.Equal(t, "https/repo1.maven.org/maven2/g/a/1/extra.jar is not in the lock", pinned())
		require.NoError(t, os.Remove(filepath.Join(repo, "g/a/1/extra.jar")))
		write("g/b/1/b-1.pom", "changed\n")
		assert.Equal(t, "g/b/1/b-1.pom does not match its pinned SHA-256", pinned())
		write("g/b/1/b-1.pom", "b\n")
		require.NoError(t, os.Rename(filepath.Join(repo, "g/a/1/a-1.jar"), filepath.Join(tmp, "a-1.jar")))
		assert.Equal(t, "g/a/1/a-1.jar is missing", pinned())
		require.NoError(t, os.Symlink(filepath.Join(tmp, "a-1.jar"), filepath.Join(repo, "g/a/1/a-1.jar")))
		assert.Equal(t, "g/a/1/a-1.jar is missing", pinned(), "an artifact is a regular file, never a link")
		require.NoError(t, os.Remove(filepath.Join(repo, "g/a/1/a-1.jar")))
		require.NoError(t, os.Rename(filepath.Join(tmp, "a-1.jar"), filepath.Join(repo, "g/a/1/a-1.jar")))
		require.NoError(t, os.Symlink("/", filepath.Join(repo, "g/root")))
		assert.Equal(t, "https/repo1.maven.org/maven2/g/root is a link", pinned())
		require.NoError(t, os.Remove(filepath.Join(repo, "g/root")))
		require.NoError(t, os.WriteFile(filepath.Join(cache, "stray"), []byte("x"), 0o644))
		assert.Equal(t, "stray is not in the lock", pinned())
		require.NoError(t, os.Remove(filepath.Join(cache, "stray")))
		assert.Equal(t, "ok", pinned())

		// a malformed lock is refused: a short digest, a path leaving the repository, a path twice, no artifact
		for name, body := range map[string]string{
			"short digest": "abc  g/a/1/a-1.jar\n",
			"dotdot":       sha256Hex("a\n") + "  ../a-1.jar\n",
			"absolute":     sha256Hex("a\n") + "  /g/a/1/a-1.jar\n",
			"twice":        sha256Hex("a\n") + "  g/a/1/a-1.jar\n" + sha256Hex("a\n") + "  g/a/1/a-1.jar\n",
			"empty":        "# nothing\n",
		} {
			bad := filepath.Join(tmp, "bad.lock")
			require.NoError(t, os.WriteFile(bad, []byte(body), 0o644))
			out, err := treePy(t, "pinned", bad, cache)
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, name)
			assert.Equal(t, 2, exit.ExitCode(), name)
			assert.Contains(t, out, "TRIAL-ASSETS tree.py: "+bad, name)
		}
	})
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// hash1 is go.sum's h1: hash of a set of files (golang.org/x/mod/sumdb/dirhash.Hash1).
func hash1(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%x  %s\n", sha256.Sum256(files[n]), n)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// goProxy writes a module proxy serving example.com/dep v1.0.0 into dir and returns go.sum's lines for it.
func goProxy(t *testing.T, dir string) string {
	t.Helper()
	const mod = "module example.com/dep\n\ngo 1.21\n"
	src := map[string][]byte{
		"example.com/dep@v1.0.0/go.mod": []byte(mod),
		"example.com/dep@v1.0.0/dep.go": []byte("package dep\n\nfunc Answer() int { return 42 }\n"),
	}
	v := filepath.Join(dir, "example.com", "dep", "@v")
	require.NoError(t, os.MkdirAll(v, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(v, "list"), []byte("v1.0.0\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(v, "v1.0.0.info"), []byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(v, "v1.0.0.mod"), []byte(mod), 0o644))
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, n := range []string{"example.com/dep@v1.0.0/dep.go", "example.com/dep@v1.0.0/go.mod"} {
		w, err := z.Create(n)
		require.NoError(t, err)
		_, err = w.Write(src[n])
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	require.NoError(t, os.WriteFile(filepath.Join(v, "v1.0.0.zip"), buf.Bytes(), 0o644))
	return "example.com/dep v1.0.0 " + hash1(src) + "\nexample.com/dep v1.0.0/go.mod " + hash1(map[string][]byte{"go.mod": []byte(mod)}) + "\n"
}

// the scala-cli stand-in: it fails unless it has the environment of a wall (user.home given and the fresh HOME, its
// own SCALA_CLI_HOME there, none of the login's coursier or JVM options); without -Duser.home it writes where the
// native launcher would, the login's real home; online it puts munit in COURSIER_CACHE, offline it needs it there
const fakeScalaCLI = `#!/bin/sh
uh=
for a in "$@"; do case "$a" in -Duser.home=*) uh=${a#-Duser.home=}; break ;; esac; done
[ -n "$uh" ] || uh=$TRIAL_STANDIN_PASSWD_HOME
mkdir -p "$uh/.cache/stand-in" && echo run >>"$uh/.cache/stand-in/runs"
for v in COURSIER_REPOSITORIES COURSIER_MIRRORS COURSIER_CREDENTIALS JDK_JAVA_OPTIONS JAVA_OPTS; do
  eval "x=\${$v+set}"; [ -z "$x" ] || { echo "$v is set"; exit 1; }
done
[ "${JAVA_TOOL_OPTIONS:-}" = -XX:-UsePerfData ] || { echo "JAVA_TOOL_OPTIONS is '${JAVA_TOOL_OPTIONS:-}', not -XX:-UsePerfData alone"; exit 1; }
case "$PWD" in "$TRIAL_STANDIN_WORK"/.schema-referee.work-*/tmp.*) ;; *) echo "run in $PWD, not under the run's work directory"; exit 1 ;; esac
[ "$uh" = "$HOME" ] || { echo "user.home $uh is not HOME $HOME"; exit 1; }
case "$SCALA_CLI_HOME" in "$HOME"/*) ;; *) echo "SCALA_CLI_HOME $SCALA_CLI_HOME is not in HOME"; exit 1 ;; esac
case " $* " in *" --server=false "*) ;; *) echo "not --server=false"; exit 1 ;; esac
if [ -n "${TRIAL_STANDIN_HANG:-}" ] && [ -e "$TRIAL_STANDIN_HANG" ]; then
  touch "$TRIAL_STANDIN_STARTED"
  while [ -e "$TRIAL_STANDIN_HANG" ]; do sleep 0.2; done
fi
a="$COURSIER_CACHE/https/repo1.maven.org/maven2/org/scalameta/munit_3/1.2.1/munit_3-1.2.1.jar"
grep -q 'munit::1.2.1' t/trial.test.scala || { echo "no munit 1.2.1 directive"; exit 1; }
if [ "${COURSIER_MODE:-}" = offline ]; then
  [ -f "$a" ] || { echo "not found: $a"; exit 1; }
else
  mkdir -p "$(dirname "$a")" && echo jar >"$a"
fi
echo "TrialAssetsSuite:"
echo "  + adds"
`

const refereeMarker = "REFEREE-BYTES-9f1c2e"

type trialFixture struct {
	t                                  *testing.T
	fleet, tmp, repos, referee, schema string
	refA, schemaA                      string
	sdk, home, realHome, ctlTmp, inv   string
	lock                               string
	hang, started, paused              string
}

func newTrialFixture(t *testing.T) *trialFixture {
	t.Helper()
	needTools(t, "ansible-playbook", "git", "go", "python3")
	f := &trialFixture{t: t}
	var err error
	f.fleet, err = filepath.Abs(".")
	require.NoError(t, err)
	f.tmp, err = filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	// the caches are read-only, as on a bench: writable again before the temporary directory goes
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", f.tmp).Run() })
	t.Cleanup(func() { _ = exec.Command("pkill", "-f", "tree.py hold "+f.tmp+"/").Run() }) // a holder an interrupted run left

	f.repos = filepath.Join(f.tmp, "repos")
	f.referee = trialRepo(t, filepath.Join(f.repos, "schema-referee.git"))
	f.refA = trialCommit(t, f.referee, map[string]string{"README.md": "referee a " + refereeMarker + "\n", "run-referee.sh": "#!/bin/sh\n",
		"scala/Case.scala": "object Case\n"})
	proxy := filepath.Join(f.tmp, "goproxy")
	sum := goProxy(t, proxy)
	f.schema = trialRepo(t, filepath.Join(f.repos, "schema.git"))
	f.schemaA = trialCommit(t, f.schema, map[string]string{"go.mod": "module example.com/schema\n\ngo 1.21\n\nrequire example.com/dep v1.0.0\n", "go.sum": sum})

	// the SDK: this machine's go, the scala-cli stand-in, a JDK 21's release file, and env.sh naming them
	f.sdk = filepath.Join(f.tmp, "sdk")
	goBin, err := exec.LookPath("go")
	require.NoError(t, err)
	goBin, err = filepath.EvalSymlinks(goBin)
	require.NoError(t, err)
	for _, d := range []string{"bin", "scala-cli-1.19.0", "jdk"} {
		require.NoError(t, os.MkdirAll(filepath.Join(f.sdk, d), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(f.sdk, "scala-cli-1.19.0", "scala-cli"), []byte(fakeScalaCLI), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(f.sdk, "scala-cli-1.19.0", "scala-cli"), filepath.Join(f.sdk, "bin", "scala-cli")))
	require.NoError(t, os.Symlink(goBin, filepath.Join(f.sdk, "bin", "go")))
	require.NoError(t, os.WriteFile(filepath.Join(f.sdk, "jdk", "release"), []byte("JAVA_VERSION=\"21.0.12\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(f.sdk, "env.sh"), []byte("export JAVA_HOME="+f.sdk+"/jdk\nexport PATH="+f.sdk+"/bin:$PATH\n"), 0o644))

	f.home = filepath.Join(f.tmp, "home")
	f.realHome = filepath.Join(f.tmp, "real-home") // the HOME ansible runs with: nothing may write its caches
	f.ctlTmp = filepath.Join(f.tmp, "ctl-tmp")
	for _, d := range []string{f.home, f.realHome, f.ctlTmp} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	f.inv = filepath.Join(f.tmp, "hosts.ini")
	require.NoError(t, os.WriteFile(f.inv, []byte("[bench]\nlocalhost ansible_connection=local ansible_python_interpreter=auto_silent\n"), 0o600))
	f.hang, f.started, f.paused = filepath.Join(f.tmp, "hang"), filepath.Join(f.tmp, "started"), filepath.Join(f.tmp, "paused")
	// the coursier cache's lock: the one artifact the stand-in fetches, with the digest of what it writes
	f.lock = filepath.Join(f.tmp, "stand-in.lock")
	require.NoError(t, os.WriteFile(f.lock, []byte(sha256Hex("jar\n")+"  org/scalameta/munit_3/1.2.1/munit_3-1.2.1.jar\n"), 0o644))
	return f
}

func (f *trialFixture) dest() string { return filepath.Join(f.home, "schema-referee") }

func (f *trialFixture) command(ctx context.Context, refereeRef string, extra ...string) *exec.Cmd {
	return f.commandOf(ctx, "ansible-playbook", []string{"-i", f.inv, filepath.Join(f.fleet, "trial-assets.yml")}, refereeRef, extra...)
}

// commandOf runs bin with head, then the fixture's variables and extra (a nova-fleet binary gives "--" before them); an
// empty refereeRef names no commit at all
func (f *trialFixture) commandOf(ctx context.Context, bin string, head []string, refereeRef string, extra ...string) *exec.Cmd {
	args := head
	if refereeRef != "" {
		args = append(args, "-e", "nova_schema_referee_ref="+refereeRef, "-e", "nova_schema_ref="+f.schemaA)
	}
	args = append(args, "-e", "nova_trial_coursier_lock="+f.lock,
		"-e", "nova_trial_git_base=file://"+f.repos, "-e", "nova_trial_git_credential=",
		"-e", "nova_trial_goproxy=file://"+filepath.Join(f.tmp, "goproxy"),
		"-e", "nova_sdk_dir="+f.sdk, "-e", "nova_trial_home="+f.home)
	args = append(args, extra...)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "TMPDIR="+f.ctlTmp, "HOME="+f.realHome,
		"ANSIBLE_LOCAL_TEMP="+filepath.Join(f.tmp, "ansible-local"), "ANSIBLE_REMOTE_TMP="+filepath.Join(f.tmp, "ansible-remote"),
		"TRIAL_STANDIN_PASSWD_HOME="+f.realHome, "TRIAL_STANDIN_HANG="+f.hang, "TRIAL_STANDIN_STARTED="+f.started,
		"TRIAL_STANDIN_WORK="+f.home, "TRIAL_ASSETS_TEST_PAUSED="+f.paused,
		// the login's own settings, which no run may take: each would change what is fetched or how
		"JAVA_TOOL_OPTIONS=-Dpoison", "JDK_JAVA_OPTIONS=-Dpoison", "JAVA_OPTS=-Dpoison", "COURSIER_REPOSITORIES=https://poison.invalid",
		"COURSIER_MIRRORS=/poison", "COURSIER_CREDENTIALS=poison", "GOFLAGS=-mod=mod", "GOPROXY=https://poison.invalid",
		"GOPRIVATE=example.com", "GONOSUMDB=example.com", "GOINSECURE=example.com", "GOSUMDB=off")
	return cmd
}

func (f *trialFixture) run(refereeRef string, extra ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := f.command(ctx, refereeRef, extra...).CombinedOutput()
	return string(out), err
}

func (f *trialFixture) mustRun(refereeRef string, extra ...string) string {
	f.t.Helper()
	out, err := f.run(refereeRef, extra...)
	require.NoError(f.t, err, out)
	return out
}

func receipt(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, "TRIAL-ASSETS host=localhost"); i >= 0 {
			return strings.TrimSuffix(strings.TrimSpace(line[i:]), `"`)
		}
	}
	return ""
}

func (f *trialFixture) want(out, referee, gomod, coursier, refCommit string) {
	f.t.Helper()
	assert.Equal(f.t, "TRIAL-ASSETS host=localhost referee="+referee+" ("+refCommit[:12]+") gomodcache="+gomod+" ("+f.schemaA[:12]+
		") coursier="+coursier, strings.TrimSuffix(receipt(out), " (check: nothing changed)"), out)
}

// leftovers: nothing an interrupted or finished run made is left beside a destination or in scratch
func (f *trialFixture) leftovers() {
	f.t.Helper()
	for _, glob := range []string{f.home + "/.schema-referee.*", f.sdk + "/.*.stage-*", f.sdk + "/.*.old-*", f.sdk + "/.*.work-*",
		f.ctlTmp + "/*"} {
		m, _ := filepath.Glob(glob)
		m = slices.DeleteFunc(m, func(p string) bool { return strings.HasSuffix(p, ".lock") }) // a lock stays, empty
		assert.Empty(f.t, m, "nothing is left behind: %s", glob)
	}
	assert.NoDirExists(f.t, filepath.Join(f.realHome, ".cache"), "the login's own caches are untouched")
	assert.NoDirExists(f.t, filepath.Join(f.realHome, "Library"), "the login's own caches are untouched")
}

func (f *trialFixture) readme() string {
	b, err := os.ReadFile(filepath.Join(f.dest(), "README.md"))
	require.NoError(f.t, err)
	return string(b)
}

func TestFunctionalTrialAssetsPlay(t *testing.T) {
	t.Parallel()
	f := newTrialFixture(t)
	refB := trialCommit(t, f.referee, map[string]string{"README.md": "referee b\n"})
	jarDir := filepath.Join(f.sdk, "coursier-schema", "https", "repo1.maven.org", "maven2", "org", "scalameta", "munit_3", "1.2.1")
	depGo := filepath.Join(f.sdk, "gomodcache-schema", "example.com", "dep@v1.0.0", "dep.go")

	// --check on a bare bench: all three named, nothing written
	out := f.mustRun(f.refA, "--check")
	f.want(out, "would-install", "would-install", "would-install", f.refA)
	entries, _ := os.ReadDir(f.home)
	assert.Empty(t, entries, "--check writes nothing in the home")
	assert.NoDirExists(t, filepath.Join(f.sdk, "gomodcache-schema"))
	f.leftovers()

	// a run: all three made, the Go cache from the proxy and checked against go.sum, though the login's GOFLAGS,
	// GOPROXY, GOSUMDB and GOPRIVATE say otherwise
	out = f.mustRun(f.refA)
	f.want(out, "installed", "installed", "installed", f.refA)
	assert.Contains(t, f.readme(), "referee a")
	st, err := os.Stat(f.dest())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), st.Mode().Perm(), "the tree is the login's alone")
	for _, cache := range []string{"gomodcache-schema", "coursier-schema"} {
		st, err := os.Stat(filepath.Join(f.sdk, cache))
		require.NoError(t, err, cache)
		assert.Equal(t, os.FileMode(0o555), st.Mode().Perm(), "%s: read-only, readable by every login", cache)
	}
	assert.FileExists(t, depGo)
	for _, name := range []string{"go.mod", "go.sum"} {
		got, err := os.ReadFile(filepath.Join(f.sdk, "gomodcache-schema", ".nova-schema", name))
		require.NoError(t, err)
		assert.Equal(t, trialGit(t, f.schema, "show", f.schemaA+":"+name)+"\n", string(got), "%s as the control node had it", name)
	}
	assert.FileExists(t, filepath.Join(jarDir, "munit_3-1.2.1.jar"))
	assert.FileExists(t, filepath.Join(f.sdk, "coursier-schema", ".nova-schema", "DIGEST"))
	f.leftovers()

	// the same commits again: nothing changes
	out = f.mustRun(f.refA)
	f.want(out, "present", "present", "present", f.refA)
	assert.Contains(t, out, "changed=0")

	// a new commit under --check: named, nothing written; then a run replaces the tree
	out = f.mustRun(refB, "--check")
	f.want(out, "would-replace", "present", "present", refB)
	assert.Contains(t, out, "changed=0")
	assert.Contains(t, f.readme(), "referee a")
	out = f.mustRun(refB)
	f.want(out, "installed", "present", "present", refB)
	assert.Equal(t, "referee b\n", f.readme())
	f.leftovers()

	// each changed in place: the tree edited, a module's file edited, a jar added; each is named and made again
	require.NoError(t, os.WriteFile(filepath.Join(f.dest(), "README.md"), []byte("edited\n"), 0o644))
	require.NoError(t, os.Chmod(filepath.Dir(depGo), 0o755))
	require.NoError(t, os.Chmod(depGo, 0o644))
	require.NoError(t, os.WriteFile(depGo, []byte("package dep\n"), 0o644))
	require.NoError(t, os.Chmod(jarDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(jarDir, "extra.jar"), []byte("x"), 0o644))
	out = f.mustRun(refB, "--check")
	assert.Contains(t, out, "TRIAL-ASSETS BROKEN host=localhost gomodcache")
	f.want(out, "would-replace", "would-repair", "would-replace", refB)
	out = f.mustRun(refB)
	f.want(out, "installed", "installed", "installed", refB)
	assert.Equal(t, "referee b\n", f.readme())
	assert.NoFileExists(t, filepath.Join(jarDir, "extra.jar"))
	out = f.mustRun(refB)
	f.want(out, "present", "present", "present", refB)

	// what an interrupted run left beside a destination (read-only too) is swept by the next run; --check only names it
	makeTree(t, f.home, []string{".schema-referee.stage-zz/d"}, []string{".schema-referee.stage-zz/d/f"}, nil)
	makeTree(t, f.sdk, []string{".coursier-schema.old-zz/d"}, nil, nil)
	require.NoError(t, exec.Command("chmod", "-R", "a-w", f.home+"/.schema-referee.stage-zz", f.sdk+"/.coursier-schema.old-zz").Run())
	out = f.mustRun(refB, "--check")
	assert.Contains(t, out, f.sdk+"/.coursier-schema.old-zz", "--check names it")
	assert.DirExists(t, f.sdk+"/.coursier-schema.old-zz", "and leaves it")
	out = f.mustRun(refB)
	f.want(out, "present", "present", "present", refB)
	f.leftovers()

	// a branch name is no commit, a commit that is not there stops the run on the control node
	out, err = f.run("main", "--check")
	assert.Error(t, err)
	assert.Contains(t, out, "TRIAL-ASSETS STOP: name each commit")
	out, err = f.run(strings.Repeat("0", 40), "--check")
	assert.Error(t, err)
	assert.Contains(t, out, "TRIAL-ASSETS FETCH-FAILED")
	f.leftovers()
}

// The coursier cache alone needs no commit, holds exactly its lock's artifacts and names the lock in its PIN; a cache
// made for another lock is replaced, and what the online run fetched that is not the lock's stops the build with the
// old cache in place.
func TestFunctionalTrialAssetsCoursierAloneByItsLock(t *testing.T) {
	t.Parallel()
	f := newTrialFixture(t)
	cache := filepath.Join(f.sdk, "coursier-schema")
	pin := func() string {
		b, err := os.ReadFile(filepath.Join(cache, ".nova-schema", "PIN"))
		require.NoError(t, err)
		return string(b)
	}
	lockSHA := func() string {
		b, err := os.ReadFile(f.lock)
		require.NoError(t, err)
		return sha256Hex(string(b))
	}

	out := f.mustRun("", "-e", "nova_trial_parts=coursier", "--check")
	assert.Equal(t, "TRIAL-ASSETS host=localhost coursier=would-install (check: nothing changed)", receipt(out), out)
	assert.NoDirExists(t, cache)
	out = f.mustRun("", "-e", "nova_trial_parts=coursier")
	assert.Equal(t, "TRIAL-ASSETS host=localhost coursier=installed", receipt(out), out)
	assert.Contains(t, pin(), " lock="+lockSHA()+"\n")
	assert.NoDirExists(t, f.dest(), "the referee is not made")
	assert.NoDirExists(t, filepath.Join(f.sdk, "gomodcache-schema"), "nor the Go module cache")
	out = f.mustRun("", "-e", "nova_trial_parts=coursier")
	assert.Equal(t, "TRIAL-ASSETS host=localhost coursier=present", receipt(out), out)
	assert.Contains(t, out, "changed=0")
	f.leftovers()

	// another lock: named under --check, then the build stops on what the online run fetched, the old cache kept
	before := pin()
	require.NoError(t, os.WriteFile(f.lock, []byte(sha256Hex("another jar\n")+"  org/scalameta/munit_3/1.2.1/munit_3-1.2.1.jar\n"), 0o644))
	out = f.mustRun("", "-e", "nova_trial_parts=coursier", "--check")
	assert.Contains(t, out, "TRIAL-ASSETS REPLACE host=localhost coursier: made for another pin or lock")
	assert.Equal(t, "TRIAL-ASSETS host=localhost coursier=would-replace (check: nothing changed)", receipt(out), out)
	out, err := f.run("", "-e", "nova_trial_parts=coursier")
	require.Error(t, err, out)
	assert.Contains(t, out, "TRIAL-ASSETS coursier: what the online run fetched is not the lock's "+
		"(org/scalameta/munit_3/1.2.1/munit_3-1.2.1.jar does not match its pinned SHA-256); the cache is left as it was")
	assert.Equal(t, before, pin())
	f.leftovers()

	// a part the role does not make is refused before anything runs
	out, err = f.run("", "-e", "nova_trial_parts=coursier,referees", "--check")
	require.Error(t, err, out)
	assert.Contains(t, out, "TRIAL-ASSETS STOP: nova_trial_parts is 'coursier,referees'")
}

// The referee's place and the archive's tree are refused before anything is written.
func TestFunctionalTrialAssetsRefusals(t *testing.T) {
	t.Parallel()
	f := newTrialFixture(t)
	me, err := user.Current()
	require.NoError(t, err)
	for _, c := range []struct {
		name  string
		setup func()
		extra []string
		want  string
	}{
		{"a link", func() { require.NoError(t, os.Symlink(f.sdk, f.dest())) }, nil, "is a link"},
		{"under /opt", nil, []string{"-e", "nova_trial_referee_dir=/opt/nova/schema-referee"}, "its directory /opt/nova is not the login's home"},
		{"another owner", func() { require.NoError(t, os.Mkdir(f.dest(), 0o700)) }, []string{"-e", "nova_trial_login=not-" + me.Username},
			"is owned by " + me.Username + ", not the login not-" + me.Username},
		{"in the SDK", nil, []string{"-e", "nova_trial_home=" + f.sdk}, "it is in the SDK"},
	} {
		_ = os.Remove(f.dest())
		if c.setup != nil {
			c.setup()
		}
		out, err := f.run(f.refA, c.extra...)
		assert.Error(t, err, c.name)
		assert.Contains(t, out, "TRIAL-ASSETS STOP host=localhost", c.name)
		assert.Contains(t, out, c.want, c.name)
		assert.NoDirExists(t, filepath.Join(f.sdk, "gomodcache-schema"), "%s: refused before anything is written", c.name)
		f.leftovers()
	}
	_ = os.Remove(f.dest())

	// an archive that would not be the commit's tree, or a name with a newline
	ignore := trialCommit(t, f.referee, map[string]string{"sub/.gitattributes": "secret export-ignore\n"})
	out, err := f.run(ignore, "--check")
	assert.Error(t, err)
	assert.Contains(t, out, "sub/.gitattributes with export-ignore or export-subst")
	trialGit(t, f.referee, "rm", "-q", "sub/.gitattributes")
	trialGit(t, f.referee, "commit", "-q", "-m", "c")
	newline := trialCommit(t, f.referee, map[string]string{"a\nb": "x\n"})
	out, err = f.run(newline, "--check")
	assert.Error(t, err)
	assert.Contains(t, out, "has a file name with a newline")
	f.leftovers()
}

// needPosix skips a test that runs the play through nova-fleet where ansible.posix is not visible: nova-fleet refuses
// to run without it (as CI installs it, ANSIBLE_COLLECTIONS_PATH names where)
func needPosix(t *testing.T) {
	t.Helper()
	out, err := exec.Command("ansible-galaxy", "collection", "list", "ansible.posix").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ansible.posix") {
		t.Skip("the ansible.posix collection is not visible here (ansible-galaxy collection list ansible.posix)")
	}
}

// fleetRun is the play run through a nova-fleet binary, in a process group of its own, its output in a file (not a
// pipe: a command an interrupted run started can outlive it).
type fleetRun struct {
	cmd  *exec.Cmd
	done chan error
	log  string
}

// startFleet runs it with env added
func (f *trialFixture) startFleet(t *testing.T, refereeRef string, env ...string) *fleetRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	cmd := f.commandOf(ctx, buildFleet(t), []string{"trial-assets", "--inventory", f.inv, "--"}, refereeRef)
	cmd.Env = append(cmd.Env, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	r := &fleetRun{cmd: cmd, done: make(chan error, 1), log: filepath.Join(f.tmp, fmt.Sprintf("run-%d.log", time.Now().UnixNano()))}
	logf, err := os.Create(r.log)
	require.NoError(t, err)
	t.Cleanup(func() { _ = logf.Close() })
	cmd.Stdout, cmd.Stderr = logf, logf
	require.NoError(t, cmd.Start())
	go func() { r.done <- cmd.Wait() }()
	return r
}

func (r *fleetRun) output() string { b, _ := os.ReadFile(r.log); return string(b) }

// until polls cond every few milliseconds; it fails at once when the run has ended first
func (r *fleetRun) until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for !cond() {
		select {
		case err := <-r.done:
			r.done <- err
			t.Fatalf("the run ended (%v) before %s:\n%s", err, what, r.output())
		default:
		}
		require.True(t, time.Now().Before(deadline), "%s never came:\n%s", what, r.output())
		time.Sleep(2 * time.Millisecond)
	}
}

func (r *fleetRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(3 * time.Minute):
		t.Fatalf("the run did not end:\n%s", r.output())
		return nil
	}
}

// refereeHolders is every file under the fixture holding referee bytes, but the repositories they came from, the tree
// itself and the paths allow matches
func (f *trialFixture) refereeHolders(t *testing.T, allow ...string) []string {
	t.Helper()
	var holders []string
	require.NoError(t, filepath.WalkDir(f.tmp, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == f.repos || p == f.dest() {
			return filepath.SkipDir
		}
		for _, a := range allow {
			if ok, _ := filepath.Match(a, p); ok {
				return filepath.SkipDir
			}
		}
		if d.Type().IsRegular() {
			if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(refereeMarker)) {
				holders = append(holders, p)
			}
		}
		return nil
	}))
	return holders
}

// An interrupt (SIGINT to the run, as Ctrl-C sends it) while the coursier cache is being made leaves no referee
// bytes anywhere but the tree itself, and nothing of the control node's; the next run sweeps what was left beside the
// destinations and finishes.
func TestFunctionalTrialAssetsInterruptLeavesNoRefereeBytes(t *testing.T) {
	t.Parallel()
	f := newTrialFixture(t)
	needPosix(t)
	require.NoError(t, os.WriteFile(f.hang, nil, 0o644))
	r := f.startFleet(t, f.refA)
	r.until(t, "the coursier build started", func() bool { _, err := os.Stat(f.started); return err == nil })
	require.NoError(t, syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT))
	assert.Error(t, r.wait(t), "the run was interrupted")

	assert.Empty(t, f.refereeHolders(t), "no referee bytes outside the tree after an interrupt:\n%s", r.output())
	assert.Contains(t, f.readme(), refereeMarker, "the tree was in place before the interrupt")
	m, _ := filepath.Glob(f.ctlTmp + "/nova-fleet-*")
	assert.Empty(t, m, "nova-fleet's directory, and the control node's scratch in it, are gone")
	m, _ = filepath.Glob(f.home + "/.schema-referee.work-*")
	assert.Len(t, m, 1, "the bench's scratch is left beside the referee, for the next run to sweep")

	// the command the interrupt left running goes on once let go, under the cache's lock; the next run waits for it,
	// sweeps the rest and finds all three in place (the coursier cache made by either)
	require.NoError(t, os.Remove(f.hang))
	f.unheld(t)
	res := f.mustRun(f.refA)
	got := receipt(res)
	assert.Contains(t, got, "referee=present ("+f.refA[:12]+") gomodcache=present ("+f.schemaA[:12]+") coursier=", res)
	assert.Regexp(t, `coursier=(present|installed)$`, got)
	f.swept(t)
}

// unheld ends an interrupted run's holder, as nova_trial_work_hold running out would, and waits until it has let its
// work directory go
func (f *trialFixture) unheld(t *testing.T) {
	t.Helper()
	m, _ := filepath.Glob(f.home + "/.schema-referee.work-*")
	for _, w := range m {
		_ = exec.Command("pkill", "-f", "tree.py hold "+w+"/.held").Run()
	}
	deadline := time.Now().Add(time.Minute)
	for {
		out, _ := treePy(t, "sweep", "--dry", f.dest())
		if !strings.Contains(out, "held ") {
			return
		}
		require.True(t, time.Now().Before(deadline), "the work directory is still held: %s", out)
		time.Sleep(200 * time.Millisecond)
	}
}

// swept: nothing left beside a destination, and in temp only ansible's own module payloads (ansible_*), which an
// interrupted ansible leaves and which hold no referee bytes
func (f *trialFixture) swept(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for _, glob := range []string{f.home + "/.schema-referee.work-*", f.sdk + "/.*.stage-*", f.sdk + "/.*.old-*"} {
		m, _ := filepath.Glob(glob)
		assert.Empty(t, m, "swept: %s", glob)
	}
	for { // a command the interrupt left running cleans its own scratch when it ends
		m, _ := filepath.Glob(f.ctlTmp + "/*")
		m = slices.DeleteFunc(m, func(p string) bool { return strings.HasPrefix(filepath.Base(p), "ansible_") })
		if len(m) == 0 || time.Now().After(deadline) {
			assert.Empty(t, m, "nothing else is left in temp")
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	assert.Empty(t, f.refereeHolders(t), "no referee bytes outside the tree")
}

// An interrupt inside each window that holds referee bytes outside the tree: the control node's fetch (the repositories,
// the unpacked tree and the archive), and referee.sh once it has unpacked (the archive and the stage) and once it has
// taken the digest (the stage). Each shell's own trap removes them: nothing of the referee is left anywhere.
func TestFunctionalTrialAssetsInterruptWindows(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"fetch", "extract", "digest"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			f := newTrialFixture(t)
			needPosix(t)
			r := f.startFleet(t, f.refA, "TRIAL_ASSETS_TEST_PAUSE="+point)
			var pid int
			r.until(t, "the "+point+" window", func() bool {
				b, err := os.ReadFile(f.paused)
				if err == nil && strings.HasSuffix(string(b), "\n") {
					_, err = fmt.Sscan(string(b), &pid)
					return err == nil && pid > 0
				}
				return false
			})
			if point != "fetch" {
				assert.NotEmpty(t, f.refereeHolders(t), "the window holds referee bytes")
			}
			require.NoError(t, syscall.Kill(pid, syscall.SIGINT))
			assert.Error(t, r.wait(t), "the interrupted step fails the run")
			assert.Empty(t, f.refereeHolders(t), "no referee bytes anywhere after an interrupt at %s:\n%s", point, r.output())
			assert.NoDirExists(t, f.dest())
			m, _ := filepath.Glob(f.home + "/.schema-referee.*")
			m = slices.DeleteFunc(m, func(p string) bool { return strings.HasSuffix(p, ".lock") })
			assert.Empty(t, m, "the failed run removed its scratch itself")
		})
	}
}

// An interrupt while ansible copies the archive out: ansible stages the copy in the remote temp first, and an interrupt
// leaves it there. The copy task's remote temp is the run's work directory, so the archive's bytes are there and in no
// ~/.ansible/tmp, and the next run sweeps them.
func TestFunctionalTrialAssetsInterruptedCopy(t *testing.T) {
	t.Parallel()
	f := newTrialFixture(t)
	needPosix(t)
	// an archive big enough that the copy takes a while: random bytes, after the marker, that neither git nor tar shrink
	big := make([]byte, 192<<20)
	_, _ = cryptorand.Read(big)
	ref := trialCommit(t, f.referee, map[string]string{"big.bin": refereeMarker + string(big)})
	r := f.startFleet(t, ref)
	// wherever ansible stages it: the copy task's remote temp, or ~/.ansible/tmp (ANSIBLE_REMOTE_TMP) if that were it
	r.until(t, "ansible's staged copy of the archive", func() bool {
		for _, glob := range []string{f.home + "/.schema-referee.work-*/ansible-tmp-*/.source.tar", f.tmp + "/ansible-remote/ansible-tmp-*/.source.tar"} {
			if m, _ := filepath.Glob(glob); len(m) > 0 {
				return true
			}
		}
		return false
	})
	require.NoError(t, syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT))
	assert.Error(t, r.wait(t), "the run was interrupted")
	assert.Empty(t, f.refereeHolders(t, f.home+"/.schema-referee.work-*"),
		"no referee bytes but in the run's work directory (not ~/.ansible/tmp, not the control node's):\n%s", r.output())
	f.unheld(t)
	res := f.mustRun(ref)
	assert.Contains(t, receipt(res), "referee=installed ("+ref[:12]+")", res)
	f.swept(t)
}

// env.sh names each kept cache where its directory is, and leaves GOMODCACHE and COURSIER_CACHE as they were.
func TestFunctionalSDKEnvNamesTheTrialCaches(t *testing.T) {
	t.Parallel()
	needTools(t, "ansible-playbook")
	sdk := t.TempDir()
	renderSDKEnv(t, "linux", sdk)
	show := `GOMODCACHE=/mine; COURSIER_CACHE=/mine-too; export GOMODCACHE COURSIER_CACHE; . "$1";
printf '%s|%s|%s|%s' "${GOMODCACHE_SCHEMA:-unset}" "${COURSIER_CACHE_SCHEMA:-unset}" "$GOMODCACHE" "$COURSIER_CACHE"`
	source := func() string {
		out, err := exec.Command("/bin/sh", "-c", show, "sh", filepath.Join(sdk, "env.sh")).CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	assert.Equal(t, "unset|unset|/mine|/mine-too", source(), "no cache yet: neither is named")
	require.NoError(t, os.Mkdir(filepath.Join(sdk, "gomodcache-schema"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(sdk, "coursier-schema"), 0o755))
	assert.Equal(t, sdk+"/gomodcache-schema|"+sdk+"/coursier-schema|/mine|/mine-too", source())
}

// A hangup reaches the play as an interrupt does (and nova-fleet then removes its directory): runCmd forwards SIGHUP.
func TestHangupForwarded(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	go func() {
		for {
			if _, err := os.Stat(ready); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	code, err := runCmd("sh", []string{"-c", `trap 'exit 7' HUP; touch "$1"; while :; do sleep 0.05; done`, "sh", ready}, os.Environ())
	if err != nil || code != 7 {
		t.Errorf("hung-up child: code %d err %v, want 7 (its HUP trap)", code, err)
	}
}
