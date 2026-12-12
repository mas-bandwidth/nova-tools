//go:build functional

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// guard_functional_test.go runs commit-guard on real git repositories: in-process on a range, and as the pre-push
// hook roles/push-guard installs, run through ansible-core on localhost with HOME a temp dir, against a local bare
// repository. guard_test.go and push_guard_play_test.go are the unit halves.

// gitEnv is git with nothing from this machine: no system or global config but home's, no prompt.
func gitEnv(home string) []string {
	return append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
}

func gitRun(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed on this machine; guard_test.go still runs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func gitOK(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := gitRun(t, dir, env, args...)
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(out)
}

// commitAs makes an empty commit with author and committer the given identity and the given message.
func commitAs(t *testing.T, dir string, env []string, name, mail, msg string) string {
	t.Helper()
	env = append(env, "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+mail, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+mail)
	gitOK(t, dir, env, "commit", "-q", "--allow-empty", "-m", msg)
	return gitOK(t, dir, env, "rev-parse", "HEAD")
}

const guardMarked = "fleet: add a package\n\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"

// On a real repository, a range holding a seat's AI-marked commit, the guarded person's plain commit and an AI-marked
// commit under the guarded address refuses the last alone; the range without it passes.
func TestFunctionalCommitGuardRange(t *testing.T) {
	t.Parallel()
	home, repo := t.TempDir(), t.TempDir()
	env := gitEnv(home)
	gitOK(t, repo, env, "init", "-q")
	base := commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
	commitAs(t, repo, env, "bench-1", "bench-1@example.com", guardMarked)
	plain := commitAs(t, repo, env, "Alice", "alice@example.com", "docs: a typo")
	marked := commitAs(t, repo, env, "Alice", "Alice@Example.com", guardMarked)
	rules := filepath.Join(home, "rules")
	require.NoError(t, os.WriteFile(rules, []byte(guardTestRules), 0o600))

	var out, errb bytes.Buffer
	code := commitGuard([]string{"--rules", rules, "--repo", repo, base + "..HEAD"}, strings.NewReader(""), runGit, &out, &errb)
	assert.Equal(t, 1, code)
	assert.Empty(t, out.String())
	assert.Equal(t, "nova-fleet commit-guard: commit "+marked+" (author Alice <Alice@Example.com>, committer Alice <Alice@Example.com>) "+
		`carries the AI marker "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>" under a guarded address; `+
		"amend it as the seat's own identity (git config user.email <the seat's address>), run: git rebase --exec 'git commit --amend --no-edit --reset-author' "+marked+"~1\n", errb.String())

	out.Reset()
	errb.Reset()
	code = commitGuard([]string{"--rules", rules, "--repo", repo, base + ".." + plain}, strings.NewReader(""), runGit, &out, &errb)
	assert.Equal(t, 0, code, errb.String())
	assert.Equal(t, "COMMIT-GUARD OK commits=2\n", out.String())
}

// On a real repository, the commits git log reads as another identity than their raw bytes hold are refused: one made
// under i18n.commitEncoding=IBM037 (git log's %ae comes back empty for it), one whose author line is written twice
// with the guarded address first (git log shows the last), and a seat's commit with a Co-authored-by trailer naming
// the guarded person. A range of over a thousand commits behind a 70 KB author name is read whole.
func TestFunctionalCommitGuardRawHeaders(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := gitEnv(home)
	rules := filepath.Join(home, "rules")
	require.NoError(t, os.WriteFile(rules, []byte(guardTestRules), 0o600))
	guard := func(repo, rev string) (int, string) {
		var out, errb bytes.Buffer
		code := commitGuard([]string{"--rules", rules, "--repo", repo, rev}, strings.NewReader(""), runGit, &out, &errb)
		return code, out.String() + errb.String()
	}
	fresh := func() (string, string) {
		repo := t.TempDir()
		gitOK(t, repo, env, "init", "-q", "-b", "main")
		return repo, commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
	}

	repo, base := fresh()
	ibm := commitAs(t, repo, append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=i18n.commitEncoding", "GIT_CONFIG_VALUE_0=IBM037"), "Alice", "alice@example.com", guardMarked)
	require.Contains(t, gitOK(t, repo, env, "cat-file", "commit", ibm), "\nencoding IBM037\n")
	require.NotEqual(t, "alice@example.com", gitOK(t, repo, env, "log", "-1", "--format=%ae", ibm), "this git does not re-encode %ae: the witness shows nothing")
	code, got := guard(repo, base+"..HEAD")
	assert.Equal(t, 1, code, got)
	assert.Contains(t, got, "commit "+ibm+`: encoding "IBM037", which the guard does not read`)

	repo, base = fresh()
	tree := gitOK(t, repo, env, "rev-parse", "HEAD^{tree}")
	raw := "tree " + tree + "\nparent " + base + "\nauthor Alice <alice@example.com> 1 +0000\nauthor bench-1 <bench-1@example.com> 1 +0000\n" +
		"committer bench-1 <bench-1@example.com> 1 +0000\n\n" + guardMarked + "\n"
	cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--literally", "--stdin")
	cmd.Dir, cmd.Env, cmd.Stdin = repo, env, strings.NewReader(raw)
	sha, err := cmd.Output()
	require.NoError(t, err)
	dup := strings.TrimSpace(string(sha))
	gitOK(t, repo, env, "update-ref", "refs/heads/main", dup)
	require.Equal(t, "bench-1@example.com", gitOK(t, repo, env, "log", "-1", "--format=%ae", dup), "git log shows the last author line")
	code, got = guard(repo, base+"..HEAD")
	assert.Equal(t, 1, code, got)
	assert.Contains(t, got, "commit "+dup+" has 2 author lines, want 1")

	repo, base = fresh()
	co := commitAs(t, repo, env, "bench-1", "bench-1@example.com", guardMarked+"\nCo-authored-by: Alice <alice@example.com>")
	code, got = guard(repo, base+"..HEAD")
	assert.Equal(t, 1, code, got)
	assert.Contains(t, got, "commit "+co+" (author bench-1 <bench-1@example.com>")

	repo, base = fresh()
	marked := commitAs(t, repo, env, "Alice", "alice@example.com", guardMarked)
	commitAs(t, repo, env, strings.Repeat("x", 70000), "bench-1@example.com", "padded")
	var stream strings.Builder
	for i := range 1100 {
		from := "main^0"
		if i > 0 {
			from = fmt.Sprintf(":%d", i)
		}
		fmt.Fprintf(&stream, "commit refs/heads/main\nmark :%d\ncommitter bench-1 <bench-1@example.com> %d +0000\ndata 3\nc%d\nfrom %s\n\n", i+1, i+1, i%10, from)
	}
	cmd = exec.Command("git", "fast-import", "--quiet", "--force")
	cmd.Dir, cmd.Env, cmd.Stdin = repo, env, strings.NewReader(stream.String())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	code, got = guard(repo, base+"..HEAD")
	assert.Equal(t, 1, code, got)
	assert.Contains(t, got, "nova-fleet commit-guard: commit "+marked+" (author Alice <alice@example.com>")
	assert.Equal(t, 1, strings.Count(got, "nova-fleet commit-guard: commit "), got)
}

// Every shared case (guardraw_test.go) on a real repository, its object written byte for byte: a pass passes, and a
// refusal, by the rule or a header that does not parse, is exit 1 naming the commit.
func TestFunctionalCommitGuardRawCases(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := gitEnv(home)
	rules := filepath.Join(home, "rules")
	require.NoError(t, os.WriteFile(rules, []byte(rawCaseRules), 0o600))
	for _, c := range rawCases {
		repo := t.TempDir()
		gitOK(t, repo, env, "init", "-q", "-b", "main")
		base := commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
		cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--literally", "--stdin")
		cmd.Dir, cmd.Env, cmd.Stdin = repo, env, strings.NewReader(strings.Replace(c.raw, "parent "+strings.Repeat("9", 40), "parent "+base, 1))
		out, err := cmd.Output()
		require.NoError(t, err, c.name)
		sha := strings.TrimSpace(string(out))
		gitOK(t, repo, env, "update-ref", "refs/heads/main", sha)
		var stdout, stderr bytes.Buffer
		code := commitGuard([]string{"--rules", rules, "--repo", repo, base + "..HEAD"}, strings.NewReader(""), runGit, &stdout, &stderr)
		if c.want == "pass" {
			assert.Equal(t, 0, code, c.name+": "+stderr.String())
			assert.Equal(t, "COMMIT-GUARD OK commits=1\n", stdout.String(), c.name)
		} else {
			assert.Equal(t, 1, code, c.name+": "+stdout.String())
			assert.Contains(t, stderr.String(), "nova-fleet commit-guard: commit "+sha, c.name)
		}
	}
}

var (
	fleetBuild     sync.Once
	fleetBuildPath string
	fleetBuildErr  error
)

// builtFleet is this package built once into a temp dir, as install puts nova-fleet in nova_bin_dir.
func builtFleet(t *testing.T) string {
	t.Helper()
	fleetBuild.Do(func() {
		dir, err := os.MkdirTemp("", "nova-fleet-guard-bin-")
		if err != nil {
			fleetBuildErr = err
			return
		}
		fleetBuildPath = filepath.Join(dir, "nova-fleet")
		out, err := exec.Command("go", "build", "-o", fleetBuildPath, ".").CombinedOutput()
		if err != nil {
			fleetBuildErr = &exec.Error{Name: "go build: " + string(out), Err: err}
		}
	})
	require.NoError(t, fleetBuildErr)
	return fleetBuildPath
}

const pushGuardPlay = `- hosts: localhost
  connection: local
  gather_facts: true
  gather_subset: [min]
  vars_files: ["{{ fleet }}/group_vars/all.yml"]
  vars:
    nova_push_guard_people: [alice@example.com]
    nova_push_guard_markers: ["Co-Authored-By: Claude", "Generated with [Claude Code]"]
  tasks:
    - ansible.builtin.include_role: { name: push-guard }
`

func runPushGuardPlay(t *testing.T, home, bin string, extra ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; push_guard_play_test.go still runs")
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir := t.TempDir()
	play := filepath.Join(dir, "push-guard.yml")
	require.NoError(t, os.WriteFile(play, []byte(pushGuardPlay), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	args := append([]string{"-i", "localhost,", "-e", "fleet=" + fleet, "-e", "nova_bin_dir=" + bin}, extra...)
	cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, play)...)
	cmd.Env = append(gitEnv(home), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"),
		"ANSIBLE_ROLES_PATH="+filepath.Join(fleet, "roles"), "TMPDIR="+dir)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The play hooks a login: a push sending an AI-marked commit under the guarded address is refused at the hook and
// the remote is unchanged; the person's plain commit and the seat's own AI-marked commit push; the repository's own
// pre-push and pre-commit hooks never run; a second run and --check change nothing.
func TestFunctionalPushGuardRefusesAtPush(t *testing.T) {
	t.Parallel()
	bin := filepath.Dir(builtFleet(t))
	home := t.TempDir()
	out, err := runPushGuardPlay(t, home, bin)
	require.NoError(t, err, out)
	assert.Contains(t, out, "PUSH-GUARD host=localhost login=")
	assert.Contains(t, out, "identity=unset changed")
	hooks := filepath.Join(home, ".config", "nova-fleet", "git-hooks")
	env := gitEnv(home)
	assert.Equal(t, hooks, gitOK(t, home, env, "config", "--global", "core.hooksPath"))
	rules, err := os.ReadFile(filepath.Join(home, ".config", "nova-fleet", "commit-guard"))
	require.NoError(t, err)
	assert.Contains(t, string(rules), "\nperson alice@example.com\nmarker Co-Authored-By: Claude\nmarker Generated with [Claude Code]\n")

	remote, repo := filepath.Join(t.TempDir(), "remote.git"), t.TempDir()
	assert.Empty(t, gitOK(t, home, env, "init", "-q", "--bare", remote), "the hooks print nothing while a repository is made")
	assert.Empty(t, gitOK(t, repo, env, "init", "-q", "-b", "main"), "the hooks print nothing while a repository is made")
	gitOK(t, repo, env, "remote", "add", "origin", remote)
	own := filepath.Join(repo, ".git", "hooks")
	require.NoError(t, os.WriteFile(filepath.Join(own, "pre-push"), []byte("#!/bin/sh\necho OWN-PRE-PUSH \"$1\"; cat >/dev/null\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(own, "pre-commit"), []byte("#!/bin/sh\necho OWN-PRE-COMMIT\n"), 0o755))

	commitAs(t, repo, env, "bench-1", "bench-1@example.com", guardMarked)
	commitAs(t, repo, env, "Alice", "alice@example.com", "docs: a typo")
	got := gitOK(t, repo, env, "push", "origin", "main")
	assert.NotContains(t, got, "OWN-PRE-PUSH", "the repository's own pre-push ran")
	pushed := gitOK(t, repo, env, "rev-parse", "HEAD")

	env2 := append(env, "GIT_AUTHOR_NAME=Alice", "GIT_AUTHOR_EMAIL=alice@example.com", "GIT_COMMITTER_NAME=Alice", "GIT_COMMITTER_EMAIL=alice@example.com")
	got = gitOK(t, repo, env2, "commit", "--allow-empty", "-m", guardMarked)
	assert.NotContains(t, got, "OWN-PRE-COMMIT", "the repository's own pre-commit ran")
	marked := gitOK(t, repo, env, "rev-parse", "HEAD")
	got, err = gitRun(t, repo, env, "push", "origin", "main")
	require.Error(t, err, got)
	assert.Contains(t, got, "nova-fleet commit-guard: commit "+marked+" (author Alice <alice@example.com>")
	assert.Contains(t, got, "run: git rebase --exec 'git commit --amend --no-edit --reset-author' "+marked+"~1")
	assert.NotContains(t, got, "OWN-PRE-PUSH", "the guard refused before the repository's own hook")
	assert.Equal(t, pushed, gitOK(t, remote, env, "rev-parse", "main"), "the refused push changed the remote")

	envSeat := append(env, "GIT_AUTHOR_NAME=bench-1", "GIT_AUTHOR_EMAIL=bench-1@example.com", "GIT_COMMITTER_NAME=bench-1", "GIT_COMMITTER_EMAIL=bench-1@example.com")
	gitOK(t, repo, envSeat, "commit", "-q", "--amend", "--allow-empty", "--no-edit", "--reset-author")
	gitOK(t, repo, env, "push", "origin", "main")
	assert.Equal(t, gitOK(t, repo, env, "rev-parse", "HEAD"), gitOK(t, remote, env, "rev-parse", "main"), "the amended commit pushes")

	out, err = runPushGuardPlay(t, home, bin)
	require.NoError(t, err, out)
	assert.Contains(t, out, "changed=0", "a second run changed something")
	assert.Contains(t, out, "identity=unset unchanged")
	out, err = runPushGuardPlay(t, home, bin, "--check", "--diff")
	require.NoError(t, err, out)
	assert.Contains(t, out, "changed=0")
}

// --check on a fresh login writes nothing; a login whose core.hooksPath names another directory, or whose nova-fleet
// lacks commit-guard, fails before anything is written; a skipped machine is left as it is.
func TestFunctionalPushGuardRefusals(t *testing.T) {
	t.Parallel()
	bin := filepath.Dir(builtFleet(t))
	fresh := t.TempDir()
	out, err := runPushGuardPlay(t, fresh, bin, "--check", "--diff")
	require.NoError(t, err, out)
	assert.Contains(t, out, "would-change")
	_, err = os.Stat(filepath.Join(fresh, ".config", "nova-fleet"))
	assert.True(t, os.IsNotExist(err), "--check wrote the hooks")
	_, err = os.Stat(filepath.Join(fresh, ".gitconfig"))
	assert.True(t, os.IsNotExist(err), "--check wrote ~/.gitconfig")

	taken := t.TempDir()
	gitOK(t, taken, gitEnv(taken), "config", "--global", "core.hooksPath", "/elsewhere")
	out, err = runPushGuardPlay(t, taken, bin)
	require.Error(t, err, out)
	assert.Contains(t, out, "PUSH-GUARD host=localhost HOOKS-PATH-TAKEN: core.hooksPath is /elsewhere")
	_, err = os.Stat(filepath.Join(taken, ".config", "nova-fleet"))
	assert.True(t, os.IsNotExist(err), "a refused run wrote the hooks")

	out, err = runPushGuardPlay(t, fresh, t.TempDir())
	require.Error(t, err, out)
	assert.Contains(t, out, "PUSH-GUARD host=localhost NO-VERB:")

	out, err = runPushGuardPlay(t, fresh, bin, "-e", `{"nova_push_guard_skip": ["localhost"]}`)
	require.NoError(t, err, out)
	assert.Contains(t, out, "PUSH-GUARD host=localhost SKIPPED")
	_, err = os.Stat(filepath.Join(fresh, ".config", "nova-fleet"))
	assert.True(t, os.IsNotExist(err), "a skipped machine was written")
}

// gateSHA256 is the lower-case hex sha256 of b.
func gateSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// The gates: a hook of a repository's own .git/hooks never runs, under any name, in any repository; a gate runs in the
// repository it names (whose top-level directory is reached through a link here) and refuses there, and nowhere else;
// a gate whose copy is changed after install is refused, never run; a gate whose file is not its pin fails the run
// before anything is written; a second run changes nothing, and dropping the gates removes their hooks and copies.
func TestFunctionalPushGuardGates(t *testing.T) {
	t.Parallel()
	bin := filepath.Dir(builtFleet(t))
	home, work := t.TempDir(), t.TempDir()
	env := append(gitEnv(home), "GIT_AUTHOR_NAME=bench-1", "GIT_AUTHOR_EMAIL=bench-1@example.com",
		"GIT_COMMITTER_NAME=bench-1", "GIT_COMMITTER_EMAIL=bench-1@example.com")
	markers := filepath.Join(work, "markers")
	require.NoError(t, os.Mkdir(markers, 0o755))
	gated, other := filepath.Join(work, "gated"), filepath.Join(work, "other")
	for _, repo := range []string{gated, other} {
		gitOK(t, work, env, "init", "-q", "-b", "main", repo)
		for _, name := range []string{"applypatch-msg", "pre-applypatch", "post-applypatch", "pre-commit", "pre-merge-commit",
			"prepare-commit-msg", "commit-msg", "post-commit", "pre-rebase", "post-checkout", "post-merge", "pre-push",
			"post-rewrite", "pre-auto-gc", "reference-transaction", "post-index-change"} {
			hook := "#!/bin/sh\ntouch '" + filepath.Join(markers, filepath.Base(repo)+"-"+name) + "'\nexit 0\n"
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "hooks", name), []byte(hook), 0o755))
		}
	}
	link := filepath.Join(work, "gated-link")
	require.NoError(t, os.Symlink(gated, link))

	preCommit := []byte("#!/bin/sh\nif git diff --cached --name-only | grep -q '\\.py$'; then echo GATE-REFUSED >&2; exit 1; fi\necho GATE-PRE-COMMIT\n")
	commitMsg := []byte("#!/bin/sh\necho GATE-COMMIT-MSG \"$1\"\n")
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "pre-commit"), preCommit, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "commit-msg"), commitMsg, 0o644))
	gates := func(sum string) string {
		return fmt.Sprintf(`{"nova_push_guard_gates": [{"hook": "pre-commit", "root": %q, "src": %q, "sha256": %q}, `+
			`{"hook": "commit-msg", "root": %q, "src": %q, "sha256": %q}]}`,
			link, filepath.Join(src, "pre-commit"), sum, link, filepath.Join(src, "commit-msg"), gateSHA256(commitMsg))
	}

	// A file that is not its pin: refused before anything is written.
	out, err := runPushGuardPlay(t, home, bin, "-e", gates(strings.Repeat("0", 64)))
	require.Error(t, err, out)
	assert.Contains(t, out, "GATE-PIN: "+filepath.Join(src, "pre-commit")+" has sha256 "+gateSHA256(preCommit))
	_, err = os.Stat(filepath.Join(home, ".config", "nova-fleet"))
	assert.True(t, os.IsNotExist(err), "a refused run wrote the hooks")

	out, err = runPushGuardPlay(t, home, bin, "-e", gates(gateSHA256(preCommit)))
	require.NoError(t, err, out)
	hooks := filepath.Join(home, ".config", "nova-fleet", "git-hooks")
	names := func() []string {
		entries, err := os.ReadDir(hooks)
		require.NoError(t, err)
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		return got
	}
	assert.Equal(t, []string{"commit-msg", "gates", "gates.tsv", "pre-commit", "pre-push"}, names())
	info, err := os.Stat(filepath.Join(hooks, "gates", gateSHA256(preCommit)))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o555), info.Mode().Perm())

	commit := func(repo, file, msg string) (string, error) {
		require.NoError(t, os.WriteFile(filepath.Join(repo, file), []byte(file+"\n"), 0o644))
		gitOK(t, repo, env, "add", file)
		return gitRun(t, repo, env, "commit", "-m", msg)
	}
	got, err := commit(gated, "notes.md", "notes")
	require.NoError(t, err, got)
	assert.Contains(t, got, "GATE-PRE-COMMIT", "the gate ran in its repository")
	assert.Contains(t, got, "GATE-COMMIT-MSG", "the commit-msg gate ran in its repository")
	got, err = commit(gated, "tool.py", "a tool")
	require.Error(t, err, got)
	assert.Contains(t, got, "GATE-REFUSED", "the gate refused in its repository")
	gitOK(t, gated, env, "reset", "-q", "HEAD", "--", "tool.py")
	got, err = commit(other, "tool.py", "a tool")
	require.NoError(t, err, got)
	assert.NotContains(t, got, "GATE-", "a gate ran in a repository it does not name")
	gitOK(t, other, env, "checkout", "-q", "-b", "side")
	gitOK(t, other, env, "checkout", "-q", "main")
	gitOK(t, other, env, "commit", "-q", "--amend", "--no-edit")

	ran, err := os.ReadDir(markers)
	require.NoError(t, err)
	assert.Empty(t, ran, "a hook of a repository's own ran")

	// A copy changed after install: refused, not run.
	copyPath := filepath.Join(hooks, "gates", gateSHA256(preCommit))
	require.NoError(t, os.Chmod(copyPath, 0o755))
	require.NoError(t, os.WriteFile(copyPath, []byte("#!/bin/sh\necho TAMPERED\n"), 0o755))
	got, err = commit(gated, "more.md", "more")
	require.Error(t, err, got)
	assert.Contains(t, got, "is not the pinned one (sha256 "+gateSHA256(preCommit))
	assert.NotContains(t, got, "TAMPERED")
	require.NoError(t, os.Remove(copyPath))
	got, err = gitRun(t, gated, env, "commit", "-m", "more")
	require.Error(t, err, got)
	assert.Contains(t, got, "its copy missing): refused")

	// The run puts the copy back; a second run changes nothing; no gates removes the gate hooks and copies.
	out, err = runPushGuardPlay(t, home, bin, "-e", gates(gateSHA256(preCommit)))
	require.NoError(t, err, out)
	out, err = runPushGuardPlay(t, home, bin, "-e", gates(gateSHA256(preCommit)))
	require.NoError(t, err, out)
	assert.Contains(t, out, "changed=0", "a second run changed something")
	out, err = runPushGuardPlay(t, home, bin)
	require.NoError(t, err, out)
	assert.Equal(t, []string{"gates", "gates.tsv", "pre-push"}, names())
	left, err := os.ReadDir(filepath.Join(hooks, "gates"))
	require.NoError(t, err)
	assert.Empty(t, left, "a copy no gate names was left")
}
