//go:build functional

package main

import (
	"archive/tar"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trial_assets_functional_test.go runs the trial-assets play (trial_assets_play_test.go is the structural half) on
// localhost as a bench, against two local repositories standing in for schema-referee and schema (file://, so no
// credential), an SDK whose go is this machine's and whose scala-cli is a stand-in that fills COURSIER_CACHE online and
// needs it offline; and files/tree.py, the unpacking and digest the control node and a bench share.

func trialGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// trialCommit writes files (a name ending in -> is a link to what follows) into the repository and commits them.
func trialCommit(t *testing.T, repo string, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		if target, ok := strings.CutPrefix(body, "->"); ok {
			_ = os.Remove(p)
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

func treePy(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("python3", append([]string{"-I", trialAssetsRole + "/files/tree.py"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestFunctionalTrialAssetsTreeDigestIsTheCommits(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed on this machine")
	}
	tmp := t.TempDir()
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
	a1, a2 := digestOf(a, filepath.Join(tmp, "a1")), digestOf(a, filepath.Join(tmp, "a2"))
	assert.Equal(t, a1, a2, "the same commit unpacks to the same digest")
	assert.NotEqual(t, a1, digestOf(b, filepath.Join(tmp, "b")), "another commit's differs")
	st, err := os.Stat(filepath.Join(tmp, "a1", "run-referee.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), st.Mode().Perm())
	target, err := os.Readlink(filepath.Join(tmp, "a1", "latest"))
	require.NoError(t, err)
	assert.Equal(t, "scala/x", target)

	// a tree changed in place, or its executable bit, is another digest
	require.NoError(t, os.WriteFile(filepath.Join(tmp, "a2", "README.md"), []byte("edited\n"), 0o644))
	d, err := treePy(t, "digest", filepath.Join(tmp, "a2"))
	require.NoError(t, err)
	assert.NotEqual(t, a1, d)
	require.NoError(t, os.Chmod(filepath.Join(tmp, "a1", "run-referee.sh"), 0o644))
	d, err = treePy(t, "digest", filepath.Join(tmp, "a1"))
	require.NoError(t, err)
	assert.NotEqual(t, a1, d)
	d, err = treePy(t, "digest", filepath.Join(tmp, "none"))
	require.NoError(t, err)
	assert.Equal(t, "missing", d)

	// an existing destination, and any member that would land outside the tree, are refused
	_, err = treePy(t, "extract", archive(a), filepath.Join(tmp, "a1"))
	assert.Error(t, err)
	for name, hdr := range map[string]tar.Header{
		"dotdot":   {Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644},
		"absolute": {Name: "/tmp/evil", Typeflag: tar.TypeReg, Mode: 0o644},
		"linkout":  {Name: "out", Typeflag: tar.TypeSymlink, Linkname: "../../etc"},
		"device":   {Name: "dev", Typeflag: tar.TypeChar},
	} {
		p := filepath.Join(tmp, name+".tar")
		f, err := os.Create(p)
		require.NoError(t, err)
		w := tar.NewWriter(f)
		require.NoError(t, w.WriteHeader(&hdr))
		require.NoError(t, w.Close())
		require.NoError(t, f.Close())
		out, err := treePy(t, "extract", p, filepath.Join(tmp, "x-"+name))
		assert.Error(t, err, name)
		assert.Contains(t, out, "TRIAL-ASSETS tree.py: ", name)
	}
}

// the scala-cli stand-in: online it puts munit in COURSIER_CACHE; offline it needs it there (and fails like coursier)
const fakeScalaCLI = `#!/bin/sh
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

func TestFunctionalTrialAssetsPlay(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"ansible-playbook", "git", "go", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed on this machine", tool)
		}
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	repos := filepath.Join(tmp, "repos")
	referee := trialRepo(t, filepath.Join(repos, "schema-referee.git"))
	refA := trialCommit(t, referee, map[string]string{"README.md": "referee a\n", "run-referee.sh": "#!/bin/sh\n", "scala/Case.scala": "object Case\n"})
	refB := trialCommit(t, referee, map[string]string{"README.md": "referee b\n"})
	schema := trialRepo(t, filepath.Join(repos, "schema.git"))
	schemaA := trialCommit(t, schema, map[string]string{"go.mod": "module example.com/schema\n\ngo 1.21\n", "go.sum": ""})

	// the SDK: this machine's go, the scala-cli stand-in, a JDK 21's release file, and env.sh naming them
	sdk := filepath.Join(tmp, "sdk")
	// the caches are read-only, as on a bench: writable again before the temporary directory goes
	t.Cleanup(func() { _ = exec.Command("chmod", "-R", "u+w", tmp).Run() })
	goBin, err := exec.LookPath("go")
	require.NoError(t, err)
	goBin, err = filepath.EvalSymlinks(goBin)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(sdk, "bin"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(sdk, "scala-cli-1.19.0"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(sdk, "jdk"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sdk, "scala-cli-1.19.0", "scala-cli"), []byte(fakeScalaCLI), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(sdk, "scala-cli-1.19.0", "scala-cli"), filepath.Join(sdk, "bin", "scala-cli")))
	require.NoError(t, os.Symlink(goBin, filepath.Join(sdk, "bin", "go")))
	require.NoError(t, os.WriteFile(filepath.Join(sdk, "jdk", "release"), []byte("JAVA_VERSION=\"21.0.12\"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sdk, "env.sh"), []byte("export JAVA_HOME="+sdk+"/jdk\nexport PATH="+sdk+"/bin:$PATH\n"), 0o644))

	home := filepath.Join(tmp, "home")
	require.NoError(t, os.MkdirAll(home, 0o755))
	ctlTmp := filepath.Join(tmp, "ctl-tmp")
	require.NoError(t, os.MkdirAll(ctlTmp, 0o755))
	inv := filepath.Join(tmp, "hosts.ini")
	require.NoError(t, os.WriteFile(inv, []byte("[bench]\nlocalhost ansible_connection=local ansible_python_interpreter=auto_silent\n"), 0o600))
	dest := filepath.Join(home, "schema-referee")

	run := func(refereeRef string, extra ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		args := append([]string{"-i", inv, filepath.Join(fleet, "trial-assets.yml"),
			"-e", "nova_schema_referee_ref=" + refereeRef, "-e", "nova_schema_ref=" + schemaA,
			"-e", "nova_trial_git_base=file://" + repos, "-e", "nova_trial_git_credential=",
			"-e", "nova_sdk_dir=" + sdk, "-e", "nova_trial_referee_dir=" + dest}, extra...)
		cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
		cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "TMPDIR="+ctlTmp, "ANSIBLE_LOCAL_TEMP="+filepath.Join(tmp, "ansible-tmp"),
			"GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	receipt := func(out string) string {
		for _, line := range strings.Split(out, "\n") {
			if i := strings.Index(line, "TRIAL-ASSETS host=localhost"); i >= 0 {
				return strings.TrimSuffix(strings.TrimSpace(line[i:]), `"`)
			}
		}
		return ""
	}
	readme := func() string {
		b, err := os.ReadFile(filepath.Join(dest, "README.md"))
		require.NoError(t, err)
		return string(b)
	}
	leftovers := func() {
		t.Helper()
		for _, glob := range []string{filepath.Join(home, ".schema-referee.*"), filepath.Join(sdk, ".stage-*"), filepath.Join(sdk, ".*.old-*"), filepath.Join(ctlTmp, "nova-fleet-trial-assets.*")} {
			m, _ := filepath.Glob(glob)
			assert.Empty(t, m, "nothing is left behind: %s", glob)
		}
	}
	short := func(c string) string { return c[:12] }

	// first run: all three made
	out, err := run(refA)
	require.NoError(t, err, out)
	assert.Equal(t, "TRIAL-ASSETS host=localhost referee=installed ("+short(refA)+") gomodcache=installed ("+short(schemaA)+") coursier=installed", receipt(out), out)
	assert.Equal(t, "referee a\n", readme())
	st, err := os.Stat(dest)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), st.Mode().Perm(), "the tree is the login's alone")
	for _, cache := range []string{"gomodcache-schema", "coursier-schema"} {
		st, err := os.Stat(filepath.Join(sdk, cache))
		require.NoError(t, err, cache)
		assert.Equal(t, os.FileMode(0o555), st.Mode().Perm(), "%s: read-only, readable by every login", cache)
	}
	commit, err := os.ReadFile(filepath.Join(sdk, "gomodcache-schema", ".nova-schema", "COMMIT"))
	require.NoError(t, err)
	assert.Equal(t, schemaA+"\n", string(commit))
	assert.FileExists(t, filepath.Join(sdk, "coursier-schema", "https", "repo1.maven.org", "maven2", "org", "scalameta", "munit_3", "1.2.1", "munit_3-1.2.1.jar"))
	leftovers()

	// the same commits again: nothing changes
	out, err = run(refA)
	require.NoError(t, err, out)
	assert.Equal(t, "TRIAL-ASSETS host=localhost referee=present ("+short(refA)+") gomodcache=present ("+short(schemaA)+") coursier=present", receipt(out), out)
	assert.Contains(t, out, "changed=0")
	leftovers()

	// a new commit under --check: named, nothing written
	out, err = run(refB, "--check")
	require.NoError(t, err, out)
	assert.Contains(t, out, "TRIAL-ASSETS WOULD-REPLACE host=localhost referee="+refB)
	assert.Contains(t, receipt(out), "referee=would-replace ("+short(refB)+")")
	assert.Contains(t, out, "changed=0")
	assert.Equal(t, "referee a\n", readme())
	leftovers()

	// a new commit: the tree is replaced whole
	out, err = run(refB)
	require.NoError(t, err, out)
	assert.Contains(t, receipt(out), "referee=installed ("+short(refB)+")", out)
	assert.Equal(t, "referee b\n", readme())
	leftovers()

	// a tree edited in place, and a cache broken: each is made again
	require.NoError(t, os.WriteFile(filepath.Join(dest, "README.md"), []byte("edited\n"), 0o644))
	jar := filepath.Join(sdk, "coursier-schema", "https", "repo1.maven.org", "maven2", "org", "scalameta", "munit_3", "1.2.1")
	require.NoError(t, os.Chmod(jar, 0o755))
	require.NoError(t, os.Remove(filepath.Join(jar, "munit_3-1.2.1.jar")))
	out, err = run(refB, "--check")
	require.NoError(t, err, out)
	assert.Contains(t, out, "TRIAL-ASSETS BROKEN host=localhost coursier")
	assert.Contains(t, receipt(out), "referee=would-replace ("+short(refB)+") gomodcache=present ("+short(schemaA)+") coursier=would-repair", out)
	out, err = run(refB)
	require.NoError(t, err, out)
	assert.Contains(t, receipt(out), "referee=installed ("+short(refB)+") gomodcache=present ("+short(schemaA)+") coursier=installed", out)
	assert.Equal(t, "referee b\n", readme())
	leftovers()

	// a branch name is no commit, and one that is not there stops the run on the control node
	out, err = run("main", "--check")
	assert.Error(t, err)
	assert.Contains(t, out, "TRIAL-ASSETS STOP: name each commit")
	out, err = run(strings.Repeat("0", 40), "--check")
	assert.Error(t, err)
	assert.Contains(t, out, "TRIAL-ASSETS FETCH-FAILED")
	leftovers()
}

// env.sh names each kept cache where its directory is, and leaves GOMODCACHE and COURSIER_CACHE as they were.
func TestFunctionalSDKEnvNamesTheTrialCaches(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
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
