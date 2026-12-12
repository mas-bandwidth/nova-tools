package main

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The --net-allow relay's handshake bound to tla/Relay.tla. Each walk runs the real
// setupRelay (the child) over a recording kernel, on a goroutine that runs one kernel
// call at a time, and the real readRelay (the parent) on the test's goroutine, over a
// channel the schedule delivers from. The model's state is read off after each step and
// written to tla/RelayLog.tla; tla/RelayTrace.tla checks every walk is a behaviour of
// Relay.tla. No socket, descriptor or namespace is made: unit tier.

// traceAddrPort is the port every walk names; another port is no named pair.
const traceAddrPort = 8080

// traceName is an address as the model names it: p4 and p6 for the named port's two
// loopback addresses, bad for anything else.
func traceName(a relayAddr) string {
	switch {
	case a.port != traceAddrPort:
		return "bad"
	case a.v6:
		return "p6"
	}
	return "p4"
}

// traceState is Relay.tla's variables.
type traceState struct {
	child                        string
	made, held, relayed, cmdHeld []string
	caps, cmdCaps, ran           bool
	channel                      []string
	parent                       string
}

// traceMsg is one message on the fake channel, and what the model calls it.
type traceMsg struct {
	hdr  []byte
	fd   int
	name string
}

// relayWalk is one walk's setting: the pairs, the kernel's failures, a hostile message,
// the schedule, and the two broken variants of the code the witnesses use.
type relayWalk struct {
	pairs      []loopbackPort
	failLo     error
	ifaces     []string
	failListen map[relayAddr]error
	failSendAt int    // the n-th send (from 1) fails; 0 none
	failDrop   error  // dropping the capabilities fails
	injectAt   int    // a hostile message goes on the channel before the n-th send; 0 none
	injectKind string // "unnamed": a header no --net-allow named; "notlistener": p4's header on a descriptor that is not its listener
	schedule   string // "eager": deliver whenever a message waits; "lazy": only once the child is gone; else a seed
	keepsFds   bool   // broken: closeFd keeps the child's copy
	noFilter   bool   // broken: readRelay told every address is wanted, and every descriptor passes
}

// traceRun is one walk in progress.
type traceRun struct {
	w       relayWalk
	s       traceState
	recs    []string
	ch      []traceMsg
	open    map[int]string // the child's descriptors: fd -> address name
	nextFd  int
	sends   int
	pending string // a Hand waiting for the close that completes it
	skipped string // an address whose listen failed: a Skip if the child goes on
	bad     map[int]bool
	goCh    chan struct{}
	doneCh  chan struct{}
	over    bool
	rng     *rand.Rand
}

func setOf(xs []string) string {
	s := slices.Clone(xs)
	slices.Sort(s)
	q := make([]string, len(s))
	for i, x := range s {
		q[i] = `"` + x + `"`
	}
	return "{" + strings.Join(q, ", ") + "}"
}

func seqOf(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = `"` + x + `"`
	}
	return "<<" + strings.Join(q, ", ") + ">>"
}

func tlaBool(b bool) string {
	if b {
		return "TRUE"
	}
	return "FALSE"
}

// record appends the state after action a (with p, the pair it names, or "-").
func (r *traceRun) record(a, p string) {
	s := r.s
	r.recs = append(r.recs, fmt.Sprintf(`R("%s", "%s", "%s", %s, %s, %s, %s, "%s", %s, %s, %s, %s)`, a, p, s.child,
		setOf(s.made), setOf(s.held), tlaBool(s.caps), seqOf(s.channel), s.parent, setOf(s.relayed), setOf(s.cmdHeld),
		tlaBool(s.cmdCaps), tlaBool(s.ran)))
}

// pause hands the turn to the scheduler; the child goes on when it is given the turn back.
func (r *traceRun) pause() {
	r.doneCh <- struct{}{}
	<-r.goCh
}

// advance runs the child to its next kernel call; false once it is gone.
func (r *traceRun) advance() bool {
	if r.over {
		return false
	}
	r.goCh <- struct{}{}
	<-r.doneCh
	return true
}

// flushSkip: the child called the kernel again after a listen failed, so it went on
// without that address.
func (r *traceRun) flushSkip() {
	if r.skipped != "" {
		r.s.made = append(r.s.made, r.skipped)
		r.s.child = "listening"
		r.record("Skip", r.skipped)
		r.skipped = ""
	}
}

func (r *traceRun) enter() {
	r.flushSkip()
	r.pause()
}

func (r *traceRun) loUp() error {
	r.enter()
	if r.w.failLo != nil {
		return r.w.failLo
	}
	r.s.child = "lo"
	r.record("LoUp", "-")
	return nil
}

func (r *traceRun) interfaces() ([]string, error) {
	r.enter()
	if r.w.ifaces != nil {
		return r.w.ifaces, nil
	}
	return []string{"lo"}, nil
}

func (r *traceRun) listen(a relayAddr) (int, error) {
	r.enter()
	if err := r.w.failListen[a]; err != nil {
		r.skipped = traceName(a)
		return -1, err
	}
	r.nextFd++
	r.open[r.nextFd] = traceName(a)
	return r.nextFd, nil
}

func (r *traceRun) send(hdr []byte, fd int) error {
	r.enter()
	r.sends++
	if r.sends == r.w.injectAt {
		m := traceMsg{hdr: encodeRelayAddr(relayAddr{false, 9}), fd: 1<<20 + 7, name: "bad"}
		if r.w.injectKind == "notlistener" {
			m.hdr = encodeRelayAddr(relayAddr{false, traceAddrPort})
			r.bad[m.fd] = true
		}
		r.ch = append(r.ch, m)
		r.s.channel = append(r.s.channel, "bad")
		r.record("Inject", "-")
	}
	if r.sends == r.w.failSendAt {
		return syscall.EPIPE
	}
	if slices.Equal(hdr, relayEnd) {
		r.ch = append(r.ch, traceMsg{hdr: hdr, fd: -1, name: "end"})
		r.s.channel = append(r.s.channel, "end")
		r.s.child = "ended"
		r.record("SendEnd", "-")
		return nil
	}
	a, _ := decodeRelayAddr(hdr) // ignored: setupRelay sends only headers encodeRelayAddr made
	// The descriptor the parent gets is a number far above any open one: readRelay closes
	// a refused one, and must close nothing real here.
	r.ch = append(r.ch, traceMsg{hdr: slices.Clone(hdr), fd: 1<<20 + fd, name: traceName(a)})
	r.s.channel = append(r.s.channel, traceName(a))
	r.pending = traceName(a)
	return nil
}

// closeFd completes a Hand: the listener was made and sent, and the child closes its copy
// (keepsFds: it does not).
func (r *traceRun) closeFd(fd int) {
	if !r.w.keepsFds {
		delete(r.open, fd)
	}
	r.s.held = slices.Sorted(func(yield func(string) bool) {
		for _, n := range r.open {
			if !yield(n) {
				return
			}
		}
	})
	if r.pending != "" {
		r.s.made = append(r.s.made, r.pending)
		r.s.child = "listening"
		r.record("Hand", r.pending)
		r.pending = ""
	}
}

func (r *traceRun) dropCaps() error {
	r.enter()
	if r.w.failDrop != nil {
		return r.w.failDrop
	}
	r.s.caps = false
	r.s.child = "dropped"
	r.record("DropCaps", "-")
	return nil
}

// child runs setupRelay, then what execWall does with its answer: a refusal ends the
// child; otherwise the wall, the exec, and the command's exit.
func (r *traceRun) child() {
	<-r.goCh
	bad := setupRelay(r, r.w.pairs, nsRefusal)
	r.skipped = "" // a refusal: the child exits without going on
	r.pause()
	if len(bad) > 0 {
		r.s.child, r.s.held = "failed", nil
		r.record("Fail", "-")
	} else {
		r.s.child = "walled"
		r.record("Wall", "-")
		r.s.child, r.s.cmdHeld, r.s.cmdCaps, r.s.ran = "running", slices.Clone(r.s.held), r.s.caps, true
		r.record("Exec", "-")
		r.s.child, r.s.held = "exited", nil
		r.record("Exit", "-")
	}
	r.over = true
	r.doneCh <- struct{}{}
}

// deliver says whether the parent takes the waiting message now.
func (r *traceRun) deliver() bool {
	switch r.w.schedule {
	case "eager":
		return true
	case "lazy":
		return r.over
	}
	return r.over || r.rng.IntN(2) == 0
}

// walk runs one walk and returns its records.
func walk(t *testing.T, w relayWalk) []string {
	t.Helper()
	r := &traceRun{w: w, open: map[int]string{}, nextFd: 10, bad: map[int]bool{},
		goCh: make(chan struct{}), doneCh: make(chan struct{})}
	r.s = traceState{child: "start", caps: true, parent: "receiving"}
	if seed, err := strconv.ParseUint(w.schedule, 10, 64); err == nil {
		r.rng = rand.New(rand.NewPCG(seed, 1))
	}
	r.record("Init", "-")
	go r.child()
	eof := false
	recv := func() ([]byte, int, error) {
		for {
			if len(r.ch) > 0 && r.deliver() {
				m := r.ch[0]
				r.ch, r.s.channel = r.ch[1:], r.s.channel[1:]
				return m.hdr, m.fd, nil
			}
			if !r.advance() && len(r.ch) == 0 {
				eof = true
				return nil, -1, io.EOF
			}
		}
	}
	want, _ := relayAddrs(w.pairs) // ignored: the second value marks the optional addresses, not an error
	check := func(a relayAddr, fd int) error {
		if r.bad[fd] && !w.noFilter {
			return errors.New("is not listening")
		}
		r.s.relayed = append(r.s.relayed, traceName(a))
		if r.bad[fd] {
			r.s.relayed[len(r.s.relayed)-1] = "bad"
		}
		r.record("Recv", "-")
		return nil
	}
	if w.noFilter {
		want = append(want, relayAddr{false, 9})
	}
	got, err := readRelay(recv, want, check)
	// What readRelay returns is what the record says the parent holds: the listeners served
	// on success, or the ones the caller closes on an error. A difference is the code and
	// the trace parting ways, whatever the model would accept.
	var returned []string
	for _, l := range got {
		n := traceName(l.addr)
		if r.bad[l.fd] {
			n = "bad"
		}
		returned = append(returned, n)
	}
	require.Equal(t, setOf(r.s.relayed), setOf(returned), "readRelay returned other listeners than the trace records as relayed")
	switch {
	case eof:
		r.s.parent, r.s.relayed = "refused", nil
		r.record("Eof", "-")
	case err == nil:
		r.s.parent = "relaying"
		r.record("Recv", "-")
	default:
		r.s.parent, r.s.relayed = "refused", nil
		r.record("Recv", "-")
	}
	for r.advance() {
	}
	r.s.parent, r.s.relayed, r.s.channel = "closed", nil, nil
	r.record("Done", "-")
	return r.recs
}

// relayWalks is every walk the log holds: each setting under each schedule.
func relayWalks(t *testing.T) [][]string {
	both := []loopbackPort{{loopBoth, traceAddrPort}}
	two := []loopbackPort{{loopV4, traceAddrPort}, {loopV6, traceAddrPort}}
	v6 := relayAddr{true, traceAddrPort}
	settings := []relayWalk{
		{pairs: both},
		{pairs: two},
		{pairs: both, failListen: map[relayAddr]error{v6: fmt.Errorf("bind: %w", syscall.EADDRNOTAVAIL)}}, // localhost, no ::1
		{pairs: both, failLo: syscall.EPERM},          // the AppArmor restriction
		{pairs: both, ifaces: []string{"lo", "eth0"}}, // not a namespace of its own
		{pairs: two, failListen: map[relayAddr]error{v6: syscall.EADDRINUSE}},
		{pairs: both, failSendAt: 1},
		{pairs: both, failDrop: syscall.EPERM},
		{pairs: both, injectAt: 1, injectKind: "unnamed"},
		{pairs: both, injectAt: 2, injectKind: "notlistener"},
	}
	var out [][]string
	for _, s := range settings {
		for _, sch := range []string{"eager", "lazy", "1", "2"} {
			s.schedule = sch
			out = append(out, walk(t, s))
		}
	}
	return out
}

func traceModule(walks map[string][][]string) string {
	var b strings.Builder
	b.WriteString(`------------------------------- MODULE RelayLog -------------------------------
(* The walks of cmd/nova-sandbox/relay_trace_test.go (TestRelayTracesAreBehavioursOfTheModel), *)
(* as Relay.tla's state after each action: the action and the pair it names, then child, made, *)
(* held, caps, channel, parent, relayed, cmdHeld, cmdCaps and ran. Written by that test         *)
(* (SANDBOX_UPDATE_LOG=1); RelayTrace.tla checks each walk is a behaviour of Relay.tla.          *)
(* BrokenKeepsListener is the same code over a kernel whose close keeps the child's copy, and   *)
(* BrokenNoFilter the same code with readRelay taking every address and every descriptor: each  *)
(* must be refused.                                                                              *)
R(a, p, child, made, held, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran) ==
    [a |-> a, p |-> p, child |-> child, made |-> made, held |-> held, caps |-> caps, channel |-> channel,
     parent |-> parent, relayed |-> relayed, cmdHeld |-> cmdHeld, cmdCaps |-> cmdCaps, ran |-> ran]
`)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for n := range walks {
			if !yield(n) {
				return
			}
		}
	}) {
		var ws []string
		for _, recs := range walks[name] {
			ws = append(ws, "    <<\n        "+strings.Join(recs, ",\n        ")+"\n    >>")
		}
		b.WriteString(name + " == <<\n" + strings.Join(ws, ",\n") + "\n>>\n")
	}
	b.WriteString("=============================================================================\n")
	return b.String()
}

// TestRelayTracesAreBehavioursOfTheModel renders the walks as the committed
// tla/RelayLog.tla and requires them to be the same; tla/RelayTrace.tla checks every
// record is a step of Relay.tla (tests/tla/check.sh). SANDBOX_UPDATE_LOG=1 rewrites it.
func TestRelayTracesAreBehavioursOfTheModel(t *testing.T) {
	t.Parallel()
	walks := relayWalks(t)
	kept := walk(t, relayWalk{pairs: []loopbackPort{{loopBoth, traceAddrPort}}, schedule: "lazy", keepsFds: true})
	open := walk(t, relayWalk{pairs: []loopbackPort{{loopBoth, traceAddrPort}}, injectAt: 1, injectKind: "unnamed", schedule: "eager", noFilter: true})
	// Every action of the model is in some walk, so a step the code cannot take is noticed.
	all := strings.Join(slices.Concat(walks...), "\n")
	for _, a := range []string{"Init", "LoUp", "Hand", "Skip", "SendEnd", "DropCaps", "Wall", "Exec", "Exit", "Fail", "Inject", "Recv", "Eof", "Done"} {
		assert.Contains(t, all, `R("`+a+`", `, "no walk takes %s", a)
	}
	assert.Contains(t, strings.Join(kept, "\n"), `R("Hand", "p4", "listening", {"p4"}, {"p4"}`, "the witness keeps a listener")
	assert.Contains(t, strings.Join(open, "\n"), `{"bad"}`, "the witness relays an address no --net-allow named")
	got := traceModule(map[string][][]string{"Walks": walks, "BrokenKeepsListener": {kept}, "BrokenNoFilter": {open}})
	const file = "tla/RelayLog.tla"
	if os.Getenv("SANDBOX_UPDATE_LOG") == "1" {
		require.NoError(t, os.WriteFile(file, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err)
	if string(want) != got {
		t.Errorf("the steps the code took are not the ones %s holds: the code and the model have drifted. "+
			"Change both together, then rewrite the log and run TLC on it; run: SANDBOX_UPDATE_LOG=1 go test -run TestRelayTracesAreBehavioursOfTheModel ./cmd/nova-sandbox && tests/tla/check.sh <jar> cmd/nova-sandbox/tla", file)
	}
}
