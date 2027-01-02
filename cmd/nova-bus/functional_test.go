//go:build functional

package main

import (
	"bufio"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const wait = 20 * time.Second

// startRedis starts a redis-server on a free local port for this test only,
// with any extra configuration arguments.
func startRedis(t *testing.T, extra ...string) string {
	t.Helper()
	server, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("redis-server not on PATH")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	require.NoError(t, l.Close())
	cmd := exec.Command(server, append([]string{"--port", port, "--bind", "127.0.0.1", "--save", "", "--appendonly", "no", "--dir", t.TempDir()}, extra...)...)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) // ignored: the server is ours and disposable
	addr := "127.0.0.1:" + port
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close() // ignored: a probe
		}
		return err == nil
	}, wait, 20*time.Millisecond)
	return addr
}

// hookProc is a nova-bus hook running as its own process; lines carries its stdout.
type hookProc struct {
	cmd   *exec.Cmd
	lines chan string
}

func startHook(t *testing.T, bin, addr string) *hookProc {
	t.Helper()
	cmd := exec.Command(bin, "hook", "--as", "beta")
	cmd.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	h := &hookProc{cmd: cmd, lines: make(chan string, 16)}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			h.lines <- sc.Text()
		}
		close(h.lines)
	}()
	t.Cleanup(h.kill)
	return h
}

func (h *hookProc) kill() { _ = h.cmd.Process.Signal(os.Kill); _ = h.cmd.Wait() } // ignored: may already be dead

func (h *hookProc) next(t *testing.T) string {
	t.Helper()
	return h.nextWithin(t, wait)
}

func (h *hookProc) nextWithin(t *testing.T, d time.Duration) string {
	t.Helper()
	select {
	case l, ok := <-h.lines:
		require.True(t, ok, "hook exited")
		return l
	case <-time.After(d):
		require.FailNow(t, "no line from the hook")
		return ""
	}
}

// TestAHookKilledAndRestarted sends to two inboxes, hooks one in as a process,
// SIGKILLs it while it is blocked in a read, leaves one message handed and
// unacked (a hook that died between print and ack), and hooks back in: the
// restarted hook takes the dead one's name at once, the unacked message is
// printed again, the acked ones are not.
func TestAHookKilledAndRestarted(t *testing.T) {
	t.Parallel()
	addr := startRedis(t)
	bin := filepath.Join(t.TempDir(), "nova-bus")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	require.NoError(t, build.Run())
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = c.Close() }) // ignored: closing a test client
	send := func(subject, body string) {
		t.Helper()
		cmd := exec.Command(bin, "send", "--as", "alpha", "--to", "beta,gamma", "--new", subject, body)
		cmd.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		require.Equal(t, 2, strings.Count(string(out), "\n"), string(out))
	}
	pending := func() int64 {
		p, err := c.XPending(ctx, "bus:beta", group).Result()
		require.NoError(t, err)
		return p.Count
	}

	hookIn(t, c, "alpha")
	send("one", "first\nline")
	send("two", "second")
	first := startHook(t, bin, addr)
	assert.True(t, strings.HasSuffix(first.next(t), "\talpha\t-\tone\tfirst\\nline"))
	assert.True(t, strings.HasSuffix(first.next(t), "\talpha\t-\ttwo\tsecond"))
	require.Eventually(t, func() bool { return pending() == 0 }, wait, 20*time.Millisecond, "both acked")
	first.kill() // blocked in XREADGROUP > with nothing pending
	// Redis drops the dead hook's blocked read only once it reads the closed socket; a send before that is served
	// to the dead read, so wait until no client is blocked.
	require.Eventually(t, func() bool {
		info, err := c.Info(ctx, "clients").Result()
		return err == nil && strings.Contains(info, "blocked_clients:0\r\n")
	}, wait, 20*time.Millisecond, "the killed hook's read is gone from Redis")

	send("three", "third")
	handed, err := c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: group, Consumer: group, Streams: []string{"bus:beta", ">"}, Count: 1, Block: -1}).Result()
	require.NoError(t, err)
	require.Len(t, handed[0].Messages, 1)
	require.Equal(t, int64(1), pending(), "three handed, not acked")

	// The killed hook's key would hold for up to 30 s: the restarted hook, on
	// the same machine, sees its process has ended and takes the name at once.
	restarted := time.Now()
	second := startHook(t, bin, addr)
	assert.Equal(t, handed[0].Messages[0].ID+"\talpha\t-\tthree\tthird", second.nextWithin(t, wait), "the unacked message is printed again first")
	assert.Less(t, time.Since(restarted), 10*time.Second, "the dead hook's key is taken over, not waited out")
	send("four", "fourth")
	assert.True(t, strings.HasSuffix(second.next(t), "\tfour\tfourth"), "then the new one; one and two are never printed again")
	require.Eventually(t, func() bool { return pending() == 0 }, wait, 20*time.Millisecond, "all acked")
	n, err := c.XLen(ctx, "bus:beta").Result()
	require.NoError(t, err)
	assert.Zero(t, n, "each acked entry is deleted: the inbox holds only what waits")
}

// TestPresenceWhoAndPending runs who and pending against a real Redis while a
// hook process runs, then stops it cleanly (SIGTERM: presence deleted) and by
// SIGKILL (presence left to lapse by its TTL).
func TestPresenceWhoAndPending(t *testing.T) {
	t.Parallel()
	addr := startRedis(t)
	bin := filepath.Join(t.TempDir(), "nova-bus")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	require.NoError(t, build.Run())
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = c.Close() }) // ignored: closing a test client
	bus := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}

	hookIn(t, c, "alpha") // the sender, and beta for pending: both act as their name
	hookIn(t, c, "beta")
	assert.Equal(t, "PENDING OK waiting=0\n", bus("pending", "--as", "beta"), "no stream yet")
	one := strings.Fields(bus("send", "--as", "alpha", "--to", "beta", "--new", "one", "1"))[1]
	two := strings.Fields(bus("send", "--as", "alpha", "--to", "beta", "--new", "two", "2"))[1]
	assert.Equal(t, "PENDING OK waiting=2\n", bus("pending", "--as", "beta"), "no group yet: the whole stream waits")
	_, err := c.XGroupCreateMkStream(ctx, "bus:beta", group, "0").Result()
	require.NoError(t, err)
	_, err = c.XReadGroup(ctx, &redis.XReadGroupArgs{Group: group, Consumer: group, Streams: []string{"bus:beta", ">"}, Count: 1, Block: -1}).Result()
	require.NoError(t, err, "one handed, not acked")
	assert.Equal(t, "PENDING OK waiting=2\n"+one+"\talpha\tone\n"+two+"\talpha\ttwo\n", bus("pending", "--as", "beta", "--list"))
	assert.Equal(t, "PENDING OK waiting=2\n", bus("pending", "--as", "beta"), "pending consumed nothing")
	refused := exec.Command(bin, "send", "--as", "alpha", "--to", "nobody", "s", "b")
	refused.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
	rout, rerr := refused.CombinedOutput()
	assert.Error(t, rerr)
	assert.Equal(t, "nova-bus send: no hook has ever held nobody, so nothing would read it; run: nova-bus who, or send --new to a name about to hook in\n", string(rout), "XINFO GROUPS on a missing stream is no hook")
	assert.True(t, strings.HasPrefix(bus("send", "--as", "alpha", "--to", "beta", "three", "3"), "beta "), "a name with the group takes a send without --new")
	assert.Regexp(t, `^WHO OK present=2\nalpha\t\d+[hms0-9]*\tplanted\nbeta\t`, bus("who"), "the planted keys show as present")
	unhook(t, c, "alpha")
	unhook(t, c, "beta")
	assert.Equal(t, "PENDING OK waiting=3\n", bus("pending", "--as", "beta"), "after its hook ended: what a failed wake left")
	notIn := exec.Command(bin, "pending", "--as", "nobody")
	notIn.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
	nout, nerr := notIn.CombinedOutput()
	assert.Error(t, nerr)
	assert.Equal(t, "nova-bus pending: nobody is not hooked in, and no hook has ever held it; run: nova-bus who\n", string(nout))
	assert.Equal(t, "WHO OK present=0\n", bus("who"))

	h := startHook(t, bin, addr)
	h.next(t)
	h.next(t)
	require.Eventually(t, func() bool { return bus("pending", "--as", "beta") == "PENDING OK waiting=0\n" }, wait, 20*time.Millisecond)
	assert.Regexp(t, `^WHO OK present=1\nbeta\t\d+s\t[0-9a-f]{32}\n$`, bus("who"))
	ttl, err := c.TTL(ctx, "bus:presence:beta").Result()
	require.NoError(t, err)
	assert.True(t, ttl > 0 && ttl <= presenceTTL, ttl)
	second := exec.Command(bin, "hook", "--as", "beta")
	second.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
	out, _ := second.CombinedOutput() // ignored: the exit status is the assertion below
	assert.Equal(t, 1, second.ProcessState.ExitCode(), string(out))
	assert.Regexp(t, `^HOOK WAIT name=beta held_since=\S+Z ttl=30s budget=40s\n`, string(out))
	assert.Contains(t, string(out), "name already hooked: beta after 40s", "after 40 s of the first hook refreshing")
	assert.Regexp(t, `^WHO OK present=1\nbeta\t\d+s\t[0-9a-f]{32}\n$`, bus("who"), "the first hook's presence is untouched")
	stopped := time.Now()
	require.NoError(t, h.cmd.Process.Signal(syscall.SIGTERM))
	require.NoError(t, h.cmd.Wait(), "a clean exit")
	assert.Less(t, time.Since(stopped), 5*time.Second, "a blocked read does not hold up the exit")
	assert.Equal(t, "WHO OK present=0\n", bus("who"), "a clean exit deletes presence")

	k := startHook(t, bin, addr)
	require.Eventually(t, func() bool { return bus("who") != "WHO OK present=0\n" }, wait, 20*time.Millisecond)
	k.kill()
	assert.Regexp(t, `^WHO OK present=1\nbeta\t`, bus("who"), "a crashed hook stays present until the TTL")
	ttl, err = c.TTL(ctx, "bus:presence:beta").Result()
	require.NoError(t, err)
	assert.True(t, ttl > 0 && ttl <= presenceTTL, "and then lapses: %v", ttl)

	require.NoError(t, c.XAdd(ctx, &redis.XAddArgs{Stream: "bus:presence:zeta", Values: []string{"k", "v"}}).Err())
	assert.Regexp(t, `^WHO OK present=2\nbeta\t\d+s\t[0-9a-f]{32}\nzeta\t\?\n$`, bus("who"), "a key that is not a string is shown, not fatal")
}

// TestHookOnAClosedPipe is hook | true: the reader is gone before the first
// line; the poll after the first read sees it, or the write fails with EPIPE
// (SIGPIPE ignored); either way the hook releases its presence and exits 1,
// leaving the message pending.
func TestHookOnAClosedPipe(t *testing.T) {
	t.Parallel()
	addr := startRedis(t)
	bin := filepath.Join(t.TempDir(), "nova-bus")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	require.NoError(t, build.Run())
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = c.Close() }) // ignored: closing a test client
	env := append(os.Environ(), "NOVA_BUS_REDIS="+addr)
	hookIn(t, c, "alpha")
	send := exec.Command(bin, "send", "--as", "alpha", "--to", "beta", "--new", "one", "1")
	send.Env = env
	out, err := send.CombinedOutput()
	require.NoError(t, err, string(out))

	r, w, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, r.Close())
	var stderr strings.Builder
	hook := exec.Command(bin, "hook", "--as", "beta")
	hook.Env, hook.Stdout, hook.Stderr = env, w, &stderr
	err = hook.Run()
	require.NoError(t, w.Close())
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 1, exit.ExitCode(), "exit 1, not killed by SIGPIPE: %s", stderr.String())
	assert.Regexp(t, "broken pipe|its reader is gone", stderr.String())
	n, err := c.Exists(ctx, "bus:presence:beta").Result()
	require.NoError(t, err)
	assert.Zero(t, n, "presence released")
	n, err = c.XLen(ctx, "bus:beta").Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "the message was not printed, so not acked: it waits")
}

// TestHookEndsWhenItsReaderGoes: a running hook whose reader (the Monitor,
// the session) goes away ends within seconds, exit 1, and frees the name,
// without a message to write.
func TestHookEndsWhenItsReaderGoes(t *testing.T) {
	t.Parallel()
	addr := startRedis(t)
	bin := buildBus(t)
	r, w, err := os.Pipe()
	require.NoError(t, err)
	errR, errW, err := os.Pipe()
	require.NoError(t, err)
	hook := exec.Command(bin, "hook", "--as", "beta")
	hook.Env, hook.Stdout, hook.Stderr = append(os.Environ(), "NOVA_BUS_REDIS="+addr), w, errW
	require.NoError(t, hook.Start())
	require.NoError(t, w.Close())
	require.NoError(t, errW.Close())
	lines := bufio.NewScanner(errR)
	for lines.Scan() && !strings.HasPrefix(lines.Text(), "HOOK OK ") {
	}
	start := time.Now()
	require.NoError(t, r.Close()) // the reader goes
	var rest strings.Builder
	for lines.Scan() {
		rest.WriteString(lines.Text() + "\n")
	}
	err = hook.Wait()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 1, exit.ExitCode())
	assert.Contains(t, rest.String(), "stdout closed: its reader is gone")
	assert.Less(t, time.Since(start), 5*time.Second, "seen within a read")
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = c.Close() }) // ignored: closing a test client
	n, err := c.Exists(context.Background(), "bus:presence:beta").Result()
	require.NoError(t, err)
	assert.Zero(t, n, "presence released")
}

// TestNamedACLUser: a server whose default user is off and whose bus user
// may touch only bus:* keys, with the command set the spec suggests. With NOVA_BUS_USER every verb works; without it
// the login is refused.
func TestNamedACLUser(t *testing.T) {
	t.Parallel()
	addr := startRedis(t, "--user", "bus", "on", ">secret", "~bus:*", "+@stream", "+@string", "+@keyspace", "+eval", "+evalsha", "+@connection", "-@dangerous", "--user", "default", "off")
	bin := filepath.Join(t.TempDir(), "nova-bus")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	require.NoError(t, build.Run())
	env := append(os.Environ(), "NOVA_BUS_REDIS="+addr, "NOVA_BUS_PASSWORD=secret")
	bus := func(user string, args ...string) (int, string, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = append(env, "NOVA_BUS_USER="+user)
		var so, se strings.Builder
		cmd.Stdout, cmd.Stderr = &so, &se
		_ = cmd.Run() // the exit code is the result
		return cmd.ProcessState.ExitCode(), so.String(), se.String()
	}
	ac := redis.NewClient(&redis.Options{Addr: addr, Username: "bus", Password: "secret"})
	t.Cleanup(func() { _ = ac.Close() }) // ignored: closing a test client
	hookIn(t, ac, "alpha")
	hookIn(t, ac, "beta")
	code, _, errOut := bus("", "send", "--as", "alpha", "--to", "beta", "--new", "s", "b")
	assert.Equal(t, 1, code, "the default user is off")
	assert.Contains(t, errOut, "SEND FAILED to beta")
	code, out, errOut := bus("bus", "send", "--as", "alpha", "--to", "beta", "--new", "s", "b")
	require.Equal(t, 0, code, errOut)
	assert.Regexp(t, `^beta \d+-\d+\n$`, out)
	_, out, _ = bus("bus", "pending", "--as", "beta")
	assert.Equal(t, "PENDING OK waiting=1\n", out)
	unhook(t, ac, "alpha")
	unhook(t, ac, "beta") // the hook claims beta itself

	cmd := exec.Command(bin, "hook", "--as", "beta")
	cmd.Env = append(env, "NOVA_BUS_USER=bus")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) // ignored: may already be gone
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(line, "\talpha\t-\ts\tb\n"), line)
	_, out, _ = bus("bus", "who")
	assert.Regexp(t, `^WHO OK present=1\nbeta\t`, out, "presence, claim and scan all work as the bus user")
}

// hookIn plants name's presence through c, as a hook of its own would: a verb
// that acts as name runs only while it is hooked in. unhook removes it.
func hookIn(t *testing.T, c *redis.Client, name string) {
	t.Helper()
	require.NoError(t, c.Set(context.Background(), "bus:presence:"+name, "2026-11-05T12:00:00Z\tplanted", time.Minute).Err())
}

func unhook(t *testing.T, c *redis.Client, name string) {
	t.Helper()
	require.NoError(t, c.Del(context.Background(), "bus:presence:"+name).Err())
}

func buildBus(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "nova-bus")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	require.NoError(t, build.Run())
	return bin
}

// TestFunctionalExecRunsForAFieldItsEnvironmentCannotHold runs a real sh for
// a body with a NUL byte and one of 3 MiB: each command starts, with
// NOVA_BUS_BODY empty and the whole line on its stdin. All four fields at
// maxEnvField bytes arrive in the environment: the bound fits this platform.
func TestFunctionalExecRunsForAFieldItsEnvironmentCannotHold(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	most := strings.Repeat("x", maxEnvField)
	for _, tc := range []struct{ from, re, subject, body, check string }{
		{"alpha", "", "s", "a\x00b", `test -z "$NOVA_BUS_BODY"`},
		{"alpha", "", "s", strings.Repeat("x", 3<<20), `test -z "$NOVA_BUS_BODY"`},
		{most, most, most, most, `test ${#NOVA_BUS_FROM}${#NOVA_BUS_RE}${#NOVA_BUS_SUBJECT}${#NOVA_BUS_BODY} = ` + strings.Repeat(strconv.Itoa(maxEnvField), 4)},
	} {
		m := Msg{ID: "7-0", Fields: map[string]string{"from": tc.from, "re": tc.re, "subject": tc.subject, "body": tc.body}}
		e := execWake{command: tc.check + ` && test $(wc -c) -eq ` + strconv.Itoa(len(line(m))), s: sys{shell: realShell}}
		assert.NoError(t, e.wake(ctx, m), "a body of %d bytes", len(tc.body))
	}
}

// TestClaudeHookOnDevNull: a hook whose stdout is /dev/null (exec's nil
// Stdout, as `>&-` gets from the Go runtime) is refused before it reads.
func TestClaudeHookOnDevNull(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(buildBus(t), "hook", "--as", "beta")
	cmd.Env = append(os.Environ(), "NOVA_BUS_REDIS=127.0.0.1:1")
	var errOut strings.Builder
	cmd.Stderr = &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 2, exit.ExitCode())
	assert.Equal(t, "nova-bus hook: stdout is /dev/null, nothing would read the messages; run: nova-bus hook -h\n", errOut.String())
}

// TestFunctionalNexusNames runs a hook as nexus/alice against a real Redis
// with a binary whose server mark is a test file (linked in, as no caller can
// set it): refused without --nexus-server (exit 2) and without the mark (exit
// 1); with both it hooks in under the raw keys, who lists it, a plain name
// sends to it, and it answers.
func TestFunctionalNexusNames(t *testing.T) {
	t.Parallel()
	addr := startRedis(t)
	dir := filepath.Join(t.TempDir(), "nova-bus")
	require.NoError(t, os.Mkdir(dir, 0o700))
	mark := filepath.Join(dir, "nexus-server")
	bin := filepath.Join(t.TempDir(), "nova-bus")
	build := exec.Command("go", "build", "-ldflags", "-X main.serverMarkPath="+mark, "-o", bin, ".")
	build.Stderr = os.Stderr
	require.NoError(t, build.Run())
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = c.Close() }) // ignored: closing a test client
	bus := func(want int, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
		out, _ := cmd.CombinedOutput() // ignored: the exit status is the assertion
		require.Equal(t, want, cmd.ProcessState.ExitCode(), string(out))
		return string(out)
	}

	assert.Contains(t, bus(2, "hook", "--as", "nexus/alice"), "nexus/alice is a Nexus name, and only the Nexus server acts as one")
	assert.Contains(t, bus(1, "hook", "--as", "nexus/alice", "--nexus-server"), "--nexus-server refused: only the Nexus server holds it, and this process cannot read its mark: open "+mark+": no such file or directory")
	assert.Equal(t, "WHO OK present=0\n", bus(0, "who"), "nothing claimed by a refusal")
	require.NoError(t, os.WriteFile(mark, nil, 0o600))

	cmd := exec.Command(bin, "hook", "--as", "nexus/alice", "--nexus-server")
	cmd.Env = append(os.Environ(), "NOVA_BUS_REDIS="+addr)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	h := &hookProc{cmd: cmd, lines: make(chan string, 16)}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			h.lines <- sc.Text()
		}
		close(h.lines)
	}()
	t.Cleanup(h.kill)
	require.Eventually(t, func() bool { return bus(0, "who") != "WHO OK present=0\n" }, wait, 20*time.Millisecond)
	assert.Regexp(t, `^WHO OK present=1\nnexus/alice\t\d+s\t[0-9a-f]{32}\n$`, bus(0, "who"))
	n, err := c.Exists(ctx, "bus:presence:nexus/alice", "bus:nexus/alice").Result()
	require.NoError(t, err)
	assert.Equal(t, int64(2), n, "the raw name in both keys")

	hookIn(t, c, "alpha")
	assert.True(t, strings.HasPrefix(bus(0, "send", "--as", "alpha", "--to", "nexus/alice", "hi", "there"), "nexus/alice "))
	assert.Regexp(t, `^\d+-\d+\talpha\t-\thi\tthere$`, h.next(t))
	assert.Contains(t, bus(2, "send", "--as", "nexus/alice", "--to", "alpha", "--new", "s", "b"), "only the Nexus server acts as one")
	assert.True(t, strings.HasPrefix(bus(0, "send", "--as", "nexus/alice", "--nexus-server", "--to", "alpha", "--new", "re", "ok"), "alpha "))
	got, err := c.XRange(ctx, "bus:alpha", "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "nexus/alice", got[0].Values["from"])
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	require.NoError(t, cmd.Wait())
	assert.Equal(t, int64(0), c.Exists(ctx, "bus:presence:nexus/alice").Val(), "released on a clean exit")
}

// TestFunctionalPoisonedEntryIsDropped plants, as the fleet's bus login can,
// an entry whose re the Nexus server refuses, ahead of an honest message, and
// runs a hook whose --exec stands in for the server's bus-deliver (exit 1 on
// an re that is not - or a stream id). The poisoned entry is dropped as HOOK
// BAD, recorded and deleted; the honest one is delivered; a restarted hook
// replays nothing and delivers the next; nova-bus dropped lists the record.
// Before the fix the hook ended on the entry and every restart read it first.
func TestFunctionalPoisonedEntryIsDropped(t *testing.T) {
	t.Parallel()
	addr := startRedis(t, "--user", "bus", "on", ">secret", "~bus:*", "+@stream", "+@string", "+@keyspace", "+@transaction", "+eval", "+evalsha", "+@connection", "-@dangerous", "--user", "default", "off")
	bin := buildBus(t)
	got := filepath.Join(t.TempDir(), "delivered")
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{Addr: addr, Username: "bus", Password: "secret"})
	t.Cleanup(func() { _ = c.Close() }) // ignored: closing a test client
	env := append(os.Environ(), "NOVA_BUS_REDIS="+addr, "NOVA_BUS_USER=bus", "NOVA_BUS_PASSWORD=secret")
	// named as the server's, so the hook applies the delivery rule too
	deliver := `awk -F '\t' '$3 != "-" && $3 !~ /^[0-9]+-[0-9]+$/ { bad = 1 } { print >> "` + got + `" } END { exit bad }' # stands in for the server's bus-deliver here`
	start := func() *hookProc {
		t.Helper()
		cmd := exec.Command(bin, "hook", "--as", "beta", "--exec", deliver)
		cmd.Env = env
		out, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		h := &hookProc{cmd: cmd, lines: make(chan string, 16)}
		go func() {
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				h.lines <- sc.Text()
			}
			close(h.lines)
		}()
		t.Cleanup(h.kill)
		return h
	}
	send := func(subject string) string {
		t.Helper()
		cmd := exec.Command(bin, "send", "--as", "alpha", "--to", "beta", "--new", subject, "body")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.Fields(string(out))[1]
	}

	hookIn(t, c, "alpha")
	poison, err := c.XAdd(ctx, &redis.XAddArgs{Stream: "bus:beta", Values: []string{"from", "rowan", "to", "beta", "subject", "hi", "body", "x", "re", "not-an-id"}}).Result()
	require.NoError(t, err)
	latin1, err := c.XAdd(ctx, &redis.XAddArgs{Stream: "bus:beta", Values: []string{"from", "rowan", "to", "beta", "subject", "caf\xe9", "body", "x", "re", ""}}).Result()
	require.NoError(t, err)
	deal := send("DEAL")
	first := start()
	assert.Equal(t, "HOOK BAD id="+poison+" invalid=re", first.next(t))
	assert.Equal(t, "HOOK BAD id="+latin1+" invalid=subject", first.next(t), "the server's delivery rule: not UTF-8")
	assert.Equal(t, "HOOK EXEC OK id="+deal, first.next(t), "the honest message behind it is delivered")
	require.Eventually(t, func() bool { n, err := c.XLen(ctx, "bus:beta").Result(); return err == nil && n == 0 }, wait, 20*time.Millisecond, "both acked and deleted")
	first.kill()

	second := start()
	next := send("next")
	assert.Equal(t, "HOOK EXEC OK id="+next, second.next(t), "a restart replays nothing")
	b, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, deal+"\talpha\t-\tDEAL\tbody\n"+next+"\talpha\t-\tnext\tbody\n", string(b), "the poisoned line never reached the command")

	cmd := exec.Command(bin, "dropped")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Regexp(t, `^DROPPED OK count=2 since=\S+\n\d+-\d+\tbeta\t`+poison+`\tinvalid=re\t[^\t]*\tre is not a message id of at most 64 bytes\trowan\n\d+-\d+\tbeta\t`+latin1+`\tinvalid=subject\t[^\t]*\tthe subject is not UTF-8 text\trowan\n$`, string(out))
}

// TestFunctionalServiceReadsThePasswordAtStart installs a unit with the real
// program against a stand-in systemctl that runs the unit's ExecStart as a
// shell would: the hook logs in with the password --password-from supplies,
// and the unit file does not hold it.
func TestFunctionalServiceReadsThePasswordAtStart(t *testing.T) {
	t.Parallel()
	addr := startRedis(t, "--user", "bus", "on", ">functional-secret", "~bus:*", "+@stream", "+@string", "+@keyspace", "+@transaction", "+eval", "+evalsha", "+@connection", "-@dangerous", "--user", "default", "off")
	bin, dir := buildBus(t), t.TempDir()
	home, tools := filepath.Join(dir, "home"), filepath.Join(dir, "tools")
	require.NoError(t, os.MkdirAll(home, 0o700))
	require.NoError(t, os.MkdirAll(tools, 0o700))
	script := func(name, text string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+text), 0o700))
	}
	script("store", `[ "$1" = exec ] && [ "$2" = -- ] || exit 9
shift 2
NOVA_BUS_PASSWORD=functional-secret exec "$@"
`)
	script("run-unit", `unset NOVA_BUS_PASSWORD
exec "$@"
`)
	s, _ := serviceSys(t, "linux", &mgr{})
	s.home, s.exe, s.shell = home, bin, realShell
	u := unitFor(s, "beta")
	var hook *exec.Cmd
	s.exec = func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
		if args[1] != "restart" {
			return nil, nil
		}
		b, err := os.ReadFile(u.path)
		require.NoError(t, err)
		var words []string
		env := []string{"HOME=" + home}
		for _, l := range strings.Split(string(b), "\n") {
			if e, ok := strings.CutPrefix(l, "ExecStart="); ok {
				for _, w := range strings.Split(strings.Trim(e, `"`), `" "`) {
					words = append(words, strings.NewReplacer(`\"`, `"`, "$$", "$", `\\`, `\`).Replace(w))
				}
			} else if e, ok := strings.CutPrefix(l, "Environment="); ok {
				env = append(env, strings.Trim(e, `"`))
			}
		}
		log, err := os.OpenFile(u.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		hook = exec.Command(filepath.Join(tools, "run-unit"), words...)
		hook.Env, hook.Stdout, hook.Stderr = env, log, log
		err = hook.Start()
		_ = log.Close() // the child has its own
		return nil, err
	}
	env := map[string]string{"NOVA_BUS_REDIS": addr, "NOVA_BUS_USER": "bus", "NOVA_BUS_PASSWORD": "functional-secret", "PATH": tools + ":" + os.Getenv("PATH")}
	var out, errOut strings.Builder
	code := run(context.Background(), []string{"hook", "--as", "beta", "--exec", "true", "--service", "--password-from", "store exec --"},
		func(k string) string { return env[k] }, strings.NewReader(""), &out, &errOut, dialRedis, realClock{}, s)
	require.NotNil(t, hook, errOut.String())
	t.Cleanup(func() { _ = hook.Process.Kill(); _ = hook.Wait() }) // ignored: the hook is ours and disposable
	log, _ := os.ReadFile(u.log)                                   // ignored: absent, the code below says so
	require.Equal(t, 0, code, errOut.String()+string(log))
	assert.Contains(t, out.String(), "HOOK SERVICE OK name=beta ")
	b, err := os.ReadFile(u.path)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "functional-secret")
}

// TestFunctionalCompressedRolloutIsUnpacked reads a rollout the real zstd
// compressed.
func TestFunctionalCompressedRolloutIsUnpacked(t *testing.T) {
	t.Parallel()
	bin, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("zstd not on PATH")
	}
	c, _, f, rollout := codexSetup(t, rolloutMeta+rolloutTurn+rolloutComplete, time.Minute)
	c.s.exec, c.s.look = realExec, exec.LookPath
	out, err := exec.Command(bin, "-q", "--rm", rollout).CombinedOutput()
	require.NoError(t, err, string(out))
	then := f.clock.Add(-time.Minute)
	require.NoError(t, os.Chtimes(rollout+".zst", then, then))
	size, why := c.busy()
	assert.Empty(t, why)
	assert.Equal(t, int64(len(rolloutMeta+rolloutTurn+rolloutComplete)), size)
}
