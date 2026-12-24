package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fake is an in-memory store and clock: per stream, the entries, how many the
// group has been handed, and the handed-but-unacked ids; the presence keys
// with their deadlines on the fake clock. A read for new entries hands one at
// a time and moves the clock on by step. When there are none it lets quiet
// reads time out, each moving the clock on by its block, then calls idle (the
// test stops the hook). Like the real client, it refuses a done context.
type fake struct {
	entries   map[string][]Msg
	delivered map[string]int
	pending   map[string][]string
	failAck   int // fail this many acks, then succeed
	failRead  int // hand this many entries and then lose the reply
	idle      func()
	onWrite   func() // after each line is written
	onRead    func() // after each quiet read
	quiet     int    // quiet reads to time out before idle
	step      time.Duration
	clock     time.Time
	blocks    []time.Duration
	afters    []time.Duration
	presence  map[string]string
	deadline  map[string]time.Time
	claims    []time.Time // the clock at each successful Claim
	takeovers []time.Time // the clock at each successful TakeOver
	down      int         // fail this many Add, Count and Presence calls: refused
	log       []string    // the order of writes to stdout and acks
	groups    map[string]bool
	strict    bool // Hooked answers from groups
	gone      int  // reads after which stdout's reader is gone (0: never)
	reads     int
	drops     []Msg // bus:dropped:log, ids on the fake clock
	failDrop  error // Drop's answer when set
}

// outGone is the fake's poll of stdout: its reader is gone after gone reads.
func (f *fake) outGone() bool { return f.gone > 0 && f.reads >= f.gone }

var t0 = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

const testValue = "2026-11-05T12:00:00Z\ttoken"

func newFake() *fake {
	return &fake{entries: map[string][]Msg{}, delivered: map[string]int{}, pending: map[string][]string{},
		clock: t0, presence: map[string]string{}, deadline: map[string]time.Time{}, idle: func() {}}
}

func (f *fake) Now() time.Time { return f.clock }

func (f *fake) After(d time.Duration) <-chan time.Time {
	f.afters = append(f.afters, d)
	f.clock = f.clock.Add(d)
	c := make(chan time.Time, 1)
	c <- f.clock
	return c
}

func (f *fake) Add(_ context.Context, stream string, fields map[string]string) (string, error) {
	if f.isDown() {
		return "", errRefused
	}
	id := fmt.Sprintf("%d-0", len(f.entries[stream])+1)
	copied := map[string]string{}
	for k, v := range fields {
		copied[k] = v
	}
	f.entries[stream] = append(f.entries[stream], Msg{ID: id, Fields: copied})
	return id, nil
}

func (f *fake) Group(_ context.Context, stream string) error {
	if f.groups == nil {
		f.groups = map[string]bool{}
	}
	f.groups[stream] = true
	return nil
}

// Hooked is true for every stream unless strict, so a test's sends need no
// hook first; the refusal has its own test.
func (f *fake) Hooked(_ context.Context, stream string) (bool, error) {
	if f.isDown() {
		return false, errRefused
	}
	return !f.strict || f.groups[stream], nil
}

func (f *fake) find(stream, id string) Msg {
	for _, m := range f.entries[stream] {
		if m.ID == id {
			return m
		}
	}
	panic("no entry " + id)
}

func (f *fake) Read(ctx context.Context, stream string, pending bool, block time.Duration) ([]Msg, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if pending {
		var out []Msg
		for _, id := range f.pending[stream] {
			out = append(out, f.find(stream, id))
		}
		return out, nil
	}
	f.blocks = append(f.blocks, block)
	f.reads++
	fresh := f.entries[stream][f.delivered[stream]:]
	if len(fresh) == 0 {
		if f.quiet > 0 {
			f.quiet--
			f.clock = f.clock.Add(block)
			if f.onRead != nil {
				f.onRead()
			}
			return nil, nil
		}
		f.idle()
		return nil, ctx.Err()
	}
	f.clock = f.clock.Add(f.step)
	f.delivered[stream]++
	f.pending[stream] = append(f.pending[stream], fresh[0].ID)
	if f.failRead > 0 {
		f.failRead--
		return nil, io.EOF
	}
	return fresh[:1], nil
}

func (f *fake) Waiting(_ context.Context, stream string) ([]Msg, error) {
	var out []Msg
	for _, id := range f.pending[stream] {
		out = append(out, f.find(stream, id))
	}
	return append(out, f.entries[stream][f.delivered[stream]:]...), nil
}

var errRefused = errors.New("dial tcp 127.0.0.1:1: connect: connection refused")

func (f *fake) isDown() bool {
	f.down--
	return f.down >= 0
}

func (f *fake) Count(ctx context.Context, stream string) (int64, error) {
	if f.isDown() {
		return 0, errRefused
	}
	w, err := f.Waiting(ctx, stream)
	return int64(len(w)), err
}

func (f *fake) live(name string) bool {
	_, ok := f.presence[name]
	return ok && f.clock.Before(f.deadline[name])
}

func (f *fake) Claim(ctx context.Context, name, value string, ttl time.Duration) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if f.live(name) && f.presence[name] != value {
		return f.presence[name], nil
	}
	f.presence[name], f.deadline[name] = value, f.clock.Add(ttl)
	f.claims = append(f.claims, f.clock)
	return "", nil
}

// claim is Claim for a test's setup: it must succeed.
func (f *fake) claim(t *testing.T, name, value string, ttl time.Duration) {
	t.Helper()
	held, err := f.Claim(context.Background(), name, value, ttl)
	require.NoError(t, err)
	require.Empty(t, held)
}

// TakeOver is the take-over script: set the key only if it is absent or
// still holds dead (or already value).
func (f *fake) TakeOver(ctx context.Context, name, dead, value string, ttl time.Duration) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if f.live(name) && f.presence[name] != dead && f.presence[name] != value {
		return f.presence[name], nil
	}
	f.presence[name], f.deadline[name] = value, f.clock.Add(ttl)
	f.takeovers = append(f.takeovers, f.clock)
	return "", nil
}

func (f *fake) Release(ctx context.Context, name, value string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if f.live(name) && f.presence[name] == value {
		delete(f.presence, name)
	}
	return nil
}

// Presence leaves out keys past their deadline, as Redis expiry does.
func (f *fake) Presence(context.Context) (map[string]string, error) {
	if f.isDown() {
		return nil, errRefused
	}
	out := map[string]string{}
	for n, v := range f.presence {
		if f.live(n) {
			out[n] = v
		}
	}
	return out, nil
}

func (f *fake) Ack(ctx context.Context, stream, id string) (int64, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	f.log = append(f.log, "ack "+id)
	if f.failAck > 0 {
		f.failAck--
		return 0, errors.New("connection reset")
	}
	p := f.pending[stream]
	for i, x := range p {
		if x == id {
			f.pending[stream] = append(p[:i:i], p[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

// Drop records the entry on the fake clock's millisecond, as XADD * does.
func (f *fake) Drop(ctx context.Context, fields map[string]string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.log = append(f.log, "drop "+fields["id"])
	if f.failDrop != nil {
		return f.failDrop
	}
	f.drops = append(f.drops, Msg{ID: fmt.Sprintf("%d-%d", f.clock.UnixMilli(), len(f.drops)), Fields: fields})
	return nil
}

func (f *fake) Dropped(_ context.Context, since time.Time) ([]Msg, error) {
	if f.isDown() {
		return nil, errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	}
	var out []Msg
	for _, m := range f.drops {
		ms, _, _ := strings.Cut(m.ID, "-")
		if n, _ := strconv.ParseInt(ms, 10, 64); n >= since.UnixMilli() { // ignored: the fake writes digits
			out = append(out, m)
		}
	}
	return out, nil
}

const testAddr = "127.0.0.1:1"

var testEnv = map[string]string{"NOVA_BUS_REDIS": testAddr}

func call(t *testing.T, f *fake, env map[string]string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	dial := func(string, string, string) Store { return f }
	code := run(context.Background(), args, func(k string) string { return env[k] }, strings.NewReader(stdin), &out, &errOut, dial, f, sys{})
	return code, out.String(), errOut.String()
}

// runHookOnce runs hook until the store has nothing new, returning its output.
func runHookOnce(t *testing.T, f *fake, name string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	var out bytes.Buffer
	err := hook(ctx, f, name, testValue, f, &logWriter{&out, f}, io.Discard, func(int64) {}, nil, f.outGone, owner{})
	cancel()
	return out.String(), err
}

// logWriter records each write in the fake's log, so a test sees whether a
// line was written before its ack.
type logWriter struct {
	w io.Writer
	f *fake
}

func (l *logWriter) Write(p []byte) (int, error) {
	l.f.log = append(l.f.log, "print "+strings.SplitN(string(p), "\t", 2)[0])
	n, err := l.w.Write(p)
	if l.f.onWrite != nil {
		l.f.onWrite()
	}
	return n, err
}

// hookedIn plants name's presence, as a hook of its own would, for a day of
// the fake clock: a verb that acts as name runs only while it is hooked in.
func hookedIn(t *testing.T, f *fake, name string) {
	t.Helper()
	if !f.live(name) { // planted, not claimed: the claims a test counts are the hook's own
		f.presence[name], f.deadline[name] = "2026-11-05T11:00:00Z", f.clock.Add(24*time.Hour)
	}
}

func send(t *testing.T, f *fake, subject, body string) {
	t.Helper()
	hookedIn(t, f, "alpha")
	code, _, errOut := call(t, f, testEnv, "", "send", "--as", "alpha", "--to", "beta", subject, body)
	require.Equal(t, 0, code, errOut)
}

func TestSendToTwoNames(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "alpha")
	code, out, errOut := call(t, f, testEnv, "", "send", "--as", "alpha", "--to", "beta,gamma", "--re", "9-0", "hello", "the body")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "beta 1-0\ngamma 1-0\n", out)
	for _, s := range []string{"bus:beta", "bus:gamma"} {
		require.Len(t, f.entries[s], 1, s)
		assert.Equal(t, map[string]string{"from": "alpha", "to": "beta,gamma", "subject": "hello", "body": "the body", "re": "9-0"}, f.entries[s][0].Fields, s)
	}
}

func TestSendBodyFromStdin(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "delta")
	code, _, errOut := call(t, f, testEnv, "from stdin\n\n", "send", "--as", "delta", "--to", "beta", "s", "-")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "from stdin\n", f.entries["bus:beta"][0].Fields["body"], "exactly one trailing newline trimmed")
}

// A body is text: one holding a NUL byte is refused in one line and nothing
// is sent.
func TestSendRefusesABodyWithANUL(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "delta")
	code, out, errOut := call(t, f, testEnv, "a\x00b\n", "send", "--as", "delta", "--to", "beta", "s", "-")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Equal(t, "nova-bus send: the body holds a NUL byte, and a body is text: encode binary data (base64, say) and send that; run: nova-bus send -h\n", errOut)
	assert.Empty(t, f.entries, "a refused send writes nothing")
}

func TestHookPrintsPendingThenNew(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	_, err := f.Read(context.Background(), "bus:beta", false, time.Second) // handed to an earlier hook, never acked
	require.NoError(t, err)
	hookedIn(t, f, "b")
	code, _, errOut := call(t, f, testEnv, "", "send", "--as", "b", "--to", "beta", "--re", "1-0", "two", "2")
	require.Equal(t, 0, code, errOut)
	out, _ := runHookOnce(t, f, "beta")
	assert.Equal(t, "1-0\talpha\t-\tone\t1\n2-0\tb\t1-0\ttwo\t2\n", out)
	assert.Empty(t, f.pending["bus:beta"])
}

func TestRestartResumesWithoutReprintingAcked(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	send(t, f, "two", "2")
	first, _ := runHookOnce(t, f, "beta")
	send(t, f, "three", "3")
	second, _ := runHookOnce(t, f, "beta")
	assert.Equal(t, 2, strings.Count(first, "\n"), first)
	assert.Equal(t, "3-0\talpha\t-\tthree\t3\n", second)
}

func TestCrashBetweenPrintAndAckPrintsAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	f.failAck = 1
	first, err := runHookOnce(t, f, "beta")
	require.Error(t, err)
	assert.Equal(t, "1-0\talpha\t-\tone\t1\n", first)
	second, _ := runHookOnce(t, f, "beta")
	assert.Equal(t, first, second, "at-least-once: the unacked line is printed again")
}

func TestBodyNewlinesEscaped(t *testing.T) {
	t.Parallel()
	got := line(Msg{ID: "1-0", Fields: map[string]string{"from": "a", "subject": "s\tt", "body": "x\ny\r\\z"}})
	assert.Equal(t, "1-0\ta\t-\ts\\tt\tx\\ny\\r\\\\z\n", got)
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"missing everything", map[string]string{}, []string{"send"}, "nova-bus send: missing --as <name>, --to <name>, <subject> <body>, NOVA_BUS_REDIS (host:port); run: nova-bus send -h\n"},
		{"missing NOVA_BUS_REDIS", map[string]string{}, []string{"hook", "--as", "beta"}, "nova-bus hook: missing NOVA_BUS_REDIS (host:port); run: nova-bus hook -h\n"},
		{"send without --as", testEnv, []string{"send", "--to", "beta", "s", "b"}, "nova-bus send: missing --as <name>; run: nova-bus send -h\n"},
		{"hook without --as", testEnv, []string{"hook"}, "nova-bus hook: missing --as <name>; run: nova-bus hook -h\n"},
		{"re of -", testEnv, []string{"send", "--as", "a", "--to", "beta", "--re", "-", "s", "b"}, `--re "-" is not a message id`},
		{"send without a body", testEnv, []string{"send", "--as", "a", "--to", "beta", "s"}, "missing <body>;"},
		{"send with three arguments", testEnv, []string{"send", "--as", "a", "--to", "beta", "s", "b", "c"}, "not 3 arguments"},
		{"send without --to", testEnv, []string{"send", "--as", "a", "s", "b"}, "missing --to <name>;"},
		{"empty name", testEnv, []string{"send", "--as", "a", "--to", "a,,b", "s", "b"}, "empty name"},
		{"unknown verb", testEnv, []string{"peek"}, "nova-bus: unknown verb \"peek\"; verbs: send, hook, who, pending, dropped, show, help; run: nova-bus help\n"},
		{"delete is not a verb", testEnv, []string{"delete", "--as", "beta"}, "unknown verb \"delete\""},
		{"help for an unknown verb", testEnv, []string{"help", "delete"}, "unknown verb \"delete\""},
		{"unknown flag", testEnv, []string{"hook", "--as", "beta", "--nope"}, "nova-bus hook: unknown flag --nope; run: nova-bus hook -h\n"},
		{"flag without a value", testEnv, []string{"hook", "--as"}, "nova-bus hook: --as needs a value; run: nova-bus hook -h\n"},
		{"bad bool", testEnv, []string{"pending", "--as", "b", "--list=x"}, "nova-bus pending: bad value for --list; run: nova-bus pending -h\n"},
		{"colon in a name", testEnv, []string{"send", "--as", "a", "--to", "presence:x", "s", "b"}, `bad name "presence:x"`},
		{"space in a name", testEnv, []string{"hook", "--as", "a b"}, `bad name "a b"`},
		{"control char in --as", testEnv, []string{"send", "--as", "a\x01", "--to", "b", "s", "b"}, `bad name "a\x01"`},
		{"re not an id", testEnv, []string{"send", "--as", "a", "--to", "b", "--re", "hello", "s", "b"}, `--re "hello" is not a message id`},
		{"re half an id", testEnv, []string{"send", "--as", "a", "--to", "b", "--re", "12-", "s", "b"}, "is not a message id"},
		{"user without password", map[string]string{"NOVA_BUS_REDIS": testAddr, "NOVA_BUS_USER": "bus"}, []string{"who"},
			"nova-bus who: NOVA_BUS_USER is set but NOVA_BUS_PASSWORD is empty: a named user needs its password; run: nova-bus who -h\n"},
		{"empty subject", testEnv, []string{"send", "--as", "a", "--to", "b", " ", "b"}, "nova-bus send: empty subject; run: nova-bus send -h\n"},
		{"hook with --to", testEnv, []string{"hook", "--as", "beta", "--to", "x"}, "nova-bus hook: unknown flag --to; run: nova-bus hook -h\n"},
		{"who with --as", testEnv, []string{"who", "--as", "beta"}, "unknown flag --as"},
		{"pending without --as", testEnv, []string{"pending"}, "missing --as <name>"},
		{"pending with an argument", testEnv, []string{"pending", "--as", "beta", "x"}, "pending takes no arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			code, out, errOut := call(t, f, tc.env, "", tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Contains(t, errOut, tc.want)
			assert.Equal(t, 1, strings.Count(errOut, "\n"), "one line")
			assert.NotContains(t, errOut, "flag provided", "no flag-package text")
			assert.Empty(t, f.entries, "a refused send writes nothing")
		})
	}
}

// failingAdd is a store whose XADD fails for one name.
type failingAdd struct{ *fake }

func (f failingAdd) Add(ctx context.Context, stream string, fields map[string]string) (string, error) {
	if stream == "bus:gamma" {
		return "", io.EOF
	}
	return f.fake.Add(ctx, stream, fields)
}

func TestSendFailedIsNotRetried(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "a")
	var out, errOut bytes.Buffer
	dial := func(string, string, string) Store { return failingAdd{f} }
	code := run(context.Background(), []string{"send", "--as", "a", "--to", "beta,gamma,delta", "s", "b"},
		func(k string) string { return testEnv[k] }, nil, &out, &errOut, dial, f, sys{})
	assert.Equal(t, 1, code)
	assert.Equal(t, "beta 1-0\n", out.String(), "the names before the failure were sent")
	assert.Equal(t, "nova-bus send: SEND FAILED to gamma: cannot reach redis at 127.0.0.1:1 (NOVA_BUS_REDIS): connection lost; check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis and that it is up\n", errOut.String())
	assert.Empty(t, f.entries["bus:delta"], "nothing after the failure")
}

func TestHelp(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {}} {
		code, out, errOut := call(t, newFake(), nil, "", args...)
		assert.Equal(t, 0, code, args)
		assert.Empty(t, errOut)
		for _, v := range verbOrder {
			assert.Contains(t, out, "  nova-bus "+v, args)
		}
	}
	for _, v := range []string{"send", "hook", "who", "pending", "dropped", "show"} {
		for _, args := range [][]string{{v, "-h"}, {v, "--help"}, {"help", v}} {
			code, out, errOut := call(t, newFake(), nil, "", args...)
			assert.Equal(t, 0, code, args)
			assert.Empty(t, errOut, args)
			assert.True(t, strings.HasPrefix(out, "  nova-bus "+v+" ") || strings.HasPrefix(out, "  nova-bus "+v+"\n"), "%v: %q", args, out)
			assert.Equal(t, 1, strings.Count(out, "  nova-bus "), "only that verb: %v", args)
		}
	}
	_, out, _ := call(t, newFake(), nil, "", "help")
	assert.Contains(t, out, "One hook per name: a hook that finds the name held by a hook of this\n      machine whose process has ended takes it at once")
	assert.Contains(t, out, "otherwise waits up to 40 s for it to lapse")
	assert.Contains(t, out, "nova-bus pending --as <name> [--list]")
}

func TestHookAcksEachLineAfterPrintingIt(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	send(t, f, "two", "2")
	out, _ := runHookOnce(t, f, "beta")
	assert.Equal(t, 2, strings.Count(out, "\n"))
	assert.Equal(t, []string{"print 1-0", "ack 1-0", "print 2-0", "ack 2-0"}, f.log)
}

// A signal between writing a line and acking it does not leave the line
// unacked: the ack runs on a context the signal does not cancel, and nothing
// more is printed.
func TestSignalAfterWriteStillAcks(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	send(t, f, "two", "2")
	ctx, cancel := context.WithCancel(context.Background())
	f.onWrite = cancel
	var out bytes.Buffer
	err := hook(ctx, f, "beta", testValue, f, &logWriter{&out, f}, io.Discard, func(int64) {}, nil, nil, owner{})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"print 1-0", "ack 1-0"}, f.log)
	assert.Empty(t, f.pending["bus:beta"])
}

func TestHookClaimsPresenceAtStartAndRefreshes(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.quiet = 30                     // a quiet read waits readBlock: 30 s in all
	_, _ = runHookOnce(t, f, "beta") // ends on the fake's cancel
	assert.Equal(t, testValue, f.presence["beta"])
	assert.Equal(t, []time.Time{t0, t0.Add(10 * time.Second), t0.Add(20 * time.Second), t0.Add(30 * time.Second)}, f.claims)
	assert.Equal(t, t0.Add(60*time.Second), f.deadline["beta"], "each claim holds the key for 30 s")
	for _, b := range f.blocks {
		assert.LessOrEqual(t, b, readBlock, "no read waits past the next refresh, or long enough to delay an exit")
		assert.Positive(t, b, "a block of 0 would wait forever")
	}
}

func TestHookRefreshesUnderContinuousTraffic(t *testing.T) {
	t.Parallel()
	f := newFake()
	for i := 0; i < 25; i++ {
		send(t, f, "s", "b")
	}
	f.step = time.Second // every read returns a message and takes a second
	out, _ := runHookOnce(t, f, "beta")
	assert.Equal(t, 25, strings.Count(out, "\n"))
	assert.Equal(t, []time.Time{t0, t0.Add(10 * time.Second), t0.Add(20 * time.Second)}, f.claims)
}

// A supervised restart after a crash: the dead hook's key is still there, so
// the new hook waits, polling each second on its clock, and claims it once it
// has lapsed.
func TestRestartWaitsForACrashedHooksKey(t *testing.T) {
	t.Parallel()
	f := newFake()
	_, _ = runHookOnce(t, f, "beta") // the crashed hook: its key holds to t0+30s
	f.clock = t0.Add(5 * time.Second)
	send(t, f, "one", "1")
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = func() {
		assert.NotEqual(t, testValue, f.presence["beta"], "the new hook holds the name")
		cancel()
	}
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 0, code, errOut.String())
	assert.Equal(t, "HOOK WAIT name=beta held_since=2026-11-05T12:00:00Z ttl=30s budget=40s\nHOOK OK name=beta waiting=1\nnext: NOVA_BUS_REDIS=127.0.0.1:1 nova-bus send --as beta --to <name> <subject> <body>\n", errOut.String())
	assert.Len(t, f.afters, 25, "polled each second from 5 s to 30 s")
	assert.Equal(t, t0.Add(30*time.Second), f.claims[len(f.claims)-1], "claimed as the key lapsed")
	assert.Equal(t, "1-0\talpha\t-\tone\t1\n", out.String())
}

// ownerHere is a hook of machine "m" with pid 200; the processes of m that
// run are the pids in live.
func ownerHere(live ...int) owner {
	return owner{machine: "m", pid: 200, alive: func(pid int) bool {
		for _, l := range live {
			if l == pid {
				return true
			}
		}
		return false
	}}
}

// The hook of this machine that held the name was killed (or exited with
// Redis gone, so its release never ran): the restarted hook sees that its
// process has ended and takes the name at once, with no wait.
func TestRestartTakesOverADeadHookOfThisMachine(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.claim(t, "beta", "2026-11-05T11:59:55Z\tdead\tm\t100", presenceTTL)
	f.clock = t0.Add(5 * time.Second)
	send(t, f, "one", "1")
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, ownerHere())
	assert.Equal(t, 0, code, errOut.String())
	assert.True(t, strings.HasPrefix(errOut.String(), "HOOK TAKEOVER name=beta held_since=2026-11-05T11:59:55Z owner=m:100\nHOOK OK name=beta waiting=1\n"), errOut.String())
	assert.Empty(t, f.afters, "no wait")
	assert.Equal(t, []time.Time{t0.Add(5 * time.Second)}, f.takeovers)
	assert.Equal(t, "1-0\talpha\t-\tone\t1\n", out.String())
}

// The dead hook's process ends while the new hook waits: its next poll takes
// the name (tla/Presence.tla DeadTakenInAPoll).
func TestWaitingHookTakesOverWhenTheHolderDies(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.claim(t, "beta", "2026-11-05T12:00:00Z\tfirst\tm\t100", time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	polls := 0
	own := ownerHere()
	own.alive = func(int) bool { polls++; return polls <= 3 } // alive at the start and two polls
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, own)
	assert.Equal(t, 0, code, errOut.String())
	assert.True(t, strings.HasPrefix(errOut.String(), "HOOK WAIT name=beta held_since=2026-11-05T12:00:00Z ttl=30s budget=40s\nHOOK TAKEOVER name=beta held_since=2026-11-05T12:00:00Z owner=m:100\nHOOK OK"), errOut.String())
	assert.Len(t, f.afters, 3, "taken at the first poll after it died")
	assert.Equal(t, []time.Time{t0.Add(3 * time.Second)}, f.takeovers)
}

// What is not a dead hook of this machine is waited out as before: a live
// one of this machine, one of another machine (its pid is never looked up
// here), and a value from a hook that names no owner.
func TestOnlyADeadHookOfThisMachineIsTakenOver(t *testing.T) {
	t.Parallel()
	for _, held := range []string{
		"2026-11-05T12:00:00Z\tlive\tm\t100",  // running
		"2026-11-05T12:00:00Z\tother\tn\t100", // another machine
		"2026-11-05T12:00:00Z\told",           // no owner named
		"2026-11-05T12:00:00Z\tself\tm\t200",  // this process
		"2026-11-05T12:00:00Z\tbad\tm\tx",     // not a pid
	} {
		f := newFake()
		f.claim(t, "beta", held, time.Hour)
		looked := []int{}
		own := ownerHere(100)
		own.alive = func(pid int) bool {
			looked = append(looked, pid)
			return pid == 100
		}
		var out, errOut bytes.Buffer
		code := runHook(context.Background(), f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, own)
		assert.Equal(t, 1, code, held)
		assert.Contains(t, errOut.String(), "name already hooked: beta after 40s", held)
		assert.NotContains(t, errOut.String(), "TAKEOVER", held)
		assert.Equal(t, held, f.presence["beta"], held)
		assert.Empty(t, f.takeovers, held)
		if !strings.HasPrefix(held, "2026-11-05T12:00:00Z\tlive") {
			assert.Empty(t, looked, "%s: no process looked up", held)
		}
	}
}

// The take-over script sets the key only while it still holds the dead hook's
// value: a hook that claimed meanwhile keeps the name.
func TestTakeOverNeverOverwritesAnotherClaim(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.claim(t, "beta", "late\tclaim\tm\t300", presenceTTL)
	held, err := f.TakeOver(context.Background(), "beta", "early\tdead\tm\t100", testValue, presenceTTL)
	require.NoError(t, err)
	assert.Equal(t, "late\tclaim\tm\t300", held)
	assert.Equal(t, "late\tclaim\tm\t300", f.presence["beta"])
}

func TestOwnerSuffixAndDead(t *testing.T) {
	t.Parallel()
	own := ownerHere()
	assert.Equal(t, "\tm\t200", own.suffix())
	assert.Empty(t, owner{pid: 200}.suffix(), "a machine with no name names no owner")
	assert.True(t, own.dead("s\tt\tm\t100"))
	assert.False(t, owner{pid: 200, alive: own.alive}.dead("s\tt\t\t100"), "no machine: never dead")
	assert.False(t, owner{machine: "m", pid: 200}.dead("s\tt\tm\t100"), "no way to look: never dead")
	assert.False(t, own.dead("s\tt\tm\t0"))
	assert.False(t, own.dead("s\tt\tm\t-4"))
	assert.False(t, own.dead("s\tt\tm\t100\textra"))
	machine, pid, ok := heldBy("s\tt\tm\t100")
	assert.True(t, ok)
	assert.Equal(t, "m:100", fmt.Sprintf("%s:%d", machine, pid))
	_, _, ok = heldBy("s\tt")
	assert.False(t, ok, "a value from before the owner check names none")
}

func TestThisProcessNamesItsMachineAndPid(t *testing.T) {
	t.Parallel()
	own := thisProcess()
	host, err := os.Hostname()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(own.machine, host), own.machine)
	assert.Equal(t, os.Getpid(), own.pid)
	assert.True(t, own.alive(os.Getpid()), "this process runs")
	assert.False(t, own.dead("s\tt"+own.suffix()), "this process is never dead to itself")
}

// A live duplicate keeps its key: the second hook gives up after 40 s and
// leaves the first's presence alone.
func TestSecondHookOnALiveNameIsRefusedAfterWaiting(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.claim(t, "beta", "first\ttoken", time.Hour) // refreshed throughout
	var out, errOut bytes.Buffer
	code := runHook(context.Background(), f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 1, code)
	assert.Equal(t, "HOOK WAIT name=beta held_since=first ttl=30s budget=40s\nnova-bus hook: name already hooked: beta after 40s; run: nova-bus who\n", errOut.String())
	assert.Len(t, f.afters, 40)
	assert.Equal(t, t0.Add(40*time.Second), f.clock)
	assert.Equal(t, "first\ttoken", f.presence["beta"])
	assert.Empty(t, out.String())
}

func TestWaitingHookStopsOnSignal(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.claim(t, "beta", "first\ttoken", time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errOut bytes.Buffer
	assert.Equal(t, 0, runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{}))
	assert.Equal(t, "first\ttoken", f.presence["beta"], "the release leaves another hook's key")
}

func TestReleaseLeavesAnotherHooksPresence(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.claim(t, "beta", "other\tvalue", presenceTTL)
	require.NoError(t, f.Release(context.Background(), "beta", testValue))
	assert.Equal(t, "other\tvalue", f.presence["beta"])
}

func TestHookReleasesPresenceOnCleanExit(t *testing.T) {
	t.Parallel()
	f := newFake()
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = func() {
		assert.Contains(t, f.presence, "beta", "present while it runs")
		cancel()
	}
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 0, code, errOut.String())
	assert.NotContains(t, f.presence, "beta")
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errors.New("write |1: broken pipe") }

func TestHookReleasesPresenceWhenStdoutFails(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	var errOut bytes.Buffer
	code := runHook(context.Background(), f, "beta", testAddr, f, brokenPipe{}, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut.String(), "writing stdout: write |1: broken pipe")
	assert.NotContains(t, f.presence, "beta")
	assert.Equal(t, []string{"1-0"}, f.pending["bus:beta"], "the unprinted message stays pending")
}

// A read whose reply is lost after the server handed the entry: the hook
// waits a second on its clock, reconnects and prints it from the pending list.
func TestLostReadReplyIsPrintedAfterReconnect(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	f.failRead = 1
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 0, code)
	assert.Equal(t, "HOOK OK name=beta waiting=1\nnext: NOVA_BUS_REDIS=127.0.0.1:1 nova-bus send --as beta --to <name> <subject> <body>\nnova-bus hook: cannot reach redis at 127.0.0.1:1 (NOVA_BUS_REDIS): connection lost; check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis and that it is up; reconnecting\n", errOut.String())
	assert.Equal(t, []time.Duration{time.Second}, f.afters, "the wait is on the injected clock")
	assert.Equal(t, "HOOK RECONNECTED name=beta waiting=1\n1-0\talpha\t-\tone\t1\n", out.String(), "the batch whose reply was lost is printed after the reconnect, which the Monitor sees")
	assert.Empty(t, f.pending["bus:beta"])
}

func TestCrashedHookLapsesWithinTTL(t *testing.T) {
	t.Parallel()
	f := newFake()
	_, _ = runHookOnce(t, f, "beta") // stops without releasing: a crash, as far as Redis knows
	f.clock = t0.Add(29 * time.Second)
	present, _ := f.Presence(context.Background())
	assert.Contains(t, present, "beta")
	f.clock = t0.Add(30 * time.Second)
	present, _ = f.Presence(context.Background())
	assert.NotContains(t, present, "beta")
}

func TestWhoSortsAndShowsUptime(t *testing.T) {
	t.Parallel()
	f := newFake()
	claim := func(name, value string, ttl time.Duration) { f.claim(t, name, value, ttl) }
	f.clock = t0.Add(-90 * time.Minute)
	claim("gamma", f.clock.Format(time.RFC3339)+"\tg", 2*time.Hour)
	f.clock = t0.Add(-5 * time.Second)
	claim("alpha", f.clock.Format(time.RFC3339)+"\ta", presenceTTL)
	claim("beta", "not a time", presenceTTL)
	claim("delta", "", presenceTTL) // what Presence gives for a key that is not a string
	f.clock = t0.Add(500 * time.Millisecond)
	code, out, errOut := call(t, f, testEnv, "", "who")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "WHO OK present=4\nalpha\t5s\ta\nbeta\t?\ndelta\t?\ngamma\t1h30m0s\tg\n", out)
}

func TestWhoPrintsSessionID(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	f.failRead = 1 // forces a reconnect inside the first hook process
	var firstWho string
	ctx1, cancel1 := context.WithCancel(context.Background())
	f.idle = func() {
		f.clock = t0.Add(5 * time.Second)
		code, out, errOut := call(t, f, testEnv, "", "who")
		require.Equal(t, 0, code, errOut)
		firstWho = out
		cancel1()
	}
	var out1, err1 bytes.Buffer
	require.Equal(t, 0, runHook(ctx1, f, "beta", testAddr, f, &out1, &err1, nil, "again", nil, owner{}))
	assert.Len(t, f.claims, 2, "claimed at start and again after reconnect")
	lines1 := strings.Split(strings.TrimSuffix(firstWho, "\n"), "\n")
	require.Equal(t, []string{"WHO OK present=2", "alpha\t1h0m5s"}, lines1[:2])
	fields1 := strings.Split(lines1[2], "\t")
	require.Len(t, fields1, 3)
	assert.Equal(t, []string{"beta", "5s"}, fields1[:2])
	assert.Regexp(t, "^[0-9a-f]{32}$", fields1[2], "16-byte random hex session id")

	// A restarted hook process mints a new session id.
	f.clock = t0.Add(10 * time.Second)
	var secondWho string
	ctx2, cancel2 := context.WithCancel(context.Background())
	f.idle = func() {
		f.clock = t0.Add(12 * time.Second)
		code, out, errOut := call(t, f, testEnv, "", "who")
		require.Equal(t, 0, code, errOut)
		secondWho = out
		cancel2()
	}
	require.Equal(t, 0, runHook(ctx2, f, "beta", testAddr, f, &out1, &err1, nil, "again", nil, owner{}))
	lines2 := strings.Split(strings.TrimSuffix(secondWho, "\n"), "\n")
	fields2 := strings.Split(lines2[2], "\t")
	require.Len(t, fields2, 3)
	assert.Equal(t, []string{"beta", "2s"}, fields2[:2])
	assert.Regexp(t, "^[0-9a-f]{32}$", fields2[2])
	assert.NotEqual(t, fields1[2], fields2[2], "a restarted hook gets a new session id")
}

func TestWhoWithNobody(t *testing.T) {
	t.Parallel()
	code, out, _ := call(t, newFake(), testEnv, "", "who")
	assert.Equal(t, 0, code)
	assert.Equal(t, "WHO OK present=0\n", out)
}

func TestPendingCountsHandedAndUnhandedWithoutConsuming(t *testing.T) {
	t.Parallel()
	f := newFake()
	send(t, f, "one", "1")
	send(t, f, "two\tx", "2")
	send(t, f, "three", "3")
	_, err := f.Read(context.Background(), "bus:beta", false, time.Second) // one handed, not acked
	require.NoError(t, err)
	hookedIn(t, f, "beta")
	code, out, errOut := call(t, f, testEnv, "", "pending", "--as", "beta")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "PENDING OK waiting=3\n", out)
	code, out, errOut = call(t, f, testEnv, "", "pending", "--as", "beta", "--list")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "PENDING OK waiting=3\n1-0\talpha\tone\n2-0\talpha\ttwo\\tx\n3-0\talpha\tthree\n", out)
	assert.Equal(t, 1, f.delivered["bus:beta"], "pending consumes nothing")
	assert.Equal(t, []string{"1-0"}, f.pending["bus:beta"])
	hookedIn(t, f, "nobody")
	code, out, _ = call(t, f, testEnv, "", "pending", "--as", "nobody")
	assert.Equal(t, 0, code)
	assert.Equal(t, "PENDING OK waiting=0\n", out)
}

// pending is the README's remedy after a hook ends on a failed wake: it
// runs with no hook holding the name; a name no hook has read is refused.
func TestPendingRunsAfterTheHookEnds(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.strict = true
	require.NoError(t, f.Group(context.Background(), "bus:beta"))
	send(t, f, "one", "1")
	code, out, errOut := call(t, f, testEnv, "", "pending", "--as", "beta", "--list")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "PENDING OK waiting=1\n1-0\talpha\tone\n", out)
	code, out, errOut = call(t, f, testEnv, "", "pending", "--as", "betta")
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.Equal(t, "nova-bus pending: betta is not hooked in, and no hook has ever held it; run: nova-bus who\n", errOut)
}

func TestSendDedupesRecipients(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "a")
	code, out, errOut := call(t, f, testEnv, "", "send", "--as", "a", "--to", "beta, beta,gamma,beta", "s", "b")
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "beta 1-0\ngamma 1-0\n", out)
	assert.Len(t, f.entries["bus:beta"], 1)
	assert.Equal(t, "beta,gamma", f.entries["bus:gamma"][0].Fields["to"])
}

func TestRedisOptions(t *testing.T) {
	t.Parallel()
	o := redisOptions("h:6379", "bus", "pw")
	assert.Equal(t, "h:6379", o.Addr)
	assert.Equal(t, "bus", o.Username)
	assert.Equal(t, "pw", o.Password)
	assert.Equal(t, 1, o.PoolSize)
	assert.Equal(t, -1, o.MaxRetries)
	assert.Empty(t, redisOptions("h:6379", "", "pw").Username, "no user: Redis's default user")
}

func TestUnreachableRedisIsSaidPlainly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"send", "--as", "a", "--to", "beta", "s", "b"}, "nova-bus send: SEND FAILED to beta: cannot reach redis at 127.0.0.1:1 (NOVA_BUS_REDIS): connection refused; check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis and that it is up\n"},
		{[]string{"who"}, "nova-bus who: cannot reach redis at 127.0.0.1:1 (NOVA_BUS_REDIS): connection refused; check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis and that it is up\n"},
		{[]string{"pending", "--as", "beta"}, "nova-bus pending: cannot reach redis at 127.0.0.1:1 (NOVA_BUS_REDIS): connection refused; check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis and that it is up\n"},
	} {
		f := newFake()
		f.down = 1
		code, out, errOut := call(t, f, testEnv, "", tc.args...)
		assert.Equal(t, 1, code, tc.args)
		assert.Empty(t, out, tc.args)
		assert.Equal(t, tc.want, errOut, tc.args)
	}
	check := "; check that NOVA_BUS_REDIS=h:1 is the fleet's Redis and that it is up"
	assert.Equal(t, "cannot reach redis at h:1 (NOVA_BUS_REDIS): no such host"+check, describe(errors.New("dial tcp: lookup h: no such host"), "h:1"))
	assert.Equal(t, "cannot reach redis at h:1 (NOVA_BUS_REDIS): timed out"+check, describe(errors.New("dial tcp 10.0.0.1:1: i/o timeout"), "h:1"))
	assert.Equal(t, "cannot reach redis at h:1 (NOVA_BUS_REDIS): connection lost"+check, describe(errors.New("read tcp 1.2.3.4:5->h:1: read: connection reset by peer"), "h:1"))
	// Redis's own words are mapped to the variable to set, never shown raw.
	assert.Equal(t, "redis at h:1 refused the login: check NOVA_BUS_USER and NOVA_BUS_PASSWORD", describe(errors.New("WRONGPASS invalid username-password pair or user is disabled."), "h:1"))
	assert.Equal(t, "redis at h:1 wants a login: set NOVA_BUS_USER and NOVA_BUS_PASSWORD", describe(errors.New("NOAUTH Authentication required."), "h:1"))
	assert.Equal(t, "redis at h:1 wants a login: set NOVA_BUS_USER and NOVA_BUS_PASSWORD", describe(errors.New("ERR Protocol error: unauthenticated multibulk length"), "h:1"))
	assert.Equal(t, "h:1 is not talking Redis protocol: check that NOVA_BUS_REDIS=h:1 is the fleet's Redis", describe(errors.New("ERR Protocol error: expected '$', got 'H'"), "h:1"))
	assert.Equal(t, "h:1 is not talking Redis protocol: check that NOVA_BUS_REDIS=h:1 is the fleet's Redis", describe(errors.New("redis: can't parse map reply: \"SSH-2.0-OpenSSH_9.9\""), "h:1"), "an SSH port, say")
	assert.Equal(t, "the login lacks permission on this stream at h:1: ask whoever runs Redis for the bus ACL (see the README)", describe(errors.New("NOPERM User lim has no permissions to run the 'xadd' command"), "h:1"))
	assert.Equal(t, "redis at h:1 (NOVA_BUS_REDIS) answered with an error; redis: something else", describe(errors.New("something else"), "h:1"), "the fallback names its source")
}

// Redis down for 70 s: the hook says so once, again after a minute, and
// announces HOOK OK once when it is back.
func TestReconnectIsLoggedOnceAMinute(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.down = 70
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 0, code)
	line := "nova-bus hook: cannot reach redis at 127.0.0.1:1 (NOVA_BUS_REDIS): connection refused; check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis and that it is up; reconnecting\n"
	assert.Equal(t, line+line+"HOOK OK name=beta waiting=0\nnext: NOVA_BUS_REDIS=127.0.0.1:1 nova-bus send --as beta --to <name> <subject> <body>\n", errOut.String())
	assert.Len(t, f.afters, 70)
	assert.Empty(t, out.String(), "the first claim is HOOK OK, not a reconnect")

	f = newFake()
	send(t, f, "s", "b")
	f.failAck = 1 // the connection drops after the first line is printed
	ctx, cancel = context.WithCancel(context.Background())
	f.idle = cancel
	out.Reset()
	errOut.Reset()
	code = runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 0, code)
	assert.Equal(t, "1-0\talpha\t-\ts\tb\nHOOK RECONNECTED name=beta waiting=1\n1-0\talpha\t-\ts\tb\n", out.String(), "the Monitor sees the hook is back, and the unacked line again")
	assert.Equal(t, 1, strings.Count(errOut.String(), "HOOK OK"), "HOOK OK once")
}

// An entry send did not write (no from or subject) is not mail: the hook
// says so on stdout and acks it.
func TestMalformedEntryIsSaidAndAckedNotDelivered(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.entries["bus:beta"] = append(f.entries["bus:beta"], Msg{ID: "1-0", Fields: map[string]string{"body": "x"}}, Msg{ID: "2-0", Fields: map[string]string{"from": "a", "body": "y"}})
	send(t, f, "real", "z")
	out, _ := runHookOnce(t, f, "beta")
	assert.Equal(t, "HOOK BAD id=1-0 missing=from,subject\nHOOK BAD id=2-0 missing=subject\n3-0\talpha\t-\treal\tz\n", out)
	assert.Empty(t, f.pending["bus:beta"], "acked away")
	assert.Equal(t, []string{"print HOOK BAD id=1-0 missing=from,subject\n", "drop 1-0", "ack 1-0", "print HOOK BAD id=2-0 missing=subject\n", "drop 2-0", "ack 2-0", "print 3-0", "ack 3-0"}, f.log)
}

// poisoned plants one entry with fields, as anyone holding the bus login can
// XADD it, then a message send writes.
func poisoned(t *testing.T, fields map[string]string) *fake {
	t.Helper()
	f := newFake()
	f.entries["bus:beta"] = append(f.entries["bus:beta"], Msg{ID: "1-0", Fields: fields})
	send(t, f, "DEAL", "take c1")
	return f
}

// nexusDeliver is the command a Nexus server gives the hooks it starts.
const nexusDeliver = "exec '/srv/nexus' server bus-deliver '/tmp/nexus-bus-x/receive'"

// runPoisoned runs a hook over f whose --exec is command, standing in for the
// Nexus server's bus-deliver: it takes the good line, and refuses any other,
// exit 1. It returns the exit, stdout, stderr and the lines the command got.
func runPoisoned(t *testing.T, f *fake, command, good string) (int, string, string, []string) {
	t.Helper()
	var exec []string
	w := execWake{command, sys{shell: func(_ context.Context, _ []string, stdin, _ string, _ io.Writer) (int, error) {
		exec = append(exec, stdin)
		if stdin != good {
			return 1, nil
		}
		return 0, nil
	}}, nil}
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, w, "again", nil, owner{machine: "m1", pid: 7})
	return code, out.String(), errOut.String(), exec
}

// An entry whose field the Nexus server refuses (red before: the exec wake
// failed on it, the hook ended unacked, and each restart read it first
// again) is dropped as HOOK BAD, logged, recorded and acked, and the good
// message behind it is delivered by the same hook, which runs on. One case
// per way a field the hook forwards can be refused: the frame's (re, from,
// subject) and the delivery's (the prompt's size, UTF-8, NUL, no text, a
// sprint body). The hook forwards no attachments.
func TestPoisonedEntryIsDroppedAndTheNextDelivered(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", maxEnvelopeLine+1)
	over := strings.Repeat("s", nexusTextLimit)
	for _, tc := range []struct {
		name   string
		fields map[string]string
		bad    string
	}{
		{"re not an id", map[string]string{"from": "rowan", "subject": "hi", "body": "x", "re": "not-an-id"}, "invalid=re"},
		{"re half an id", map[string]string{"from": "rowan", "subject": "hi", "body": "x", "re": "12-"}, "invalid=re"},
		{"re over 64 bytes", map[string]string{"from": "rowan", "subject": "hi", "body": "x", "re": strings.Repeat("1", 64) + "-0"}, "invalid=re"},
		{"re with a tab", map[string]string{"from": "rowan", "subject": "hi", "body": "x", "re": "1-0\t"}, "invalid=re"},
		{"from with a space", map[string]string{"from": "row an", "subject": "hi", "body": "x"}, "invalid=from"},
		{"from with a backslash", map[string]string{"from": `a\b`, "subject": "hi", "body": "x"}, "invalid=from"},
		{"from with a newline", map[string]string{"from": "a\nb", "subject": "hi", "body": "x"}, "invalid=from"},
		{"from over 1 MiB", map[string]string{"from": big, "subject": "hi", "body": "x"}, "invalid=from"},
		{"subject over 1 MiB", map[string]string{"from": "rowan", "subject": big, "body": "x"}, "invalid=subject"},
		{"subject over the prompt limit", map[string]string{"from": "rowan", "subject": over, "body": "x"}, "invalid=subject"},
		{"inline body over the prompt limit with the subject", map[string]string{"from": "rowan", "subject": strings.Repeat("s", nexusTextLimit-4000), "body": strings.Repeat("b", 4000)}, "invalid=subject"},
		{"subject not UTF-8", map[string]string{"from": "rowan", "subject": "a\xff", "body": "x"}, "invalid=subject"},
		{"subject a surrogate", map[string]string{"from": "rowan", "subject": "a\xed\xa0\x80", "body": "x"}, "invalid=subject"},
		{"inline body not UTF-8", map[string]string{"from": "rowan", "subject": "hi", "body": "b\xc0\xafy"}, "invalid=body"},
		{"inline body with a NUL", map[string]string{"from": "rowan", "subject": "hi", "body": "a\x00b"}, "invalid=body"},
		{"blank subject and body", map[string]string{"from": "rowan", "subject": " ", "body": ""}, "invalid=body"},
		{"blank body and a NUL subject", map[string]string{"from": "rowan", "subject": "\x00", "body": "\n"}, "invalid=body"},
		{"a body from sprint over 64 KiB", map[string]string{"from": "sprint", "subject": "DEAL", "body": strings.Repeat("y", maxSprintBody+1)}, "invalid=body"},
		{"a subject from sprint not UTF-8", map[string]string{"from": "sprint", "subject": "\xff", "body": "c1"}, "invalid=subject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := poisoned(t, tc.fields)
			good := "2-0\talpha\t-\tDEAL\ttake c1\n"
			code, out, errOut, exec := runPoisoned(t, f, nexusDeliver, good)
			assert.Equal(t, 0, code, "the hook ran on until stopped: %s", errOut)
			assert.Equal(t, "HOOK BAD id=1-0 "+tc.bad+"\nHOOK EXEC OK id=2-0\n", out)
			assert.Equal(t, []string{good}, exec, "only the good message reached the command")
			assert.Contains(t, errOut, "nova-bus hook: dropped 1-0 from bus:beta unread: ")
			assert.Empty(t, f.pending["bus:beta"], "both acked")
			require.Len(t, f.drops, 1)
			assert.Equal(t, "beta", f.drops[0].Fields["name"])
			assert.Equal(t, "1-0", f.drops[0].Fields["id"])
			assert.Equal(t, tc.bad, f.drops[0].Fields["bad"])
			assert.Equal(t, "m1", f.drops[0].Fields["host"])
			assert.LessOrEqual(t, len(f.drops[0].Fields["from"]), 2*maxIDBytes)
			// a restart finds nothing of it: no replay
			o, err := runHookOnce(t, f, "beta")
			assert.True(t, err == nil || errors.Is(err, context.Canceled), "%v", err)
			assert.Empty(t, o, "nothing replayed")
		})
	}
}

// The delivery rule is the Nexus server's, so a hook that delivers elsewhere
// (any other --exec, a Monitor) delivers what that server alone refuses; the
// wire rule holds on every hook.
func TestOnlyANexusHookDropsWhatOnlyNexusRefuses(t *testing.T) {
	t.Parallel()
	only := map[string]string{"from": "sprint", "subject": "a\xff", "body": strings.Repeat("y", maxSprintBody+1)}
	f := poisoned(t, only)
	code, out, errOut, exec := runPoisoned(t, f, "deliver", "")
	assert.Equal(t, 1, code, "the stand-in refuses every line here: the first one ends the hook")
	assert.Empty(t, f.drops, errOut)
	require.Len(t, exec, 1)
	assert.True(t, strings.HasPrefix(exec[0], "1-0\tsprint\t"), "offered, not dropped")
	assert.Empty(t, out)
	assert.True(t, nexusHook("nexus/beta", nil), "a Nexus name")
	assert.True(t, nexusHook("beta", execThenWake{exec: execWake{command: nexusDeliver}}))
	assert.False(t, nexusHook("beta", execWake{command: "bus-deliver-ish"}))

	f = poisoned(t, map[string]string{"from": "rowan", "subject": "hi", "body": "x", "re": "nope"})
	code, out, _, _ = runPoisoned(t, f, "deliver", "2-0\talpha\t-\tDEAL\ttake c1\n")
	assert.Equal(t, 0, code)
	assert.Equal(t, "HOOK BAD id=1-0 invalid=re\nHOOK EXEC OK id=2-0\n", out, "the wire rule on any hook")
}

// Honest mail passes both rules: re empty, - or an id; a sender with '/'; a
// sprint body at its bound; a long body in a file; a prompt exactly at the
// limit, and one byte over is refused.
func TestEnvelopeRuleTakesHonestMail(t *testing.T) {
	t.Parallel()
	for _, c := range [][4]string{
		{"rowan", "", "s", "b"}, {"rowan", "-", "s", "b"}, {"rowan", "1730800000000-0", "s", "b"},
		{"nexus/rowan", "", "s", "b"}, {"sprint", "", "DEAL", strings.Repeat("y", maxSprintBody)},
		{"rowan", "", "s", strings.Repeat("b", 3<<20)}, {"rowan", "", "s", "caf\u00e9 \U0001F600"},
		{"rowan", "", "line\u2028break\u0085", "b"}, {"rowan", "", "only a subject", ""},
		{"rowan", strings.Repeat("1", 62) + "-0", "s", "b"},
	} {
		field, why := envelopeProblem(c[0], c[1], c[2])
		assert.Empty(t, field, "%.40q: %s", c, why)
		field, why = nexusProblem("1730800000000-0", c[0], c[1], c[2], c[3])
		assert.Empty(t, field, "%.40q: %s", c, why)
	}
	id, base := "1730800000000-0", len(nexusPrompt("1730800000000-0", "rowan", "", "s", "b", true))
	at := strings.Repeat("s", nexusTextLimit-base+1)
	assert.Len(t, nexusPrompt(id, "rowan", "", at, "b", true), nexusTextLimit)
	field, _ := nexusProblem(id, "rowan", "", at, "b")
	assert.Empty(t, field, "a prompt of exactly the limit")
	field, _ = nexusProblem(id, "rowan", "", at+"s", "b")
	assert.Equal(t, "subject", field, "one byte over")
	assert.Len(t, sentLine("1730800000000-0"), len("Sent: 2024-11-05T09:46:40Z"))
}

// A record that cannot be written (a login that may not write it, say) is
// said, and the entry is acked anyway: the record never holds the inbox.
func TestDropRecordFailureStillAcks(t *testing.T) {
	t.Parallel()
	f := poisoned(t, map[string]string{"from": "rowan", "subject": "hi", "body": "x", "re": "nope"})
	f.failDrop = errors.New("NOPERM this user has no permissions to access the 'bus:dropped:log' key")
	ctx, cancel := context.WithCancel(context.Background())
	f.idle = cancel
	var out, errOut bytes.Buffer
	code := runHook(ctx, f, "beta", testAddr, f, &out, &errOut, nil, "again", nil, owner{})
	assert.Equal(t, 0, code)
	assert.Equal(t, "HOOK BAD id=1-0 invalid=re\n2-0\talpha\t-\tDEAL\ttake c1\n", out.String())
	assert.Contains(t, errOut.String(), "nova-bus hook: could not record the drop of 1-0 for the health report: NOPERM")
	assert.Empty(t, f.pending["bus:beta"])
}

// send refuses what every hook would drop, by the same wire rule.
func TestSendRefusesWhatAHookWouldDrop(t *testing.T) {
	t.Parallel()
	f := newFake()
	hookedIn(t, f, "a")
	code, _, errOut := call(t, f, testEnv, "", "send", "--as", "a", "--to", "beta", "--new", strings.Repeat("s", maxEnvelopeLine+1), "b")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "the subject is over 1048576 bytes, which a hook would drop unread")
	code, _, errOut = call(t, f, testEnv, "", "send", "--as", "a", "--to", "beta", "--re", strings.Repeat("1", 64)+"-0", "s", "b")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "is not a message id")
	assert.Empty(t, f.entries)
}

// dropped lists the records since --since, escaped, oldest first.
func TestDroppedListsRecentRecords(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.drops = []Msg{
		{ID: fmt.Sprintf("%d-0", t0.Add(-25*time.Hour).UnixMilli()), Fields: map[string]string{"name": "old", "id": "1-0", "bad": "invalid=re", "why": "w", "host": "h"}},
		{ID: fmt.Sprintf("%d-0", t0.Add(-time.Hour).UnixMilli()), Fields: map[string]string{"name": "nexus/rowan", "id": "2-0", "bad": "invalid=re", "why": "re\tbad", "host": "h", "from": "x y"}},
		{ID: fmt.Sprintf("%d-1", t0.Add(-time.Hour).UnixMilli()), Fields: map[string]string{"name": "nexus/rowan", "id": "2-0", "bad": "invalid=re", "why": "again", "host": "h"}},
	}
	code, out, errOut := call(t, f, testEnv, "", "dropped")
	assert.Equal(t, 0, code, errOut)
	assert.Equal(t, fmt.Sprintf("DROPPED OK count=1 since=2026-11-04T12:00:00Z\n%d-0\tnexus/rowan\t2-0\tinvalid=re\th\tre\\tbad\tx y\n", t0.Add(-time.Hour).UnixMilli()), out, "a record written twice is one drop")
	code, out, _ = call(t, f, testEnv, "", "dropped", "--since", "26h")
	assert.Equal(t, 0, code)
	assert.True(t, strings.HasPrefix(out, "DROPPED OK count=2 "), out)
	code, _, errOut = call(t, f, testEnv, "", "dropped", "--since", "0s")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "not a positive duration")
	f.down = 1
	code, _, errOut = call(t, f, testEnv, "", "dropped")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "nova-bus dropped: cannot reach redis")
}

// refusing answers every Claim with err; after stop Claims it ends the
// context, so a hook that retries anyway comes to an end in the test.
type refusing struct {
	*fake
	err      error
	stop     func()
	tries    int
	released int
}

func (r *refusing) Claim(context.Context, string, string, time.Duration) (string, error) {
	if r.tries++; r.tries >= 3 {
		r.stop()
	}
	return "", r.err
}

func (r *refusing) Release(context.Context, string, string) error {
	r.released++
	return r.err
}

// A login Redis refuses, a missing permission, or an address that is not
// Redis is never cleared by reconnecting: the hook refuses at once, exit 1,
// with the remedy, and says nothing about presence it never held.
func TestHookRefusesAPermanentRedisError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ err, want string }{
		{"WRONGPASS invalid username-password pair or user is disabled.", "redis at 127.0.0.1:1 refused the login: check NOVA_BUS_USER and NOVA_BUS_PASSWORD"},
		{"NOAUTH Authentication required.", "redis at 127.0.0.1:1 wants a login: set NOVA_BUS_USER and NOVA_BUS_PASSWORD"},
		{"NOPERM User lim has no permissions to run the 'set' command", "the login lacks permission on this stream at 127.0.0.1:1: ask whoever runs Redis for the bus ACL (see the README)"},
		{"ERR Protocol error: expected '$', got 'H'", "127.0.0.1:1 is not talking Redis protocol: check that NOVA_BUS_REDIS=127.0.0.1:1 is the fleet's Redis"},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		f := newFake()
		r := &refusing{fake: f, err: errors.New(tc.err), stop: cancel}
		var out, errOut bytes.Buffer
		code := runHook(ctx, r, "beta", testAddr, f, &out, &errOut, nil, "nova-bus hook --as beta", nil, owner{})
		cancel()
		assert.Equal(t, 1, code, tc.err)
		assert.Empty(t, out.String(), tc.err)
		assert.Equal(t, "nova-bus hook: "+tc.want+"; once that is fixed, run: nova-bus hook --as beta\n", errOut.String(), tc.err)
		assert.Equal(t, 1, r.tries, "never retried: %s", tc.err)
		assert.Zero(t, r.released, "nothing was claimed: %s", tc.err)
	}
}
