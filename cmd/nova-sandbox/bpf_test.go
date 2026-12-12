package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// data is the seccomp_data the interpreter evaluates against.
type data struct{ arch, nr, arg0, arg1, arg2, arg3 uint32 }

// verdict interprets the classic-BPF program the way the kernel does, for the opcodes
// the program uses, and returns its return value. A jump out of range or an unknown
// opcode fails the test: the kernel would reject that program.
func verdict(t *testing.T, p []sockFilter, d data) uint32 {
	t.Helper()
	field := map[uint32]uint32{offArch: d.arch, offNr: d.nr, offArg0: d.arg0, offArg1: d.arg1, offArg2: d.arg2, offArg3: d.arg3}
	var a uint32
	for pc := 0; pc < len(p); {
		in := p[pc]
		next := pc + 1
		switch in.Code {
		case bpfLdWAbs:
			v, ok := field[in.K]
			require.True(t, ok, "load of an unknown offset %d at %d", in.K, pc)
			a = v
		case bpfAndK:
			a &= in.K
		case bpfJeqK, bpfJgeK:
			hit := a == in.K
			if in.Code == bpfJgeK {
				hit = a >= in.K
			}
			if hit {
				next += int(in.Jt)
			} else {
				next += int(in.Jf)
			}
		case bpfJmpJA:
			next += int(in.K)
		case bpfRetK:
			return in.K
		default:
			t.Fatalf("unknown opcode %#x at %d", in.Code, pc)
		}
		require.Less(t, next, len(p), "jump out of range at %d", pc)
		pc = next
	}
	t.Fatal("ran off the end of the program")
	return 0
}

// Linux socket constants the cases use beyond bpf.go's.
const (
	sockDgram     = 2
	sockRaw       = 3
	sockSeqpacket = 5
	sockNonblock  = 0x800
	sockCloexec   = 0x80000
	afPacket      = 17
	afAlg         = 38
	afVsock       = 40
	afSMC         = 43
	ipprotoICMP   = 1
	ipprotoUDP    = 17
	ipprotoSCTP   = 132
	ipprotoMPTCP  = 262
	sysGetpid     = 39 // amd64; on arm64 172. Only "not a filtered number" matters.
)

var (
	allOpts   = []filterOpts{{}, {net: netClosed}, {net: netTCPOnly}}
	optsNames = []string{"default", "--net-deny", "--net-allow"}
)

const (
	A = secRetAllow
	E = secRetErrnoEPERM
	K = secRetKill
)

// TestSeccompFilter runs every rule through the interpreter, for each architecture's
// numbers and each set of flags. The want column is, in allOpts order: default,
// --net-deny, --net-allow.
func TestSeccompFilter(t *testing.T) {
	t.Parallel()
	for goarch, arch := range archTable {
		progs := make([][]sockFilter, len(allOpts))
		for i, o := range allOpts {
			progs[i], _ = buildFilter(arch, o)
		}
		sock := func(fam, typ, proto uint32) data {
			return data{arch: arch.audit, nr: arch.socket, arg0: fam, arg1: typ, arg2: proto}
		}
		pair := func(fam, typ uint32) data { return data{arch: arch.audit, nr: arch.socketpair, arg0: fam, arg1: typ} }
		for _, c := range []struct {
			name string
			d    data
			want [3]uint32
		}{
			{"wrong arch", data{arch: arch.audit ^ 1, nr: sysGetpid}, [3]uint32{K, K, K}},
			{"x32 nr", data{arch: arch.audit, nr: x32Bit | arch.socket, arg0: afInet}, [3]uint32{K, K, K}},
			{"getpid", data{arch: arch.audit, nr: sysGetpid}, [3]uint32{A, A, A}},
			{"ptrace", data{arch: arch.audit, nr: arch.ptrace}, [3]uint32{E, E, E}},
			{"io_uring_setup", data{arch: arch.audit, nr: arch.uringSetup}, [3]uint32{E, E, E}},
			{"io_uring_enter", data{arch: arch.audit, nr: arch.uringEnter}, [3]uint32{E, E, E}},
			{"io_uring_register", data{arch: arch.audit, nr: arch.uringRegister}, [3]uint32{E, E, E}},

			{"socket unix stream", sock(afUnix, sockStream, 0), [3]uint32{E, E, E}},
			{"socket unix dgram", sock(afUnix, sockDgram, 0), [3]uint32{E, E, E}},
			{"socket netlink", sock(afNetlink, sockRaw|sockCloexec, 0), [3]uint32{A, A, A}},

			{"socket inet tcp", sock(afInet, sockStream, 0), [3]uint32{A, E, A}},
			{"socket inet tcp explicit", sock(afInet, sockStream|sockNonblock|sockCloexec, ipprotoTCP), [3]uint32{A, E, A}},
			{"socket inet6 tcp", sock(afInet6, sockStream|sockCloexec, 0), [3]uint32{A, E, A}},
			{"socket inet udp", sock(afInet, sockDgram, 0), [3]uint32{A, E, E}},
			{"socket inet6 udp", sock(afInet6, sockDgram|sockNonblock, ipprotoUDP), [3]uint32{A, E, E}},
			{"socket inet icmp ping", sock(afInet, sockDgram, ipprotoICMP), [3]uint32{A, E, E}},
			{"socket inet raw", sock(afInet, sockRaw, ipprotoUDP), [3]uint32{A, E, E}},
			{"socket inet sctp stream", sock(afInet, sockStream, ipprotoSCTP), [3]uint32{A, E, E}},
			{"socket inet sctp seqpacket", sock(afInet6, sockSeqpacket, ipprotoSCTP), [3]uint32{A, E, E}},
			{"socket inet mptcp", sock(afInet, sockStream, ipprotoMPTCP), [3]uint32{A, E, E}},
			{"socket packet", sock(afPacket, sockRaw, 0x0300), [3]uint32{A, E, E}},
			{"socket smc", sock(afSMC, sockStream, 0), [3]uint32{A, E, E}},
			{"socket vsock", sock(afVsock, sockStream, 0), [3]uint32{A, E, E}},
			{"socket alg", sock(afAlg, 5, 0), [3]uint32{A, E, E}},

			{"socket netlink sock_diag", sock(afNetlink, sockRaw, 4), [3]uint32{A, E, E}},
			{"socket netlink uevent", sock(afNetlink, sockDgram, 15), [3]uint32{A, E, E}},

			{"sendto", data{arch: arch.audit, nr: arch.sendto, arg3: 0x40}, [3]uint32{A, A, A}},
			{"sendto fastopen", data{arch: arch.audit, nr: arch.sendto, arg3: msgFastopen | 0x40}, [3]uint32{A, A, E}},
			{"sendto fastopen in arg2 only", data{arch: arch.audit, nr: arch.sendto, arg2: msgFastopen}, [3]uint32{A, A, A}},
			{"sendmsg", data{arch: arch.audit, nr: arch.sendmsg, arg2: 0x4000}, [3]uint32{A, A, A}},
			{"sendmsg fastopen", data{arch: arch.audit, nr: arch.sendmsg, arg2: msgFastopen}, [3]uint32{A, A, E}},
			{"sendmmsg fastopen", data{arch: arch.audit, nr: arch.sendmmsg, arg3: msgFastopen}, [3]uint32{A, A, E}},
			{"sendmmsg", data{arch: arch.audit, nr: arch.sendmmsg, arg2: msgFastopen}, [3]uint32{A, A, A}},
			{"listen", data{arch: arch.audit, nr: arch.listen}, [3]uint32{A, A, E}},
			{"accept", data{arch: arch.audit, nr: arch.accept}, [3]uint32{A, A, E}},
			{"accept4", data{arch: arch.audit, nr: arch.accept4}, [3]uint32{A, A, E}},

			{"pair unix stream", pair(afUnix, sockStream|sockCloexec), [3]uint32{A, A, A}},
			{"pair unix seqpacket", pair(afUnix, sockSeqpacket|sockNonblock|sockCloexec), [3]uint32{A, A, A}},
			{"pair unix seqpacket plain", pair(afUnix, sockSeqpacket), [3]uint32{A, A, A}},
			{"pair unix raw", pair(afUnix, sockRaw), [3]uint32{E, E, E}},
			{"pair unix stream flags", pair(afUnix, sockStream|sockNonblock), [3]uint32{A, A, A}},
			{"pair unix dgram", pair(afUnix, sockDgram), [3]uint32{E, E, E}},
			{"pair inet", pair(afInet, sockStream), [3]uint32{A, E, E}},
		} {
			for i := range allOpts {
				assert.Equal(t, c.want[i], verdict(t, progs[i], c.d), "%s %s under %s", goarch, c.name, optsNames[i])
			}
		}
	}
}

// TestFilterNames: every rule the program holds is named, in the order it applies.
func TestFilterNames(t *testing.T) {
	t.Parallel()
	_, open := buildFilter(archTable["amd64"], filterOpts{})
	assert.Equal(t, []string{"kill: another architecture's syscall (i386, x32 compat)", "kill: an x32 syscall number",
		"eperm: ptrace", "eperm: io_uring_setup, io_uring_enter, io_uring_register", "eperm: socket(AF_UNIX)",
		"eperm: socketpair(AF_UNIX) unless SOCK_STREAM or SOCK_SEQPACKET", "allow: everything else"}, open, "AF_UNIX is refused under every set of flags")
	_, closed := buildFilter(archTable["amd64"], filterOpts{net: netClosed})
	assert.Contains(t, closed, "eperm: socket(AF_UNIX)")
	assert.Contains(t, closed, "eperm: socket of every family but AF_UNIX and AF_NETLINK (no TCP, UDP, raw or packet socket)")
	assert.Contains(t, closed, "eperm: socketpair of any family but AF_UNIX")
	assert.Contains(t, closed, "eperm: socketpair(AF_UNIX) unless SOCK_STREAM or SOCK_SEQPACKET")
	_, tcp := buildFilter(archTable["arm64"], filterOpts{net: netTCPOnly})
	assert.Contains(t, tcp, "eperm: socket(AF_INET or AF_INET6) unless SOCK_STREAM with protocol 0 or IPPROTO_TCP (no UDP, raw, ICMP, SCTP or MPTCP)")
	assert.Contains(t, tcp, "eperm: unshare and clone with a namespace flag, and setns (no namespace but the relay's)")
	assert.Contains(t, tcp, "enosys: clone3 (its flags cannot be read; libc falls back to clone)")
	assert.NotContains(t, closed, "enosys: clone3 (its flags cannot be read; libc falls back to clone)", "only --net-allow has the relay's namespace")
}

func TestFilterOptsOf(t *testing.T) {
	t.Parallel()
	assert.Equal(t, filterOpts{}, filterOptsOf(&wall{}))
	assert.Equal(t, filterOpts{net: netClosed}, filterOptsOf(&wall{netDeny: true}))
	assert.Equal(t, filterOpts{net: netTCPOnly}, filterOptsOf(&wall{netDeny: true, netAllow: []loopbackPort{{loopV4, 8080}}}))
	assert.Equal(t, filterOpts{minimal: true}, filterOptsOf(&wall{minimalRoots: true}))
	assert.Equal(t, filterOpts{net: netClosed, minimal: true}, filterOptsOf(&wall{netDeny: true, minimalRoots: true}))
}

// chmodModeArg is, per architecture, each chmod form's syscall number and the argument
// its mode is in, written out from the kernel's syscall tables and prototypes rather
// than read from archTable, so a form listed under the wrong argument fails here on
// any host: chmod(path, mode) and fchmod(fd, mode) carry it in 1, fchmodat(dirfd,
// path, mode) and fchmodat2(dirfd, path, mode, flags) in 2.
var chmodModeArg = map[string]map[uint32]int{
	"amd64": {90: 1, 91: 1, 268: 2, 452: 2}, // chmod, fchmod, fchmodat, fchmodat2
	"arm64": {52: 1, 53: 2, 452: 2},         // fchmod, fchmodat, fchmodat2 (no chmod)
}

// Under minimal SysV IPC, POSIX message queues, the keyring calls and every file
// metadata change are EPERM on both architectures and with every network flag; the
// default allows them. A 32-bit caller of the multiplexed ipc(2) is another audit arch
// and is killed either way.
func TestSeccompFilterMinimal(t *testing.T) {
	t.Parallel()
	const auditI386, sysIPCi386 = 0x40000003, 117
	for goarch, arch := range archTable {
		require.Len(t, arch.ipc, 18, goarch)
		require.Len(t, arch.keys, 3, goarch)
		require.Len(t, arch.owner, map[string]int{"amd64": 12, "arm64": 10}[goarch], goarch)
		require.Len(t, slices.Concat(arch.chmodArg1, arch.chmodArg2), map[string]int{"amd64": 4, "arm64": 3}[goarch], goarch)
		for i, o := range allOpts {
			open, _ := buildFilter(arch, o)
			o.minimal = true
			closed, names := buildFilter(arch, o)
			assert.Contains(t, names, "eperm: SysV shmget, shmat, shmctl, shmdt, msgget, msgsnd, msgrcv, msgctl, semget, semop, semctl, semtimedop and POSIX mq_open, mq_unlink, mq_timedsend, mq_timedreceive, mq_notify, mq_getsetattr")
			assert.Contains(t, names, "eperm: add_key, request_key, keyctl")
			assert.Contains(t, names, "eperm: chmod, fchmod, fchmodat, fchmodat2 with setuid, setgid or sticky in the mode")
			for _, nr := range slices.Concat(arch.ipc, arch.keys, arch.owner) {
				d := data{arch: arch.audit, nr: nr}
				assert.EqualValues(t, A, verdict(t, open, d), "%s nr %d under %s", goarch, nr, optsNames[i])
				assert.EqualValues(t, E, verdict(t, closed, d), "%s nr %d under %s minimal", goarch, nr, optsNames[i])
				assert.EqualValues(t, K, verdict(t, closed, data{arch: arch.audit, nr: x32Bit | nr}), "%s x32 nr %d", goarch, nr)
			}
			// chmod is allowed unless the mode carries setuid, setgid or sticky; the mode is
			// read from its own argument for each form, and the other argument is ignored.
			chmod := func(nr uint32, arg int, mode uint32) data {
				d := data{arch: arch.audit, nr: nr, arg0: 0o7777, arg1: 0o7777, arg2: 0o7777}
				if arg == 1 {
					d.arg1 = mode
				} else {
					d.arg2 = mode
				}
				return d
			}
			assert.ElementsMatch(t, slices.Concat(arch.chmodArg1, arch.chmodArg2), slices.Collect(maps.Keys(chmodModeArg[goarch])),
				"%s: the filter checks exactly the chmod forms", goarch)
			for nr, arg := range chmodModeArg[goarch] {
				{
					for mode, want := range map[uint32]uint32{0o755: A, 0o644: A, 0o777: A, 0: A, 0o4755: E, 0o2755: E, 0o1777: E, 0o6777: E, 0o7000: E} {
						assert.EqualValues(t, want, verdict(t, closed, chmod(nr, arg, mode)), "%s nr %d mode %o under %s minimal", goarch, nr, mode, optsNames[i])
						assert.EqualValues(t, A, verdict(t, open, chmod(nr, arg, mode)), "%s nr %d mode %o by default", goarch, nr, mode)
					}
				}
			}
			assert.EqualValues(t, K, verdict(t, closed, data{arch: auditI386, nr: sysIPCi386}), "i386 ipc(2)")
			assert.EqualValues(t, K, verdict(t, open, data{arch: auditI386, nr: sysIPCi386}), "i386 ipc(2)")
			for _, nr := range []uint32{sysGetpid, arch.socketpair} {
				assert.Equal(t, verdict(t, open, data{arch: arch.audit, nr: nr, arg0: afUnix, arg1: sockStream}),
					verdict(t, closed, data{arch: arch.audit, nr: nr, arg0: afUnix, arg1: sockStream}), "minimal changes nothing else")
			}
		}
	}
}

func TestAssembleRefusesABadJump(t *testing.T) {
	t.Parallel()
	assert.Panics(t, func() { assemble([]insn{{code: bpfJmpJA, jt: "nowhere"}}) })
	assert.Panics(t, func() { assemble([]insn{{label: "back", code: bpfRetK}, {code: bpfJmpJA, jt: "back"}}) })
}

// TestSeccompFilterNamespaces: under --net-allow the command lives in the relay's user and
// network namespace, and makes or enters no other. The AppArmor profile a restricted
// Ubuntu needs for the relay (allowing userns) is inherited by the command, which could
// otherwise make a nested user namespace with every capability in it. unshare and clone
// with a namespace flag and setns are refused; clone3, whose flags the filter cannot read,
// is ENOSYS, which glibc and Go take as the cue to use clone. Elsewhere nothing changes.
// The numbers are written out from the kernel's tables, not read from archTable.
func TestSeccompFilterNamespaces(t *testing.T) {
	t.Parallel()
	const enosys = 0x00050000 | 38
	nrs := map[string]struct{ unshare, setns, clone, clone3 uint32 }{
		"amd64": {272, 308, 56, 435},
		"arm64": {97, 268, 220, 435},
	}
	const (
		cloneThread = 0x003d0f00 // CLONE_VM|FS|FILES|SIGHAND|THREAD|SYSVSEM|SETTLS|PARENT_SETTID|CHILD_CLEARTID
		newUser     = 0x10000000
		newNet      = 0x40000000
		newNS       = 0x00020000
		newPid      = 0x20000000
		newTime     = 0x00000080
		cloneFS     = 0x00000200
		sigchld     = 17
	)
	for goarch, arch := range archTable {
		n := nrs[goarch]
		progs := make([][]sockFilter, len(allOpts))
		for i, o := range allOpts {
			progs[i], _ = buildFilter(arch, o)
		}
		d := func(nr, arg0 uint32) data { return data{arch: arch.audit, nr: nr, arg0: arg0} }
		for _, c := range []struct {
			name string
			d    data
			want [3]uint32
		}{
			{"unshare user", d(n.unshare, newUser), [3]uint32{A, A, E}},
			{"unshare net", d(n.unshare, newNet), [3]uint32{A, A, E}},
			{"unshare mount", d(n.unshare, newNS), [3]uint32{A, A, E}},
			{"unshare time", d(n.unshare, newTime), [3]uint32{A, A, E}},
			{"unshare fs only", d(n.unshare, cloneFS), [3]uint32{A, A, A}},
			{"setns", d(n.setns, 0), [3]uint32{A, A, E}},
			{"clone a thread", d(n.clone, cloneThread), [3]uint32{A, A, A}},
			{"clone a process", d(n.clone, sigchld), [3]uint32{A, A, A}},
			{"clone into a user namespace", d(n.clone, newUser|sigchld), [3]uint32{A, A, E}},
			{"clone into a pid namespace", d(n.clone, newPid|sigchld), [3]uint32{A, A, E}},
			{"clone3", d(n.clone3, 0), [3]uint32{A, A, enosys}},
		} {
			for i := range allOpts {
				assert.Equal(t, c.want[i], verdict(t, progs[i], c.d), "%s %s under %s", goarch, c.name, optsNames[i])
			}
		}
	}
}
