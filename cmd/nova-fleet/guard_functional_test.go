//go:build functional

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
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

// Every shared case (guardraw_test.go) on a real repository, under its rules, its object written byte for byte: a pass passes, and a
// refusal, by the rule or a header that does not parse, is exit 1 naming the commit.
func TestFunctionalCommitGuardRawCases(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := gitEnv(home)
	for i, c := range rawCases {
		rules := filepath.Join(home, fmt.Sprint("rules", i))
		require.NoError(t, os.WriteFile(rules, []byte(rawCaseRulesOf(c.rules)), 0o600))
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
    nova_push_guard_root: "{{ push_guard_root | default(false) }}"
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
// pre-push and pre-commit hooks still run; a second run and --check change nothing.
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
	assert.Contains(t, string(rules), "\nperson alice@example.com\nmarker Co-Authored-By: Claude\nmarker Generated with [Claude Code]\ntrailer By\ntrailer Model\ntrailer Harness\n")
	assert.NotContains(t, string(rules), "ai-only", "marked is the default mode")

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
	assert.Contains(t, got, "OWN-PRE-PUSH origin", "the repository's own pre-push still runs")
	pushed := gitOK(t, repo, env, "rev-parse", "HEAD")

	env2 := append(env, "GIT_AUTHOR_NAME=Alice", "GIT_AUTHOR_EMAIL=alice@example.com", "GIT_COMMITTER_NAME=Alice", "GIT_COMMITTER_EMAIL=alice@example.com")
	got = gitOK(t, repo, env2, "commit", "--allow-empty", "-m", guardMarked)
	assert.Contains(t, got, "OWN-PRE-COMMIT", "the repository's own pre-commit still runs")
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

// On a real repository, marked commits that add, change or remove a .mailmap, at any depth and in any case, or merge
// one in, are refused, each naming the mailmap rule; the same commits unmarked pass.
func TestFunctionalCommitGuardMailmap(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{true, false} {
		home, repo := t.TempDir(), t.TempDir()
		env := append(gitEnv(home), "GIT_AUTHOR_NAME=bench-1", "GIT_AUTHOR_EMAIL=bench-1@example.com", "GIT_COMMITTER_NAME=bench-1", "GIT_COMMITTER_EMAIL=bench-1@example.com")
		msg := "people"
		if marked {
			msg = guardMarked
		}
		gitOK(t, repo, env, "init", "-q", "-b", "main")
		base := commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
		write := func(path, text string) string {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(repo, path)), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(repo, path), []byte(text), 0o644))
			gitOK(t, repo, env, "add", "-A")
			gitOK(t, repo, env, "commit", "-q", "-m", msg)
			return gitOK(t, repo, env, "rev-parse", "HEAD")
		}
		want := []string{
			write(".mailmap", "Alice <alice@example.com> <bench-1@example.com>\n"),
			write(".mailmap", "Alice <alice@example.com> <bench-2@example.com>\n"),
			write("docs/.MailMap", "x\n"),
		}
		require.NoError(t, os.Remove(filepath.Join(repo, ".mailmap")))
		want = append(want, write("unrelated", "y\n"))
		gitOK(t, repo, env, "checkout", "-q", "-b", "side", base)
		want = append(want, write(".mailmap", "z\n"))
		gitOK(t, repo, env, "checkout", "-q", "main")
		gitOK(t, repo, env, "merge", "-q", "--no-ff", "-m", msg, "side")
		want = append(want, gitOK(t, repo, env, "rev-parse", "HEAD"))
		rules := filepath.Join(home, "rules")
		require.NoError(t, os.WriteFile(rules, []byte(guardTestRules), 0o600))
		var out, errb bytes.Buffer
		code := commitGuard([]string{"--rules", rules, "--repo", repo, base + "..main"}, strings.NewReader(""), runGit, &out, &errb)
		if !marked {
			assert.Equal(t, 0, code, errb.String())
			assert.Equal(t, "COMMIT-GUARD OK commits=6\n", out.String())
			continue
		}
		assert.Equal(t, 1, code)
		assert.Equal(t, 6, strings.Count(errb.String(), "(mailmap rule)"), errb.String())
		for _, sha := range want {
			assert.Contains(t, errb.String(), "nova-fleet commit-guard: commit "+sha+" ", sha)
		}
	}
}

// The seat mode through the play and the hook: the rules name the login's own user.email as the seat, its commit
// pushes, and the guarded person's plain commit and another seat's are each refused at the push naming the seat rule.
// The play refuses, before it writes, an unknown mode, a seat mode with no address, and a seat that is guarded.
func TestFunctionalPushGuardSeatMode(t *testing.T) {
	t.Parallel()
	bin := filepath.Dir(builtFleet(t))
	for name, c := range map[string]struct{ identity, extra string }{
		"unknown mode":   {"bench-1@example.com", `{"nova_push_guard_mode": "strict"}`},
		"no seat":        {"", `{"nova_push_guard_mode": "seat"}`},
		"guarded seat":   {"Alice@example.com", `{"nova_push_guard_mode": "seat"}`},
		"a key of words": {"bench-1@example.com", `{"nova_push_guard_marker_keys": ["Made by"]}`},
	} {
		home := t.TempDir()
		if c.identity != "" {
			gitOK(t, home, gitEnv(home), "config", "--global", "user.email", c.identity)
		}
		out, err := runPushGuardPlay(t, home, bin, "-e", c.extra)
		require.Error(t, err, name+": "+out)
		assert.Contains(t, out, "PUSH-GUARD host=localhost MODE:", name)
		_, err = os.Stat(filepath.Join(home, ".config", "nova-fleet"))
		assert.True(t, os.IsNotExist(err), name+": a refused run wrote the hooks")
	}

	home := t.TempDir()
	env := gitEnv(home)
	gitOK(t, home, env, "config", "--global", "user.email", "bench-1@example.com")
	out, err := runPushGuardPlay(t, home, bin, "-e", `{"nova_push_guard_mode": "seat"}`)
	require.NoError(t, err, out)
	rules, err := os.ReadFile(filepath.Join(home, ".config", "nova-fleet", "commit-guard"))
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(string(rules), "trailer Harness\nseat bench-1@example.com\n"), string(rules))

	remote, repo := filepath.Join(t.TempDir(), "remote.git"), t.TempDir()
	gitOK(t, home, env, "init", "-q", "--bare", remote)
	gitOK(t, repo, env, "init", "-q", "-b", "main")
	gitOK(t, repo, env, "remote", "add", "origin", remote)
	commitAs(t, repo, env, "bench-1", "bench-1@example.com", "the seat's own, unmarked")
	gitOK(t, repo, env, "push", "origin", "main")
	for _, who := range []string{"alice@example.com", "bench-2@example.com"} {
		sha := commitAs(t, repo, env, "Someone", who, "docs: a typo")
		got, err := gitRun(t, repo, env, "push", "origin", "main")
		require.Error(t, err, got)
		assert.Contains(t, got, "nova-fleet commit-guard: commit "+sha+" ", who)
		assert.Contains(t, got, "<"+who+"> is not a seat line of the rules (seat rule)", who)
		gitOK(t, repo, env, "reset", "-q", "--hard", "HEAD~1")
	}
}

// On a real repository, a marked commit that changes only what a .mailmap symlink points at is refused, as is one
// on a tree whose .mailmap is a submodule or a directory, each naming the mailmap-kind rule; with a regular .mailmap
// it passes, and unmarked each passes. The .mailmap is put there by an unmarked commit outside the range.
func TestFunctionalCommitGuardMailmapKinds(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"symlink", "submodule", "directory", "regular"} {
		for _, marked := range []bool{true, false} {
			home, repo := t.TempDir(), t.TempDir()
			env := append(gitEnv(home), "GIT_AUTHOR_NAME=bench-1", "GIT_AUTHOR_EMAIL=bench-1@example.com", "GIT_COMMITTER_NAME=bench-1", "GIT_COMMITTER_EMAIL=bench-1@example.com")
			gitOK(t, repo, env, "init", "-q", "-b", "main")
			base := commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
			require.NoError(t, os.WriteFile(filepath.Join(repo, "people"), []byte("Alice <alice@example.com> <bench-1@example.com>\n"), 0o644))
			switch kind {
			case "symlink":
				require.NoError(t, os.Symlink("people", filepath.Join(repo, ".mailmap")))
			case "directory":
				require.NoError(t, os.MkdirAll(filepath.Join(repo, "e", ".MailMap"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(repo, "e", ".MailMap", "x"), []byte("x\n"), 0o644))
			case "regular":
				require.NoError(t, os.WriteFile(filepath.Join(repo, ".mailmap"), []byte("x\n"), 0o644))
			}
			gitOK(t, repo, env, "add", "-A")
			if kind == "submodule" { // a gitlink has no worktree path, so it goes in after add -A
				gitOK(t, repo, env, "update-index", "--add", "--cacheinfo", "160000,"+base+",d/.MAILMAP")
			}
			gitOK(t, repo, env, "commit", "-q", "-m", "people")
			setup := gitOK(t, repo, env, "rev-parse", "HEAD")
			require.NoError(t, os.WriteFile(filepath.Join(repo, "people"), []byte("Alice <alice@example.com> <bench-2@example.com>\n"), 0o644))
			gitOK(t, repo, env, "add", "people")
			msg := "people"
			if marked {
				msg = guardMarked
			}
			gitOK(t, repo, env, "commit", "-q", "-m", msg)
			sha := gitOK(t, repo, env, "rev-parse", "HEAD")
			rules := filepath.Join(home, "rules")
			require.NoError(t, os.WriteFile(rules, []byte(guardTestRules), 0o600))
			var out, errb bytes.Buffer
			code := commitGuard([]string{"--rules", rules, "--repo", repo, setup + "..main"}, strings.NewReader(""), runGit, &out, &errb)
			name := fmt.Sprintf("%s, marked %v", kind, marked)
			if !marked || kind == "regular" {
				assert.Equal(t, 0, code, name+": "+errb.String())
				continue
			}
			assert.Equal(t, 1, code, name)
			assert.Contains(t, errb.String(), "nova-fleet commit-guard: commit "+sha+" ", name)
			assert.Contains(t, errb.String(), "its tree holds a .mailmap that is not a regular file (a symlink, submodule or directory), whose target can change the mailmap unseen (mailmap-kind rule)", name)
		}
	}
}

// prePushGuard runs commit-guard --pre-push in repo as the hook would for a push of ref's local sha to url, the
// remote's ref at old (empty for a new ref): exit code and stderr.
func prePushGuard(t *testing.T, repo, rules, url, ref, local, old string) (int, string) {
	t.Helper()
	if old == "" {
		old = zeroSHA
	}
	var out, errb bytes.Buffer
	code := commitGuard([]string{"--rules", rules, "--repo", repo, "--pre-push", "origin", url}, strings.NewReader(ref+" "+local+" "+ref+" "+old+"\n"), runGit, &out, &errb)
	return code, errb.String()
}

// Reversed witnesses: a commit the guard refuses was let through when a ref under the login's own refs/remotes
// reached it, written with git update-ref or fetched from a sibling clone that no remote has. The guard leaves out only
// what the remote says it has, so both are refused.
func TestFunctionalCommitGuardIgnoresLocalRemoteRefs(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"update-ref", "fetch from a sibling clone"} {
		home, repo, remote := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
		env := gitEnv(home)
		gitOK(t, home, env, "init", "-q", "--bare", remote)
		gitOK(t, repo, env, "init", "-q", "-b", "main")
		base := commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
		gitOK(t, repo, env, "push", "-q", "--no-verify", remote, "main")
		var marked string
		if how == "update-ref" {
			marked = commitAs(t, repo, env, "Alice", "alice@example.com", guardMarked)
			gitOK(t, repo, env, "update-ref", "refs/remotes/scratch/hide", "HEAD")
		} else {
			sibling := t.TempDir()
			gitOK(t, sibling, env, "clone", "-q", repo, ".")
			marked = commitAs(t, sibling, env, "Alice", "alice@example.com", guardMarked)
			gitOK(t, repo, env, "remote", "add", "sib", sibling)
			gitOK(t, repo, env, "fetch", "-q", "sib")
			gitOK(t, repo, env, "merge", "-q", "--ff-only", "sib/main")
		}
		require.NotEmpty(t, gitOK(t, repo, env, "for-each-ref", "--contains", marked, "refs/remotes"), how+": no refs/remotes ref reaches the commit, so this witnesses nothing")
		rules := filepath.Join(home, "rules")
		require.NoError(t, os.WriteFile(rules, []byte(guardTestRules), 0o600))
		code, errs := prePushGuard(t, repo, rules, remote, "refs/heads/main", marked, base)
		assert.Equal(t, 1, code, how)
		assert.Contains(t, errs, "nova-fleet commit-guard: commit "+marked+" ", how)
	}
}

// A marked merge that brings in a person's .mailmap change, already on the remote, takes that parent's .mailmap as
// it is and passes; a marked merge whose own resolution writes a new .mailmap differs from every parent and is
// refused; so, under ai-only, is that merge unmarked, while the person's change merged in passes.
func TestFunctionalCommitGuardMergesAndMailmap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, rules           string
		evil, marked, refused bool
	}{
		{"a person's change merged in, marked", guardTestRules, false, true, false},
		{"a person's change merged in, ai-only", "person alice@example.com\nai-only\n", false, false, false},
		{"a new .mailmap in the merge, marked", guardTestRules, true, true, true},
		{"a new .mailmap in the merge, ai-only", "person alice@example.com\nai-only\n", true, false, true},
	} {
		home, repo, remote := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "remote.git")
		env := gitEnv(home)
		seat := slices.Concat(env, []string{"GIT_AUTHOR_NAME=bench-1", "GIT_AUTHOR_EMAIL=bench-1@example.com", "GIT_COMMITTER_NAME=bench-1", "GIT_COMMITTER_EMAIL=bench-1@example.com"})
		gitOK(t, home, env, "init", "-q", "--bare", remote)
		gitOK(t, repo, env, "init", "-q", "-b", "main")
		commitAs(t, repo, env, "bench-1", "bench-1@example.com", "init")
		gitOK(t, repo, env, "checkout", "-q", "-b", "feat")
		commitAs(t, repo, env, "bench-1", "bench-1@example.com", "feature")
		gitOK(t, repo, env, "checkout", "-q", "main")
		require.NoError(t, os.WriteFile(filepath.Join(repo, ".mailmap"), []byte("Alice <alice@example.com>\n"), 0o644))
		gitOK(t, repo, env, "add", ".mailmap")
		commitAs(t, repo, env, "Alice", "alice@example.com", "people")
		gitOK(t, repo, env, "push", "-q", "--no-verify", remote, "main", "feat")
		feat := gitOK(t, repo, env, "rev-parse", "feat")
		gitOK(t, repo, env, "checkout", "-q", "feat")
		gitOK(t, repo, seat, "merge", "-q", "--no-ff", "--no-commit", "main")
		if c.evil {
			require.NoError(t, os.WriteFile(filepath.Join(repo, ".mailmap"), []byte("Alice <alice@example.com> <bench-1@example.com>\n"), 0o644))
			gitOK(t, repo, env, "add", ".mailmap")
		}
		msg := "merge main"
		if c.marked {
			msg = guardMarked
		}
		gitOK(t, repo, seat, "commit", "-q", "-m", msg)
		merge := gitOK(t, repo, env, "rev-parse", "HEAD")
		rules := filepath.Join(home, "rules")
		require.NoError(t, os.WriteFile(rules, []byte(c.rules), 0o600))
		code, errs := prePushGuard(t, repo, rules, remote, "refs/heads/feat", merge, feat)
		if !c.refused {
			assert.Equal(t, 0, code, c.name+": "+errs)
			continue
		}
		assert.Equal(t, 1, code, c.name)
		assert.Contains(t, errs, "nova-fleet commit-guard: commit "+merge+" ", c.name)
		assert.Contains(t, errs, "(mailmap rule)", c.name)
	}
}

// Root mode, on a machine where this login has sudo without a password and NOVA_PUSH_GUARD_ROOT_TEST=1 says /etc and
// git's system configuration may be written (a throwaway container; never a shared bench): the rules and hooks are
// root's, 0644 and 0755, under a root-owned directory, which the login can neither change nor move away; git's system
// core.hooksPath names the dispatcher; and a push the guard refuses is refused through it with the login's global
// core.hooksPath unset.
func TestFunctionalPushGuardRootMode(t *testing.T) {
	if os.Getenv("NOVA_PUSH_GUARD_ROOT_TEST") != "1" || exec.Command("sudo", "-n", "true").Run() != nil {
		t.Skip("root mode writes /etc and git's system configuration: set NOVA_PUSH_GUARD_ROOT_TEST=1 where sudo -n works and that is safe")
	}
	bin := filepath.Dir(builtFleet(t))
	home := t.TempDir()
	env := gitEnv(home)
	out, err := runPushGuardPlay(t, home, bin, "-e", `{"push_guard_root": true}`)
	require.NoError(t, err, out)
	me, err := exec.Command("id", "-un").Output()
	require.NoError(t, err)
	dir := "/etc/nova-fleet/logins/" + strings.TrimSpace(string(me))
	for path, mode := range map[string]os.FileMode{"/etc/nova-fleet": 0o755, "/etc/nova-fleet/logins": 0o755, dir: 0o755, dir + "/commit-guard": 0o644, dir + "/git-hooks/pre-push": 0o755, "/etc/nova-fleet/git-hooks/pre-push": 0o755} {
		info, err := os.Stat(path)
		require.NoError(t, err, path)
		assert.Equal(t, mode, info.Mode().Perm(), path)
		assert.Equal(t, uint32(0), info.Sys().(*syscall.Stat_t).Uid, path+" is not root's")
	}
	assert.Error(t, os.WriteFile(dir+"/commit-guard", []byte("person x@example.com\nai-only\n"), 0o644), "the login rewrote its rules")
	assert.Error(t, os.Rename(dir, dir+".moved"), "the login moved its rules away")
	assert.Equal(t, "/etc/nova-fleet/git-hooks", gitOK(t, home, env, "config", "--system", "core.hooksPath"))

	gitOK(t, home, env, "config", "--global", "--unset", "core.hooksPath")
	env = slices.DeleteFunc(slices.Clone(env), func(v string) bool { return v == "GIT_CONFIG_NOSYSTEM=1" }) // the system configuration is the point here
	remote, repo := filepath.Join(t.TempDir(), "remote.git"), t.TempDir()
	gitOK(t, home, env, "init", "-q", "--bare", remote)
	gitOK(t, repo, env, "init", "-q", "-b", "main")
	commitAs(t, repo, env, "Alice", "alice@example.com", guardMarked)
	got, err := gitRun(t, repo, env, "push", remote, "main")
	require.Error(t, err, got)
	assert.Contains(t, got, "nova-fleet commit-guard: commit ", "the system dispatcher ran the login's guard")
}
