package main

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNameGrammar(t *testing.T) {
	t.Parallel()
	long := "nexus/" + strings.Repeat("r", maxNexusName-len("nexus/"))
	for _, tc := range []struct {
		name             string
		plain, recipient bool
	}{
		{"alice", true, true},
		{"nexus", true, true},
		{"nexus--alice", true, true}, // a plain name: why "--" cannot be the encoding
		{".", true, true},            // plain quirks kept for back compatibility
		{"..", true, true},
		{"nexus/alice", false, true},
		{"nexus/a.b_c-d", false, true},
		{long, false, true},
		{long + "r", false, false},
		{"nexus/", false, false},
		{"nexus//alice", false, false},
		{"nexus/a/b", false, false},
		{"nexus/../alice", false, false},
		{"nexus/..", false, false},
		{"nexus/.", false, false},
		{"nexus/a b", false, false},
		{"nexus/a~b", false, false},
		{`nexus/a\b`, false, false},
		{"nexus/a:b", false, false},
		{"Nexus/alice", false, false},
		{"other/alice", false, false},
		{"/alice", false, false},
		{"alice/", false, false},
		{"/", false, false},
		{"../alice", false, false},
		{"nexus~alice", false, false},
		{"", false, false},
	} {
		assert.Equal(t, tc.plain, validName(tc.name), "plain %q", tc.name)
		assert.Equal(t, tc.recipient, validRecipient(tc.name), "recipient %q", tc.name)
		assert.Equal(t, tc.recipient && !tc.plain, nexusName(tc.name), "nexus %q", tc.name)
	}
}

// encodingHolds is the encodings' contract for one accepted name: every
// path nova-bus builds from it (the log, the launchd plist, the systemd
// unit, the codex state) is one component, never . or .., in its own
// folder; the encodings decode back to the name; and the systemd one holds
// only the characters a unit name may. (A plain . or .. is a name, as it
// always was: it is never a component alone, always with a suffix.)
func encodingHolds(t *testing.T, n string) {
	t.Helper()
	home := filepath.Join(string(filepath.Separator), "home", "u")
	state := filepath.Join(home, ".local", "state", "nova-bus")
	mac, linux := unitFor(sys{home: home, goos: "darwin"}, n), unitFor(sys{home: home, goos: "linux"}, n)
	for p, dir := range map[string]string{
		mac.log: state, codexDir(sys{home: home}, n, "th1"): state,
		mac.path:   filepath.Join(home, "Library", "LaunchAgents"),
		linux.path: filepath.Join(home, ".config", "systemd", "user"),
	} {
		assert.Equal(t, dir, filepath.Dir(p), "%q: %s stays in its folder", n, p)
		assert.NotContains(t, []string{".", ".."}, filepath.Base(p), "%q", n)
		assert.Equal(t, p, filepath.Join(dir, filepath.Base(p)), "%q: %s is one component, unchanged by Clean", n, p)
	}
	assert.NotContains(t, mac.label, "/", "%q", n)
	assert.NotContains(t, linux.label, "/", "%q", n)
	assert.Equal(t, n, strings.ReplaceAll(fileName(n), "~", "/"), "file encoding of %q reverses", n)
	assert.Equal(t, n, strings.ReplaceAll(unitName(n), `\x2f`, "/"), "unit encoding of %q reverses", n)
	assert.Empty(t, strings.Trim(linux.label, `abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789:_.-\`), "systemd's unit-name alphabet: %q", n)
	if nexusName(n) {
		assert.NotContains(t, []string{".", ".."}, fileName(n), "%q", n)
	}
}

func TestEncodingIsOneComponentAndOneToOne(t *testing.T) {
	t.Parallel()
	names := []string{"alice", ".", "..", "nexus", "nexus--alice", "nexus-alice", "nexus/alice", "nexus/-alice", "nexus/x2f", "nexus/.x", "nexus/..x"}
	files, units := map[string]string{}, map[string]string{}
	for _, n := range names {
		require.True(t, validRecipient(n), n)
		encodingHolds(t, n)
		assert.NotContains(t, files, fileName(n), "%q and %q collide", n, files[fileName(n)])
		assert.NotContains(t, units, unitName(n), "%q and %q collide", n, units[unitName(n)])
		files[fileName(n)], units[unitName(n)] = n, n
	}
	assert.Equal(t, "nexus~alice", fileName("nexus/alice"))
	assert.Equal(t, `nexus\x2falice`, unitName("nexus/alice"))
	assert.Equal(t, "alice", fileName("alice"), "a plain name is unchanged")
	assert.Equal(t, "alice", unitName("alice"))
}

// FuzzNameEncoding: whatever the grammar accepts, the encodings hold.
func FuzzNameEncoding(f *testing.F) {
	for _, s := range []string{"alice", "nexus/alice", "nexus/..", "nexus/../x", "nexus//x", "..", "nexus/a/b", "a~b", `nexus\x2fx`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, n string) {
		if validRecipient(n) {
			encodingHolds(t, n)
		}
		if strings.Contains(n, "/") && validRecipient(n) {
			assert.True(t, strings.HasPrefix(n, nexusPrefix) && strings.Count(n, "/") == 1, "%q", n)
		}
	})
}

func TestPathsLabelsAndUnitsOfANexusName(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	state := filepath.Join(home, ".local", "state", "nova-bus")
	mac := unitFor(sys{home: home, goos: "darwin"}, "nexus/alice")
	assert.Equal(t, "nova-bus.hook.nexus~alice", mac.label)
	assert.Equal(t, filepath.Join(home, "Library", "LaunchAgents", "nova-bus.hook.nexus~alice.plist"), mac.path)
	assert.Equal(t, filepath.Join(state, "nexus~alice.log"), mac.log)
	linux := unitFor(sys{home: home, goos: "linux"}, "nexus/alice")
	assert.Equal(t, `nova-bus-hook-nexus\x2falice.service`, linux.label)
	assert.Equal(t, filepath.Join(home, ".config", "systemd", "user", `nova-bus-hook-nexus\x2falice.service`), linux.path)
	assert.Equal(t, mac.log, linux.log)
	assert.Equal(t, filepath.Join(state, "nexus~alice-codex-th1"), codexDir(sys{home: home}, "nexus/alice", "th1"))
	plain := unitFor(sys{home: home, goos: "darwin"}, "alice")
	assert.Equal(t, "nova-bus.hook.alice", plain.label, "a plain name's unit is unchanged")
	assert.Equal(t, filepath.Join(state, "alice.log"), plain.log)
}

func TestRecipesForANexusNameCarryTheFlag(t *testing.T) {
	t.Parallel()
	for _, h := range []string{"claude", "codex", "grok", "antigravity"} {
		r := hookInRecipe(h, "nexus/alice", testAddr)
		assert.Contains(t, r, "hook --as nexus/alice --nexus-server", h)
		assert.NotContains(t, hookInRecipe(h, "alice", testAddr), "--nexus-server", h)
	}
	assert.Contains(t, hookInRecipe("antigravity", "nexus/alice", testAddr), "nova-bus-nexus~alice ")
}

// mark writes a server mark as the Nexus server would, returning the sys
// that reads it.
func mark(t *testing.T) (sys, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "nova-bus")
	require.NoError(t, os.Mkdir(dir, 0o700))
	path := filepath.Join(dir, "nexus-server")
	require.NoError(t, os.WriteFile(path, []byte("nexus\n"), 0o600))
	return sys{uid: os.Getuid(), mark: func() string { return path }}, path
}

func TestOnlyTheServerActsAsANexusName(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"send", "--as", "nexus/alice", "--to", "beta", "s", "b"},
		{"hook", "--as", "nexus/alice"},
		{"pending", "--as", "nexus/alice"},
		{"show", "codex-wake", "--as", "nexus/alice", "--codex-thread", "th1"},
		{"hook", "--as", "nexus/alice", "--service", "stop"},
	} {
		f := newFake()
		hookedIn(t, f, "nexus/alice")
		code, out, errOut := callStore(t, f, sys{home: t.TempDir()}, testEnv, args...)
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out)
		assert.Equal(t, "nova-bus "+args[0]+": nexus/alice is a Nexus name, and only the Nexus server acts as one (--nexus-server): act as a plain name, or send to it with --to; run: nova-bus "+args[0]+" -h\n", errOut, args)
		assert.Empty(t, f.entries)
		assert.Empty(t, f.claims)
	}
	for _, args := range [][]string{
		{"send", "--as", "other/alice", "--nexus-server", "--to", "beta", "s", "b"},
		{"hook", "--as", "nexus/a/b", "--nexus-server"},
		{"hook", "--as", "nexus/..", "--nexus-server"},
		{"send", "--as", "alpha", "--to", "beta,x/y", "s", "b"},
		{"send", "--as", "alpha", "--to", "nexus/../beta", "s", "b"},
	} {
		code, _, errOut := callSys(t, sys{}, testEnv, args...)
		assert.Equal(t, 2, code, args)
		assert.Contains(t, errOut, "bad name", args)
	}
	code, _, errOut := callSys(t, sys{}, testEnv, "show", "--nexus-server", "agents")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "show agents takes no flags")
	code, _, errOut = callSys(t, sys{}, testEnv, "who", "--nexus-server")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unknown flag --nexus-server")
}

func TestTheServerGate(t *testing.T) {
	t.Parallel()
	send := []string{"send", "--as", "nexus/alice", "--nexus-server", "--to", "beta", "s", "b"}
	refused := func(t *testing.T, s sys, why string, args ...string) {
		t.Helper()
		f := newFake()
		hookedIn(t, f, "nexus/alice")
		code, out, errOut := callStore(t, f, s, testEnv, args...)
		assert.Equal(t, 1, code)
		assert.Empty(t, out)
		assert.True(t, strings.HasPrefix(errOut, "nova-bus "+args[0]+": --nexus-server refused: only the Nexus server holds it, and this process cannot read its mark: "), errOut)
		assert.Contains(t, errOut, why)
		assert.Equal(t, 1, strings.Count(errOut, "\n"), "one line")
		assert.Empty(t, f.entries)
		assert.Empty(t, f.claims)
	}
	t.Run("no mark path", func(t *testing.T) {
		t.Parallel()
		refused(t, sys{}, "home is unknown", send...)
	})
	t.Run("mark missing", func(t *testing.T) {
		t.Parallel()
		s, path := mark(t)
		require.NoError(t, os.Remove(path))
		refused(t, s, "no such file", send...)
	})
	t.Run("mark open to others", func(t *testing.T) {
		t.Parallel()
		s, path := mark(t)
		require.NoError(t, os.Chmod(path, 0o640))
		refused(t, s, "mode 640 is open to others", send...)
	})
	t.Run("mark unreadable", func(t *testing.T) {
		t.Parallel()
		if os.Getuid() == 0 {
			t.Skip("root reads a mode 000 file")
		}
		s, path := mark(t)
		require.NoError(t, os.Chmod(path, 0))
		refused(t, s, "permission denied", send...)
	})
	t.Run("mark a symlink", func(t *testing.T) {
		t.Parallel()
		s, path := mark(t)
		target := filepath.Join(t.TempDir(), "target")
		require.NoError(t, os.WriteFile(target, nil, 0o600))
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Symlink(target, path))
		refused(t, s, "nexus-server", send...)
	})
	t.Run("mark a directory", func(t *testing.T) {
		t.Parallel()
		s, path := mark(t)
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Mkdir(path, 0o700))
		refused(t, s, "not a regular file", send...)
	})
	t.Run("folder others write", func(t *testing.T) {
		t.Parallel()
		s, path := mark(t)
		require.NoError(t, os.Chmod(filepath.Dir(path), 0o777))
		refused(t, s, "open to others", send...)
	})
	t.Run("not this user's", func(t *testing.T) {
		t.Parallel()
		s, _ := mark(t)
		s.uid++
		refused(t, s, "not this user's", send...)
	})
	t.Run("checked whenever given", func(t *testing.T) {
		t.Parallel()
		refused(t, sys{}, "home is unknown", "pending", "--as", "beta", "--nexus-server")
	})
	t.Run("the server sends, reads and hooks", func(t *testing.T) {
		t.Parallel()
		s, _ := mark(t)
		f := newFake()
		hookedIn(t, f, "nexus/alice")
		code, out, errOut := callStore(t, f, s, testEnv, send...)
		require.Equal(t, 0, code, errOut)
		assert.Equal(t, "beta 1-0\n", out)
		assert.Equal(t, "nexus/alice", f.entries["bus:beta"][0].Fields["from"])
		code, out, errOut = callStore(t, f, s, testEnv, "pending", "--as", "nexus/alice", "--nexus-server")
		require.Equal(t, 0, code, errOut)
		assert.Equal(t, "PENDING OK waiting=0\n", out)

		h := newFake()
		h.entries["bus:nexus/alice"] = []Msg{{ID: "1-0", Fields: map[string]string{"from": "beta", "subject": "s", "body": "b"}}}
		code, out, errOut = callStore(t, h, s, testEnv, "hook", "--as", "nexus/alice", "--nexus-server")
		require.Equal(t, 0, code, errOut)
		assert.Equal(t, "1-0\tbeta\t-\ts\tb\n", out, "the raw key bus:nexus/alice is its inbox")
		assert.Contains(t, errOut, "HOOK OK name=nexus/alice waiting=1\nnext: NOVA_BUS_REDIS="+testAddr+" nova-bus send --as nexus/alice --nexus-server --to <name> <subject> <body>\n")
		assert.Len(t, h.claims, 1, "presence claimed under the raw name")
		assert.True(t, h.groups["bus:nexus/alice"])
	})
}

func TestAnyoneSendsToANexusName(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "alpha")
	code, out, errOut := call(t, f, testEnv, "", "send", "--as", "alpha", "--to", "nexus/alice,alice", "s", "b")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "nexus/alice 1-0\nalice 1-0\n", out)
	require.Len(t, f.entries["bus:nexus/alice"], 1, "the raw name is the key")
	require.Len(t, f.entries["bus:alice"], 1, "and a separate inbox from the plain name")
	assert.Equal(t, "nexus/alice,alice", f.entries["bus:alice"][0].Fields["to"])
}

func TestWhoListsNexusNames(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.presence["nexus/alice"], f.deadline["nexus/alice"] = "2026-11-05T11:59:00Z\tabc", t0.Add(time.Minute)
	f.presence["alice"], f.deadline["alice"] = "2026-11-05T11:58:00Z\tdef", t0.Add(time.Minute)
	code, out, errOut := call(t, f, testEnv, "", "who")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "WHO OK present=2\nalice\t2m0s\tdef\nnexus/alice\t1m0s\tabc\n", out)
}

func TestServiceOfANexusName(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"darwin", "linux"} {
		m := &mgr{name: "nexus/alice"}
		s, home := serviceSys(t, goos, m)
		g, _ := mark(t)
		s.mark = g.mark
		m.log = filepath.Join(home, ".local", "state", "nova-bus", "nexus~alice.log")
		grok := filepath.Join(home, "grok")
		require.NoError(t, os.Mkdir(grok, 0o700))
		code, out, errOut := callSys(t, s, serviceEnv, "hook", "--as", "nexus/alice", "--nexus-server", "--harness", "grok", "--grok-home", grok, "--service")
		require.Equal(t, 0, code, errOut)
		u := unitFor(s, "nexus/alice")
		assert.Equal(t, "HOOK SERVICE OK name=nexus/alice unit="+u.label+" log="+m.log+" changed=true\n", out)
		b, err := os.ReadFile(u.path)
		require.NoError(t, err, goos)
		if goos == "darwin" {
			assert.Contains(t, string(b), "<string>--as</string>\n\t\t<string>nexus/alice</string>\n\t\t<string>--harness</string>\n\t\t<string>grok</string>\n\t\t<string>--nexus-server</string>")
		} else {
			assert.Contains(t, string(b), `"--as" "nexus/alice" "--harness" "grok" "--nexus-server"`)
			assert.Contains(t, string(b), "StandardOutput=append:"+m.log+"\n")
		}
		code, out, errOut = callSys(t, s, serviceEnv, "hook", "--as", "nexus/alice", "--nexus-server", "--service", "stop")
		require.Equal(t, 0, code, errOut)
		assert.Equal(t, "HOOK SERVICE OK name=nexus/alice unit="+u.label+" state=stopped\n", out)
	}
}

// TestMarkComesFromTheUserDatabase: the mark is under the uid's home in the
// user database; a uid not found there, or a home that is not absolute, is
// no mark (refused), never a fallback to $HOME.
func TestMarkComesFromTheUserDatabase(t *testing.T) {
	t.Parallel()
	home := func(h string, err error) func(string) (*user.User, error) {
		return func(uid string) (*user.User, error) {
			assert.Equal(t, strconv.Itoa(os.Getuid()), uid)
			return &user.User{HomeDir: h}, err
		}
	}
	assert.Equal(t, filepath.Join("/home/u", ".config", "nova-bus", "nexus-server"), markOf(home("/home/u", nil)))
	assert.Equal(t, "", markOf(home("/home/u", user.UnknownUserIdError(1))))
	assert.Equal(t, "", markOf(home("rel", nil)))
	assert.Equal(t, "", markOf(home("", nil)))
}
