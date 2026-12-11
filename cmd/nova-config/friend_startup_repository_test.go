package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startupWith is a valid startup object whose repository is repo.
func startupWith(repo string) string {
	quoted, _ := json.Marshal(repo) // ignored: a string always marshals
	return `{"repository":` + string(quoted) + `,"home":"/srv/review","prefix":"Begin here.","files":["README.md"]}`
}

func TestStartupRepositoryAcceptsGitHubHTTPSAndSSHRemotes(t *testing.T) {
	t.Parallel()
	f := kinds["friend"].findField("startup")
	for _, repo := range []string{
		"https://github.com/owner-a/repo-a",
		"https://github.com/owner-a/repo.a",
		"git@git.example.net:team-a/home.git",
		"git@git.example.net:team-a/home",
		"git.example.net:team-a/home.git",
		"ssh://git@git.example.net/team-a/home.git",
		"ssh://git@git.example.net:2222/team-a/home.git",
		"ssh://git.example.net/team-a/home",
		"git@github.com:owner-a/repo-a.git",
		"git@git.example.net:team-a/home.git/",
	} {
		got, err := f.canonical(startupWith(repo))
		require.NoError(t, err, repo)
		assert.Equal(t, startupWith(repo), got, "%s is stored as written", repo)
	}
}

func TestStartupRepositoryRefusesWithTheRuleItBroke(t *testing.T) {
	t.Parallel()
	f := kinds["friend"].findField("startup")
	for repo, rule := range map[string]string{
		"http://github.com/owner-a/repo-a":         "https is the one web scheme",
		"https://git.example.net/team-a/home":      "https is for github.com only; reach git.example.net by ssh",
		"https://github.com/owner-a":               "https://github.com/<owner>/<repo>",
		"https://github.com/owner-a/repo-a/tree/x": "https://github.com/<owner>/<repo>",
		"https://u:p@github.com/owner-a/repo-a":    "https://github.com/<owner>/<repo>",
		"git://git.example.net/team-a/home.git":    "https is the one web scheme",
		"file:///srv/git/home.git":                 "https is the one web scheme",
		"git@Git.Example.net:team-a/home.git":      "host must be lower-case letters, digits, '.' and '-'",
		"git@git..example.net:team-a/home.git":     "host must be lower-case letters, digits, '.' and '-'",
		"-oProxyCommand=x:team-a/home.git":         "host must be lower-case letters, digits, '.' and '-'",
		"Git@git.example.net:team-a/home.git":      "user must be a login name",
		"ssh://git:pw@git.example.net/team-a/home": "user must be a login name",
		"ssh://git@git.example.net:0/team-a/home":  "port must be a whole number from 1 to 65535",
		"ssh://git@git.example.net:65536/team-a/h": "port must be a whole number from 1 to 65535",
		"ssh://git@git.example.net:022/team-a/h":   "port must be a whole number from 1 to 65535",
		"ssh://git@git.example.net":                "path must be <owner>/<repo>",
		"git@git.example.net:/srv/git/home.git":    "path must be <owner>/<repo>",
		"git@git.example.net:team-a/sub/home.git":  "path must be <owner>/<repo>",
		"git@git.example.net:team-a/..":            "path must be <owner>/<repo>",
		"git@git.example.net:team-a/.":             "path must be <owner>/<repo>",
		"git@git.example.net:team_a./home":         "path must be <owner>/<repo>",
		"git@git.example.net:team-a/ho me":         "no blank, control character or backslash",
		"git@git.example.net:team-a\\home":         "no blank, control character or backslash",
		"git.example.net":                          "want https://github.com/<owner>/<repo>",
	} {
		_, err := f.canonical(startupWith(repo))
		require.Error(t, err, repo)
		assert.Contains(t, err.Error(), rule, repo)
		assert.True(t, strings.HasPrefix(err.Error(), "--startup: repository: "), "%s: %v", repo, err)
		assert.NotContains(t, err.Error(), "pw@", "a refused repository is never quoted back: it may carry a password")
	}
}

func TestStartupRepositoryOnAnSSHHostThroughTheCommandLine(t *testing.T) {
	t.Parallel()
	h := friends(t)
	src := startupWith("git@git.example.net:team-a/alex.git")
	h.ok(t, "friend", "set", "alex", "--startup", src, "--actor", "a")
	assert.Contains(t, h.ok(t, "friend", "show", "alex", "--json"), `"startup":`+src)
	code, _, errs := h.run(t, "friend", "set", "alex", "--startup", startupWith("https://git.example.net/team-a/alex"), "--actor", "a")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "--startup: repository: https is for github.com only; reach git.example.net by ssh")
	assert.Contains(t, h.ok(t, "friend", "show", "alex", "--json"), `"startup":`+src, "a refused set changes nothing")
}

func TestStartupNoSandboxRoundTrips(t *testing.T) {
	t.Parallel()
	f := kinds["friend"].findField("startup")
	on := strings.TrimSuffix(startupWith("https://github.com/owner-a/repo-a"), "}") + `,"no_sandbox":true}`
	got, err := f.canonical(on)
	require.NoError(t, err)
	assert.JSONEq(t, on, got)
	off := strings.Replace(on, "true", "false", 1)
	got, err = f.canonical(off)
	require.NoError(t, err)
	assert.NotContains(t, got, "no_sandbox", "false is the default and is not stored")
	_, err = f.canonical(strings.Replace(on, "true", `"yes"`, 1))
	assert.Error(t, err, "no_sandbox is a JSON boolean")
}

func TestStartupGitHubSSHAliasNeedsAGitHubHome(t *testing.T) {
	t.Parallel()
	f := kinds["friend"].findField("startup")
	with := func(repo, alias string) string {
		return strings.TrimSuffix(startupWith(repo), "}") + `,"github_ssh_alias":"` + alias + `"}`
	}
	_, err := f.canonical(with("https://github.com/owner-a/repo-a", "github-alex"))
	require.NoError(t, err)
	for _, bad := range []string{
		with("git@git.example.net:team-a/alex.git", "github-alex"),
		with("https://github.com/owner-a/repo-a", "Github_Alex"),
	} {
		_, err := f.canonical(bad)
		assert.EqualError(t, err, "--startup: github_ssh_alias requires a host alias and a GitHub repository URL", bad)
	}
}
