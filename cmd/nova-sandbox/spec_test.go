package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reasons(bad []refusal) []string {
	var out []string
	for _, r := range bad {
		out = append(out, r.reason)
	}
	return out
}

func TestParseArgs(t *testing.T) {
	t.Parallel()
	s, bad := parseArgs([]string{"--read", "/r", "--read", "/r2", "--write", "/w", "--net-deny",
		"--net-allow", "localhost:1", "--gpu", "--env", "TMPDIR", "--", "ls", "--read", "-l"})
	require.Empty(t, bad)
	assert.Equal(t, spec{reads: []string{"/r", "/r2"}, writes: []string{"/w"}, netAllow: []string{"localhost:1"},
		netDeny: true, gpu: true, passEnv: []string{"TMPDIR"},
		argv: []string{"ls", "--read", "-l"}}, s, "everything after -- is the command, verbatim")

	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"--write", "/w", "--bogus", "--", "ls"}, []string{"bad_flag"}},
		{[]string{"--cwd", "/w", "--", "ls"}, []string{"bad_flag", "bad_flag"}}, // a removed flag and its value
		{[]string{"--unix", "--", "ls"}, []string{"bad_flag"}},                  // no flag reopens unix sockets
		{[]string{"--write", "/w", "ls"}, []string{"bad_flag", "no_command"}},
		{[]string{"--write"}, []string{"bad_flag", "no_command"}},
		{[]string{"--write", "/w", "--"}, []string{"no_command"}},
		{nil, []string{"no_command"}},
	} {
		_, bad := parseArgs(c.args)
		assert.Equal(t, c.want, reasons(bad), c.args)
	}
}

// dirs is a resolved scratch directory with a and b inside it.
func dirs(t *testing.T) (a, b string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	a, b = filepath.Join(root, "a"), filepath.Join(root, "b")
	require.NoError(t, os.Mkdir(a, 0o700))
	require.NoError(t, os.Mkdir(b, 0o700))
	return a, b
}

func TestBuild(t *testing.T) {
	t.Parallel()
	a, b := dirs(t)
	w, bad := build(spec{reads: []string{a}, writes: []string{b}, netDeny: true, netAllow: []string{"127.0.0.1:8080", "localhost:9"},
		argv: []string{"/bin/sh", "-c", "true"}}, "linux")
	require.Empty(t, bad)
	assert.Equal(t, []string{a}, w.reads)
	assert.Equal(t, []string{b}, w.writes)
	assert.Equal(t, []loopbackPort{{loopV4, 8080}, {loopBoth, 9}}, w.netAllow)
	assert.True(t, filepath.IsAbs(w.command))
	assert.Equal(t, []string{"/bin/sh", "-c", "true"}, w.argv, "argv is verbatim; only w.command is resolved")

	_, bad = build(spec{argv: []string{"/bin/sh"}}, "linux")
	assert.Empty(t, bad, "no --write is a read-only run, not a refusal")
}

func TestBuildRefusals(t *testing.T) {
	t.Parallel()
	a, _ := dirs(t)
	file := filepath.Join(a, "f")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	script := filepath.Join(a, "x.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700))
	cases := []struct {
		name   string
		goos   string
		s      spec
		reason string
	}{
		{"relative read", "linux", spec{reads: []string{"rel"}}, "bad_read"},
		{"missing write", "linux", spec{writes: []string{filepath.Join(a, "none")}}, "bad_write"},
		{"write is a file", "linux", spec{writes: []string{file}}, "bad_write"},
		{"net-allow not loopback", "linux", spec{netDeny: true, netAllow: []string{"example.com:80"}}, "bad_net"},
		{"net-allow no port", "linux", spec{netDeny: true, netAllow: []string{"localhost"}}, "bad_net"},
		{"net-allow port 0", "linux", spec{netDeny: true, netAllow: []string{"localhost:0"}}, "bad_net"},
		{"net-allow without net-deny", "linux", spec{netAllow: []string{"localhost:1"}}, "bad_net"},
		{"gpu off macOS", "linux", spec{gpu: true}, "bad_gpu"},
		{"command not found", "linux", spec{argv: []string{"no-such-command-here"}}, "not_found"},
		{"command not executable", "linux", spec{argv: []string{file}}, "not_executable"},
		{"command outside every grant", "linux", spec{argv: []string{script}}, "bad_read"},
		{"profile metacharacter", "darwin", spec{reads: []string{mkdir(t, a, `q"uote`)}}, "bad_read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.s.argv == nil {
				c.s.argv = []string{"/bin/sh"}
			}
			w, bad := build(c.s, c.goos)
			assert.Nil(t, w)
			assert.Contains(t, reasons(bad), c.reason)
		})
	}
	w, bad := build(spec{reads: []string{a}, argv: []string{script}}, "linux")
	require.Empty(t, bad, "naming the command's directory is the caller's grant")
	assert.Equal(t, script, w.command)
}

func mkdir(t *testing.T, parent, name string) string {
	t.Helper()
	d := filepath.Join(parent, name)
	require.NoError(t, os.Mkdir(d, 0o700))
	return d
}

func TestBadPath(t *testing.T) {
	t.Parallel()
	for _, p := range []string{`/a"b`, `/a(b)`, `/a\b`} {
		assert.NotEmpty(t, badPath("darwin", p), p)
	}
	assert.Empty(t, badPath("linux", `/a(b)\"`), "the metacharacters matter only where the path enters profile text")
	assert.NotEmpty(t, badPath("linux", "/a\nb"))
}

func TestExitCodes(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=/usr/bin:/bin"}
	exit := func(args ...string) (int, string, string) {
		var out, errb strings.Builder
		code := run(args, &out, &errb, env)
		return code, out.String(), errb.String()
	}
	code, out, errs := exit("help")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "--net-allow")
	assert.Empty(t, errs)
	for _, v := range []string{"check", "probe"} {
		for _, form := range [][]string{{v, "-h"}, {v, "--help"}, {"help", v}} {
			code, out, errs := exit(form...)
			assert.Equal(t, 0, code, form)
			assert.Contains(t, out, "nova-sandbox "+v+":", form)
			assert.Empty(t, errs, form)
		}
	}
	code, out, _ = exit("--write", "/w", "--help", "--", "ls")
	assert.Equal(t, 0, code, "-h before -- is the run form's help")
	assert.Contains(t, out, "nova-sandbox check")

	// A malformed invocation: exit 2, one refusal line naming every problem.
	oneLine := func(prefix string, args ...string) string {
		t.Helper()
		code, out, errs := exit(args...)
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out, args)
		require.Equal(t, 1, strings.Count(errs, "\n"), "one line: %q", errs)
		assert.True(t, strings.HasPrefix(errs, prefix+": "), errs)
		assert.True(t, strings.HasSuffix(errs, "; run: "+prefix+" -h\n"), errs)
		return errs
	}
	assert.Contains(t, oneLine("nova-sandbox check", "check", "--no-such-flag"), "--no-such-flag")
	assert.Contains(t, oneLine("nova-sandbox probe", "probe", "x"), "x")
	assert.Contains(t, oneLine("nova-sandbox help", "help", "nope"), "nope")
	errs = oneLine("nova-sandbox", "no-such-verb")
	assert.Contains(t, errs, "unknown verb no-such-verb")
	assert.Contains(t, errs, "check probe roots help (see nova-sandbox help)")
	code, out, errs = exit()
	assert.Equal(t, 0, code, "a bare nova-sandbox prints the help")
	assert.Contains(t, out, "nova-sandbox check")
	assert.Empty(t, errs)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--write", "/w", "--read", "--", "true"}, `nova-sandbox: bad_value: --read wants an absolute path, got "--"; run: nova-sandbox -h` + "\n"},
		{[]string{"--write", "--net-deny", "--", "true"}, `nova-sandbox: bad_value: --write wants an absolute path, got "--net-deny"; run: nova-sandbox -h` + "\n"},
		{[]string{"--net-deny", "--net-allow", "--", "true"}, `nova-sandbox: bad_value: --net-allow wants host:port, got "--"; run: nova-sandbox -h` + "\n"},
		{[]string{"--env", "--", "true"}, `nova-sandbox: bad_value: --env wants a name, got "--"; run: nova-sandbox -h` + "\n"},
	} {
		code, out, errs := exit(c.args...)
		assert.Equal(t, 2, code, c.args)
		assert.Empty(t, out, c.args)
		assert.Equal(t, c.want, errs, "the swallowed value is the only complaint: %v", c.args)
	}
	assert.Contains(t, oneLine("nova-sandbox", "--bogus", "--", "ls"), "bad_flag: unknown flag --bogus")
	errs = oneLine("nova-sandbox", "--env", "NO_SUCH", "--read", "rel", "--", "true")
	assert.Contains(t, errs, "bad_env", "an unset --env is named even when the wall also refuses")
	assert.Contains(t, errs, "NO_SUCH")
	assert.Contains(t, errs, "bad_read")
	errs = oneLine("nova-sandbox", "--write", "rel", "--", "no-such-command-here")
	assert.Contains(t, errs, "bad_write")
	assert.Contains(t, errs, "not_found", "every problem in the one line")
	errs = oneLine("nova-sandbox", "--read", filepath.Join(t.TempDir(), "missing"))
	assert.Contains(t, errs, "--read")
	assert.Contains(t, errs, "no_command")
	for _, form := range [][]string{{"help", "-h"}, {"help", "--help"}} {
		code, out, errs := exit(form...)
		assert.Equal(t, 0, code, form)
		assert.Contains(t, out, "--env <name>", form)
		assert.Empty(t, errs, form)
	}

	// The command alone: 127 and 126, SANDBOX REFUSED lines.
	code, _, errs = exit("--", "no-such-command-here")
	assert.Equal(t, 127, code)
	assert.Contains(t, errs, "SANDBOX REFUSED reason=not_found")
	code, _, _ = exit("--", "./no-such-file-here")
	assert.Equal(t, 127, code, "a path that does not exist is 127, not 126")
	nox := filepath.Join(t.TempDir(), "noexec")
	require.NoError(t, os.WriteFile(nox, []byte("x"), 0o600))
	code, _, _ = exit("--", nox)
	assert.Equal(t, 126, code, "a file that is not executable is 126")
}

func TestPassedEnv(t *testing.T) {
	t.Parallel()
	env := []string{"TOKEN=secret", "PATH=/bin", "TMPDIR=/tmp", "HOME=/h", "PATH=/later", "LANG=C", "TERM=xterm", "ODD"}
	got := passedEnv(env, []string{"TMPDIR", "TMPDIR"})
	assert.Equal(t, []string{"PATH=/bin", "TMPDIR=/tmp", "HOME=/h", "LANG=C", "TERM=xterm"}, got)
	assert.NotContains(t, got, "TOKEN=secret")
	assert.NotNil(t, passedEnv(nil, nil), "a nil env would make syscall.Exec inherit every name")
	assert.Empty(t, passedEnv(nil, []string{"NO_SUCH"}))

	// Positive-integer nova-reserve thread counts pass through automatically; non-positive or non-numeric values are stripped.
	gotCounts := passedEnv([]string{
		"PATH=/bin",
		"NOVA_RESERVE_CPUS=4",
		"GOMAXPROCS=16",
		"CARGO_BUILD_JOBS=2",
		"RAYON_NUM_THREADS=1",
		"CMAKE_BUILD_PARALLEL_LEVEL=8",
	}, nil)
	assert.Equal(t, []string{
		"PATH=/bin",
		"NOVA_RESERVE_CPUS=4",
		"GOMAXPROCS=16",
		"CARGO_BUILD_JOBS=2",
		"RAYON_NUM_THREADS=1",
		"CMAKE_BUILD_PARALLEL_LEVEL=8",
	}, gotCounts)
	assert.Equal(t, []string{"PATH=/bin"}, passedEnv([]string{
		"PATH=/bin",
		"NOVA_RESERVE_CPUS=0",
		"GOMAXPROCS=04",
		"CARGO_BUILD_JOBS=-2",
		"RAYON_NUM_THREADS=",
		"CMAKE_BUILD_PARALLEL_LEVEL=4;id",
	}, nil))
	assert.Equal(t, []string{"GOMAXPROCS=notanint"}, passedEnv([]string{"GOMAXPROCS=notanint"}, []string{"GOMAXPROCS"}),
		"explicit --env still passes a named variable verbatim")

	var out, errb strings.Builder
	code := run([]string{"--env", "NO_SUCH", "--", "true"}, &out, &errb, []string{"PATH=/usr/bin:/bin"})
	assert.Equal(t, 2, code)
	assert.Empty(t, out.String())
	assert.Contains(t, errb.String(), "bad_env")
	assert.Contains(t, errb.String(), "NO_SUCH")
	assert.Contains(t, errb.String(), "run: nova-sandbox -h")

	out.Reset()
	errb.Reset()
	code = run([]string{"--env", "NOT-A-NAME", "--", "true"}, &out, &errb, []string{"PATH=/usr/bin:/bin"})
	assert.Equal(t, 2, code)
	assert.Empty(t, out.String())
	assert.Contains(t, errb.String(), "bad_env")
	assert.Contains(t, errb.String(), "letters, digits and underscores")
}

func TestReport(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	assert.Equal(t, 125, report(&b, "", []refusal{refuse("net_unenforceable", "x"), refuse("no_seccomp", "y")}))
	assert.Equal(t, "SANDBOX REFUSED reason=net_unenforceable: x\nSANDBOX REFUSED reason=no_seccomp: y\n", b.String(),
		"a wall refusal is runtime, not usage: every reason on its own line, exit 125")
}

func TestWallCwdMkdirAndSignalText(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "WALL grants=none net=open", wallLine(&wall{}))
	assert.Equal(t, "WALL grants=none net=denied", wallLine(&wall{netDeny: true}))
	assert.Equal(t, "WALL read=/a,/b write=/c net=denied", wallLine(&wall{reads: []string{"/a", "/b"}, writes: []string{"/c"}, netDeny: true}))
	assert.Equal(t, "WALL write=/c net=open", wallLine(&wall{writes: []string{"/c"}}))

	r, ok := outsideCwd("/work", &wall{writes: []string{"/granted"}}, "linux")
	require.True(t, ok)
	assert.Equal(t, "cwd", r.reason)
	assert.Equal(t, "/work is outside the wall; cd /granted or add --read /work", r.text)
	_, ok = outsideCwd("/usr/bin", &wall{}, "linux")
	assert.False(t, ok, "a directory under a system root is inside the wall")
	_, ok = outsideCwd("/granted/sub", &wall{reads: []string{"/granted"}}, "linux")
	assert.False(t, ok)
	r, ok = outsideCwd("/work", &wall{}, "darwin")
	require.True(t, ok)
	assert.Contains(t, r.text, "cd a granted directory or add --read /work")
	assert.Equal(t, "nova-sandbox: command killed by signal 9 (exit 137)", signalText(9))

	root := t.TempDir()
	_, bad := build(spec{writes: []string{filepath.Join(root, "none")}, argv: []string{"/bin/sh"}}, "linux")
	require.NotEmpty(t, bad)
	assert.Contains(t, bad[0].text, "mkdir -p "+filepath.Join(root, "none"))
	file := filepath.Join(root, "f")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, bad = build(spec{writes: []string{file}, argv: []string{"/bin/sh"}}, "linux")
	require.NotEmpty(t, bad)
	assert.NotContains(t, bad[0].text, "mkdir")
	_, bad = build(spec{reads: []string{filepath.Join(root, "none")}, argv: []string{"/bin/sh"}}, "linux")
	require.NotEmpty(t, bad)
	assert.NotContains(t, bad[0].text, "mkdir")

	// The test process is not inside root, so this refuses before any exec.
	var out, errb strings.Builder
	code := run([]string{"--write", root, "--read", filepath.Dir(os.Args[0]), "--", os.Args[0]}, &out, &errb, []string{"PATH=/usr/bin:/bin"})
	assert.Equal(t, 125, code, errb.String())
	assert.Empty(t, out.String())
	assert.Contains(t, errb.String(), " write=")
	assert.Contains(t, errb.String(), "net=open")
	assert.Contains(t, errb.String(), "SANDBOX REFUSED reason=cwd")
	assert.Contains(t, errb.String(), "or add --read")
	assert.NotContains(t, errb.String(), "; run:")

	code, help, errs := func() (int, string, string) {
		var o, e strings.Builder
		c := run([]string{"check", "-h"}, &o, &e, nil)
		return c, o.String(), e.String()
	}()
	assert.Equal(t, 0, code)
	assert.Empty(t, errs)
	assert.Contains(t, help, "next: nova-sandbox probe")
}

func TestParseSystemRoots(t *testing.T) {
	t.Parallel()
	s, bad := parseArgs([]string{"--system-roots", "minimal", "--read", "/r", "--", "ls"})
	require.Empty(t, bad)
	assert.Equal(t, []string{"minimal"}, s.systemRoots)
	assert.Equal(t, []string{"/r"}, s.reads, "the value is not a grant")

	_, bad = parseArgs([]string{"--system-roots", "--", "ls"})
	require.Equal(t, []string{"bad_value"}, reasons(bad))
	assert.Contains(t, bad[0].text, "default or minimal")

	for _, c := range []struct {
		roots   []string
		minimal bool
	}{{nil, false}, {[]string{"default"}, false}, {[]string{"minimal"}, true}, {[]string{"minimal", "minimal"}, true}} {
		w, bad := build(spec{systemRoots: c.roots, argv: []string{"/bin/sh"}}, "linux")
		require.Empty(t, bad, c.roots)
		assert.Equal(t, c.minimal, w.minimalRoots, c.roots)
	}
	for _, roots := range [][]string{{"none"}, {"minimal", "default"}, {"Minimal"}} {
		_, bad = build(spec{systemRoots: roots, argv: []string{"/bin/sh"}}, "linux")
		assert.Equal(t, []string{"bad_flag"}, reasons(bad), "two values are not resolved by order: %v", roots)
	}
}

func TestSystemRootsMinimal(t *testing.T) {
	t.Parallel()
	assert.Equal(t, linuxReadRoots, systemRoots("linux", false), "the default is unchanged")
	assert.Equal(t, darwinRoots, systemRoots("darwin", false), "the default is unchanged")
	assert.Contains(t, systemRoots("linux", false), "/opt")

	assert.Equal(t, []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/run/systemd/resolve", "/proc"},
		systemRoots("linux", true), "/dev is granted device by device under minimal (rules.go)")
	assert.Equal(t, []string{"/usr", "/bin", "/sbin", "/System", "/Library", "/private/etc", "/private/var/select", "/private/var/db/timezone", "/dev"},
		systemRoots("darwin", true))
	for _, goos := range []string{"linux", "darwin"} {
		for _, r := range systemRoots(goos, true) {
			assert.NotEqual(t, "/opt", r, goos)
			assert.False(t, strings.HasPrefix(r, "/opt/"), "%s: %s", goos, r)
		}
	}
	assert.Contains(t, linuxReadRoots, "/opt", "systemRoots(minimal) works on a copy")
	assert.Contains(t, darwinRoots, "/opt/homebrew", "systemRoots(minimal) works on a copy")
}

// Under minimal a directory under /opt is inside the wall only where it is granted: a
// grant reaches its subtree and nothing beside it.
func TestMinimalReachIsTheGrant(t *testing.T) {
	t.Parallel()
	sdk := "/opt/nova/sdk"
	w := &wall{minimalRoots: true, reads: []string{sdk + "/zig-0.17.1"}}
	assert.True(t, underAny(sdk+"/zig-0.17.1/zig", w.reach("linux")))
	assert.False(t, underAny(sdk+"/serialize-v2.1.1", w.reach("linux")))
	assert.False(t, underAny(sdk, w.reach("linux")), "granting a subtree does not grant its parent")
	assert.True(t, underAny(sdk+"/serialize-v2.1.1", (&wall{}).reach("linux")), "the default reaches all of /opt")

	_, ok := outsideCwd(sdk+"/serialize-v2.1.1", w, "linux")
	assert.True(t, ok, "a working directory beside the grant is outside the wall")
	_, ok = outsideCwd("/opt/homebrew/lib", &wall{minimalRoots: true}, "darwin")
	assert.True(t, ok)
	_, ok = outsideCwd("/opt/homebrew/lib", &wall{}, "darwin")
	assert.False(t, ok)
	_, ok = outsideCwd("/usr/lib", &wall{minimalRoots: true}, "linux")
	assert.False(t, ok, "the OS itself stays inside the wall")
}

func TestWallLineNamesMinimalRoots(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "WALL grants=none net=denied roots=minimal", wallLine(&wall{netDeny: true, minimalRoots: true}))
	assert.Equal(t, "WALL read=/opt/x write=/w net=open roots=minimal", wallLine(&wall{reads: []string{"/opt/x"}, writes: []string{"/w"}, minimalRoots: true}))
}

// The developer directory is skipped when a root already grants it, judged against the
// wall's own roots: under minimal one under /opt/homebrew is granted by itself.
func TestDeveloperDirJudgedAgainstTheWallsRoots(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dev := filepath.Join(dir, "Xcode.app", "Contents", "Developer")
	require.NoError(t, os.MkdirAll(dev, 0o755))
	link := filepath.Join(dir, "xcode_select_link")
	require.NoError(t, os.Symlink(dev, link))
	assert.Equal(t, []string{filepath.Dir(dev)}, developerDir(link, systemRoots("darwin", true)))
	assert.Empty(t, developerDir(link, []string{dir}), "under a root it needs no grant of its own")
}
