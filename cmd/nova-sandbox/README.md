# nova-sandbox

Run one command inside a kernel-enforced wall. You name the directories the
command may read and write, in addition to the system roots listed below, and
you can close its network. Linux uses Landlock and seccomp. macOS uses `sandbox-exec`.
Other systems are refused. Cd into a directory you grant before you run. The wall
grants no `/tmp`: unless you pass `TMPDIR` with `--env`, the command gets `TMPDIR`
(and `GOTMPDIR`) pointed at `.nova-sandbox-tmp` under the first `--write`.

A denial is the kernel's EPERM in the command's own output. The command replaces
the walled process. nova-sandbox waits until it exits, so a signal can be
reported: `nova-sandbox: command killed by signal N (exit 128+N)`, and the
status is 128+N. `nova-sandbox probe` confirms the wall before you trust a denial.

Words used below: the **wall** is the set of kernel restrictions applied to the
command. A **grant** is a directory you name with `--read` or `--write`. The
**system roots** are paths the command can always read and run, such as `/usr`,
`/bin`, `/lib` and `/etc`.

## Install

[Install one tool](../../docs/README.md#install-one-tool), choosing `tool=sandbox`.
The [shared guide](../../docs/README.md) covers choosing tools and trying them together.
Use Linux with Landlock or macOS. Before running work you do not trust, run
[`check`](#check-the-host-check) and [`probe`](#test-the-wall-probe) on that host;
read the individual probe results, including any untested checks. CPU, memory,
process counts and disk use are not limited by this tool.

## Run a command

```text
nova-sandbox [--read <dir>]... [--write <dir>]... [--net-deny [--net-allow <host:port>]...] [--gpu] [--env <name>]... [--system-roots default|minimal] -- <cmd> <args...>
```

| Flag | Effect |
|---|---|
| `--read <dir>` | Read, list and run files beneath the directory. |
| `--write <dir>` | Also create, change, rename and delete beneath it. |
| `--net-deny` | Close the network, or refuse to start if the host cannot. |
| `--net-allow <host:port>` | Under `--net-deny`, allow TCP connect to one loopback pair: `localhost:<port>` (both families), `127.0.0.1:<port>` or `[::1]:<port>`, port 1-65535. Repeatable. Linux runs the command in a network namespace of its own and relays each named pair to the same address and port outside; a kernel that gives nova-sandbox no usable user namespace refuses the run (`net_unenforceable`, exit 125). macOS permits TCP to that port on the pair's loopback family and on the machine's own addresses of that family. UDP stays closed. See [Linux network and seccomp rules](#linux-network-and-seccomp-rules). |
| `--gpu` | macOS only: allow Metal and video services. On Linux, use `--write /dev/dri`. |
| `--env <name>` | Pass this variable by name. `PATH`, `HOME`, `LANG` and `TERM` pass without it. Repeatable. An unset name is refused. |
| `--system-roots minimal` | Drop the broad system roots: `/opt` on Linux, `/opt/homebrew` and `/opt/local` on macOS. A toolchain there is reachable only by its own `--read`. On Linux, `/dev` is narrowed to named devices, `/dev/shm` is closed, and SysV IPC, POSIX message queues, the keyrings, chown, xattr changes and setuid, setgid or sticky by chmod are refused. `default`, or no flag, keeps every root. See [System roots](#system-roots) and [What minimal refuses](#what---system-roots-minimal-refuses-on-linux). |

Flags go before `--`; everything after it is the command. Directories must be
absolute and exist. A missing `--write` names `mkdir -p` of that path. A path
that exists and is not a directory keeps its refusal and does not name mkdir.
The command must lie under a system root or a grant, so for a program in
`~/bin`, add `--read ~/bin`. The working
directory has to be a system root or a grant. Otherwise the run refuses with
exit 125, not 2: `<cwd> is outside the wall; cd <granted dir> or add --read <cwd>`.
Before the command starts, and on that refusal, stderr gets one line.
`WALL grants=none net=open` means you named no directory and the network is open.
`net=denied` means you passed `--net-deny`. Reads and writes are listed when you
named them. The environment kept is `PATH`, `HOME`, `LANG` and `TERM` (plus positive-integer
`NOVA_RESERVE_CPUS`, `GOMAXPROCS`, `CARGO_BUILD_JOBS`, `RAYON_NUM_THREADS` and `CMAKE_BUILD_PARALLEL_LEVEL`
when set by `nova-reserve`).
`--env <name>` passes another by name; the value stays in the environment and is
never an argument. An unset name is refused. Point `HOME` inside a `--write`.
`TMPDIR`, unless `--env` passes it, and `GOTMPDIR`, unless `--env` passes it or
`TMPDIR`, name `DIR/.nova-sandbox-tmp` under the first `--write DIR`, made 0700
if missing; with no `--write` they are left unset. The directory and what the
command leaves in it stay after the run (add it to a checkout's `.gitignore`);
a first `--write` the caller cannot write to is refused (`scratch`).

```sh
work_dir=$(mktemp -d)
cd "$work_dir"
nova-sandbox --write "$work_dir" --net-deny -- /bin/sh -c 'printf "hello\n" > result.txt'
cat result.txt
```

`cat` prints `hello`. The exit status is the command's own. A Go toolchain outside the system roots
needs `--read "$(go env GOROOT)"`. A Go build also needs
`--env GOCACHE --env GOMODCACHE --env GOPROXY` (its `TMPDIR` and `GOTMPDIR` default
inside the first `--write`; pass `--env TMPDIR` to choose another). Put
`GOCACHE` inside a `--write`, and a populated `GOMODCACHE` inside a `--read`.
Set `GOPROXY=off` for a build from that cache with `--net-deny`; `GOPROXY` is
a module-download setting, not a filesystem path. `HOME` is kept.

## Check the host: `check`

```sh
nova-sandbox check
```

```text
CHECK OK backend=landlock abi=4 net=enforceable note=landlock abi 4; seccomp available; net-deny landlock_tcp+seccomp; signals scoped to the wall at abi 6+; net-allow relayed from a network namespace of its own
next: nova-sandbox probe
```

Exit 1 prints `CHECK FAILED ... reason=...`. `net=unavailable` means
`--net-deny` will be refused here. On Linux `check` starts nova-sandbox in a
user and network namespace and sets `lo` up there, as a `--net-allow` run does
first; where that fails the note ends in `net-allow refused: no usable user
namespace for this program (<why>)` instead, and `--net-allow` runs are refused.

## Test the wall: `probe`

```sh
nova-sandbox probe
```

The final three lines on Linux can be:

```text
PROBE STEP name=dns_control expect=allow got=allow
PROBE STEP name=dns_deny expect=deny got=deny
PROBE OK backend=landlock abi=4
```

`probe` walls test children in a scratch directory and prints one
`PROBE STEP name=<step> expect=allow|deny got=<result>` line per step (20 on
Linux). `got` can also be `wall_refused` or `untested` (with a `note=`, and it
proves nothing). The last line is `PROBE OK` (exit 0) or `PROBE FAILED` (exit 1).

## List the system roots: `roots`

```sh
nova-sandbox roots --system-roots minimal
```

On a Linux host this prints:

```text
/usr ro
/bin ro
/sbin ro
/lib ro
/lib64 ro
/etc ro
/run/systemd/resolve ro
/proc ro
/dev/zero ro
/dev/full ro
/dev/random ro
/dev/urandom ro
/dev/null rw
/dev/tty rw
shm=none
```

Each line is `<absolute path> ro` or `<absolute path> rw`, separated by one space,
in the order the wall grants them; the last line is `shm=host` or `shm=none`.
`ro` is read, list and run; `rw` also writes (a device file, or `/dev/shm`).
`shm=host` means the wall reads and writes the host's `/dev/shm`, which every
wall on the host shares (Linux, `--system-roots default`); `shm=none` means it
has none (Linux under `minimal`, and macOS in either mode, whose profile grants
no POSIX shared memory). A root this host lacks is not printed; the
`resolv.conf` directory (Linux) and the `xcode-select` directory (macOS) are,
when the wall would grant them. macOS's literal links (`/`, `/etc`, `/tmp`,
`/var`), granted by name and not as subtrees, are not listed. Without
`--system-roots`, the default is printed. `roots` runs nothing and applies no
wall; exit 0, or 2 for a malformed invocation.

## Refusals

`nova-sandbox`, `help`, `-h` and `help -h` print usage and exit 0. `help <verb>` and
`<verb> -h` print that verb's usage. Any other argument to `help` exits 2.
A malformed command line exits 2 with one line naming every problem:

```text
nova-sandbox: <reason>: <text>; run: nova-sandbox -h
```

```sh
nova-sandbox --read -- true || echo "exit $?"
```

```text
nova-sandbox: bad_value: --read wants an absolute path, got "--"; run: nova-sandbox -h
exit 2
```

A wall that cannot start prints `SANDBOX REFUSED reason=<reason>: <text>`, for
example `SANDBOX REFUSED reason=not_found: nosuchcmd is on no PATH entry or does not exist`.
If the command is killed by signal N, stderr gains
`nova-sandbox: command killed by signal N (exit 128+N)` and the status is 128+N.

| Reason | Exit | Cause and next step |
|---|---|---|
| `bad_flag` | 2 | Unknown flag or missing value. Read `nova-sandbox -h`. |
| `bad_value` | 2 | A flag's value starts with `--`, so the flag took the next flag or `--`. Give the flag its value. |
| `no_command` | 2 | No `--`, or nothing after it. Put the command after `--`. |
| `bad_read`, `bad_write` | 2 | Directory is relative, missing or has unsupported characters, or the command is outside every grant. A missing `--write` names `mkdir -p`. Create it, use its absolute path, or `--read` the command's directory. |
| `cwd` | 125 | The working directory is outside the system roots and every grant. cd into a granted directory, or add `--read` of the working directory. Exit 2 is the tool's usage code, so this refusal is not 2. |
| `bad_net` | 2 | `--net-allow` without `--net-deny`, or a value that is not one loopback pair: a host other than `localhost`, `127.0.0.1` or `[::1]`, a wildcard, a range, a list, port 0, a sign or a leading zero. The refusal names which. |
| `bad_gpu` | 2 | `--gpu` on Linux. Use `--write /dev/dri`. |
| `bad_env` | 2 | `--env` is not a name of letters, digits and underscores, or the name is unset on a run. Set it in the environment; the value is never an argument. |
| `not_found` | 127 | Command is on no PATH entry. Fix PATH or the path. |
| `not_executable` | 126 | Not an executable file. Fix its permissions. |
| `scratch` | 125 | The default `TMPDIR`, `.nova-sandbox-tmp` under the first `--write`, is a file or link, or could not be made. Remove it (`run: rm <dir>`), or pass `--env TMPDIR` naming a directory inside a `--write`. |
| `no_sandbox`, `no_seccomp`, `net_unenforceable`, `sandbox_failed` | 125 | The host cannot apply the wall. Run `check` and use a host that can. Under `--net-allow` on Linux, `net_unenforceable` means this kernel gives nova-sandbox no usable user namespace for the relay; the text says why and ends in `run: nova-sandbox check`. |
| `survivors` | 125 | Linux: after the command exited, processes it started could not be killed in 500 rounds (for example stuck in uninterruptible sleep). Their pids are listed. |

## Guarantees

- Outside the system roots and your grants, the command cannot open, list, run, create, rename or delete files. It can write only beneath `--write` grants, plus `/dev/null`, `/dev/tty` and, on Linux, `/dev/shm` (not under `--system-roots minimal`).
- Restrictions pass to every child process. On Linux no process the command started outlives the run (see Reference).
- Without `--net-deny` the network is unrestricted. With it, Linux allows no TCP, UDP or raw sockets, and macOS no outbound IP or DNS socket. Names in `/etc/hosts` resolve on Linux. If the host cannot enforce this, the tool refuses to start.
- With `--net-allow`, Linux allows TCP connect to each named loopback pair and to nothing else: the command's network namespace holds only `lo`, and nova-sandbox relays the pair to the same address and port outside. Listen, accept, TCP Fast Open and making or entering a namespace are refused. A kernel that will not give nova-sandbox the namespace refuses the run; it never opens the port on every address. macOS allows TCP to the pair's port on its loopback family and on the machine's own addresses of that family, never a remote host.
- Linux also refuses `ptrace`, `io_uring` and Unix-domain sockets (syslog, D-Bus and agents fail). No flag opens them.

## Limits

- Needs Linux 5.13 or later with seccomp filter mode (Landlock; `--net-deny` needs ABI 4). `check` reports yours.
- CPU, memory, processes and disk use are not limited.
- nova-sandbox waits for the command, in the same process group, so a terminal read keeps working. SIGINT, SIGTERM, SIGHUP and SIGQUIT are forwarded to the command. On Linux every process the command started is killed and reaped before nova-sandbox returns, unless the waiter itself is killed by SIGKILL. On macOS a process the command backgrounds keeps running after it returns, and SIGKILL of the waiter can leave the command running. See Reference below.

## Reference

### What the command receives

`PATH`, `HOME`, `LANG` and `TERM` are kept. `--env <name>` passes another
variable by name; the value is never an argument. A name that is not letters,
digits and underscores, or that is unset, is `bad_env` (exit 2), and
it is reported together with every other problem. `TMPDIR` and `GOTMPDIR` default to
`.nova-sandbox-tmp` under the first `--write` unless `--env` passes them. A Go build
passes `GOCACHE`, `GOMODCACHE` and `GOPROXY` with `--env`. `GOCACHE` points inside a
`--write`; a populated `GOMODCACHE` points inside a `--read`. `GOPROXY=off`
prevents module downloads for a cache-only build under `--net-deny`. `HOME` is kept.

### What a run prints

Once the wall has been built, stderr gets one `WALL` line before the command,
and the same line when the working directory is refused. `grants=none` means no
`--read` and no `--write`. Otherwise the line lists `read=` and `write=`.
`net=open` unless `--net-deny` was set, in which case it is `net=denied`.
Under `--system-roots minimal` the line ends `roots=minimal`. System roots are
not listed.

A working directory outside the system roots and every grant is `cwd` (exit 125,
not 2). The text is `<cwd> is outside the wall; cd <granted dir> or add --read <cwd>`.
A missing `--write` includes `mkdir -p` of that path. A path that exists and is
not a directory gets a different text that does not say mkdir.

The parent stays for the command's lifetime and in the same process group as
the command, so a terminal read is not stopped. The child is a re-exec of this
binary (`wall-apply`, not a public verb) that applies the wall and execs in
place. A command killed by signal N makes the parent print
`nova-sandbox: command killed by signal N (exit 128+N)` and exit 128+N.
SIGINT, SIGTERM, SIGHUP and SIGQUIT delivered to the waiter are forwarded to
the command's pid.

On Linux nothing the command started outlives the run, in every mode. The
waiter is a child subreaper (`PR_SET_CHILD_SUBREAPER`), so a process the
command backgrounds, double-forks or moves to a new session is reparented to
it, not to init. When the command exits, by itself or after a forwarded
signal, the waiter SIGKILLs every process still below it (through a pidfd,
which cannot hit a later process given the same pid), reaps them, and repeats
until none is left, so a process that keeps forking is outrun: SIGKILL stops
each generation from forking again. Only then does it exit with the command's
status. A process still there after 500 rounds is a refusal:
`SANDBOX REFUSED reason=survivors: processes the command started outlived it
and could not be killed (<n> named): [<pids>]`, exit 125 (a child `/proc` never
listed is refused with none named). A daemon the command starts
therefore ends with the run; start it outside the wall if it must stay.
The four signals stay caught until the reaping is over, so a second Ctrl-C or
SIGTERM does not stop it halfway. The reaping ends when the waiter has no
child left (`wait4` reports `ECHILD`), not on a list from `/proc`, which can
miss a process that is forking. While the command runs, an orphan that exits
stays a zombie of the waiter until the command ends, and a zombie counts
against a cgroup's `pids.max`; a long command that leaves many short-lived
orphans should run under a cap with room for them.

The child is started with `Pdeathsig` SIGKILL, so when the waiter dies for
any reason, including SIGKILL, the kernel kills the command. Its other
processes are then reparented to init or the nearest subreaper above the
waiter, and nothing kills them: a waiter killed by SIGKILL is the one way a
process can outlive a Linux wall. Kill the waiter with SIGTERM, which is
forwarded and then followed by the reaping above.

On macOS there is no subreaper and no `Pdeathsig`. A process the command
backgrounds is reparented to launchd when its parent exits and keeps running
after nova-sandbox returns; a process-group kill would also hit the waiter's
own pipeline, which shares the group so a terminal read keeps working, and is
escaped by `setsid`, so none is done. The four signals above are forwarded
only while the waiter is alive. SIGKILL of the waiter is not caught, and the
command can keep running.

`check` OK is followed by the line `next: nova-sandbox probe`.

### System roots

The command can always read and run these paths.

| OS | Paths |
|---|---|
| Linux | `/usr /bin /sbin /lib /lib64 /etc /opt /dev /proc /run/systemd/resolve` and the directory of `resolv.conf` |
| macOS | `/System /usr /bin /sbin /opt/homebrew /opt/local /Library /private/etc /private/var/select /private/var/db/timezone /dev` and the `xcode-select` directory |

`--system-roots minimal` drops the broad roots, those a host fills with
whatever it installs: `/opt` on Linux, and `/opt/homebrew` and `/opt/local` on
macOS. What the command needs to start (the loader, libraries, `/etc`,
`/proc`) stays. A `--read` beneath a dropped root grants that directory and
nothing beside or above it, so a wall can see one toolchain in a shared SDK
without the rest of it:

```sh
nova-sandbox --system-roots minimal --read /opt/nova/sdk/zig-0.17.1 --write "$work_dir" --net-deny -- ~/sdk/bin/zig version
```

A symlink to a granted directory resolves. Under `minimal` the directory of
`resolv.conf` is not granted when it lies under a dropped root. On Linux,
Landlock does not fence `stat`: a path outside the wall can still be stat'd
(`ls -ld`, `test -e`), so its name, size, mode and times are visible, while its
contents and listing are denied. `readlink` and extended attributes are not
fenced either, so a symlink outside the wall shows its target. This holds for
every path outside the wall, not only under a dropped root. Under `minimal`, the
xcode-select developer directory is still granted when it lies under a dropped
root (it is judged against the wall's own roots), so a host whose xcode-select
points under /opt/homebrew or /opt/local opens that one directory. Name each
tool directory in `--read`, never a parent like `~/sdk` (a grant through a
symlink widens to its target), and run tools by absolute path: with a
toolchain's directory closed, a bare command name can fall through PATH to a
system copy of the tool.

On Linux, `minimal` also replaces the `/dev` root with the devices a command
opens by name: `/dev/null` and `/dev/tty` (read and write), `/dev/zero`,
`/dev/full`, `/dev/random` and `/dev/urandom` (read). `/dev/stdin`, `/dev/stdout`,
`/dev/stderr` and `/dev/fd/N` still work: they lead into `/proc`. `/dev/shm`
is neither readable nor writable. It is one directory for every process on the
host, so in the default wall a command can leave a file there for the next wall
to read, and read what any same-uid process keeps there. `/dev/pts` is closed
too: other sessions' terminals are there.

Without `/dev/shm`, POSIX shared memory and named semaphores fail with
`EACCES`: `shm_open(3)` and `sem_open(3)` and everything built on them. In
Python, `multiprocessing.Lock`, `Queue`, `Event` and `shared_memory` fail,
while a `spawn` `Process` with no shared state runs (`multiprocessing.Pool`
already fails in the default wall). Chromium, PostgreSQL's POSIX dynamic shared
memory and anything else that uses `shm_open` fail the same way. Go, the JVM
(Java 21: `java -version`, single-file and compiled programs, threads), zig and
ordinary Python programs were measured to run. No wall gets a private
`/dev/shm`: glibc finds it at a fixed path with no variable to point it
elsewhere, and replacing the path would need a mount namespace, which the
fleet's Linux hosts do not allow unprivileged. A run that needs shared memory
can name `--write /dev/shm`, which reopens the shared directory for that wall.

On Linux each Landlock ABI adds a rule: 2 rename across directories, 3
truncate, 4 TCP, 5 ioctl on devices, 6 signal and abstract-socket scope.

### Linux network and seccomp rules

`--net-deny` needs Landlock ABI 4 or later and seccomp filter support. Landlock
restricts TCP connections and binds; seccomp blocks creation of other network
sockets. With no allowed port, IP sockets are denied. Local `NETLINK_ROUTE`
queries remain available for interface information. Unix-domain sockets
follow the separate rules below.

With `--net-allow`, Landlock's network rule names a TCP port and never an
address, so on its own it would open the port on every address, remote hosts
included. nova-sandbox therefore starts the command in a user and network
namespace of its own, whose only interface is `lo`. Before the wall is
applied, its hidden child (uid and gid mapped to themselves, and
`CAP_NET_ADMIN`, `CAP_NET_BIND_SERVICE` and `CAP_SETPCAP` inside that
namespace only) sets `lo` up, checks that `lo` is its only interface, listens
on each named pair (`127.0.0.1:P`, `[::1]:P`, or both for `localhost:P`; a
`localhost` pair on a namespace with no `::1` keeps its IPv4 half), hands each
listener to nova-sandbox over a unix socket pair and closes its own copy, then
drops every capability, the bounding set first, on the thread that execs.
nova-sandbox takes a listener only for a pair it named itself, and only once
the kernel says it is a listening TCP socket bound to that very address and
port; a hand-over that went wrong relays nothing and prints

```text
nova-sandbox: --net-allow relay: <error>; nothing is relayed; run: nova-sandbox check
```

It accepts on each listener and connects every connection to the same
address and port in the host's namespace, at most 64 at once (a guess: far
above what a client of one local service opens); past that, connects wait in
the kernel's backlog until one ends. Everything it holds is closed when the
command is gone. The command holds no listener, no capability and no route
out: another port, another loopback address (`127.0.0.2`), the machine's own
LAN address and any remote host are unreachable, and `[::ffff:127.0.0.1]` is
not `127.0.0.1`. UDP, raw sockets and other network protocols remain denied.
Listening, accepting connections and TCP Fast Open are also refused, and so
are `unshare` and `clone` with a namespace flag and `setns`; `clone3` returns
`ENOSYS` (its flags cannot be read), and glibc and Go fall back to `clone`.

The namespace needs a kernel that gives nova-sandbox unprivileged user
namespaces. Ubuntu with `kernel.apparmor_restrict_unprivileged_userns=1` makes
the namespace and then denies every capability in it unless an AppArmor
profile allows the program `userns`; `lo` cannot come up, and the run is
refused (`net_unenforceable`, exit 125) before the command starts. An AppArmor
profile attached to the binary's own path, owned by root and writable by no
one else, that allows `userns` (nova-fleet's `sandbox-apparmor` play installs
one) lets it. Only `EPERM`, `EACCES` or `ENOSPC` at the start are that
refusal; any other failure to start the child is `sandbox_failed`, naming the
errno. `--net-allow` never falls back to opening the port on every address.

Under `--net-deny`, ordinary DNS over UDP is unavailable. Names in
`/etc/hosts` work; with an allowed port, a command can use a resolver that
supports TCP on that port. Without `--net-deny`, network access is unrestricted.

From ABI 6, signals and abstract Unix sockets are scoped to processes created
inside the wall. Earlier ABIs do not provide that scope. The seccomp
socket restriction still applies on those hosts.

Seccomp refuses Unix-domain socket creation except connected socket pairs
(`socketpair` of `SOCK_STREAM` or `SOCK_SEQPACKET`; cargo's jobserver and rustc
use the latter), and no flag lifts that. A pair is anonymous: nothing outside
the process tree can connect to it. Landlock does not check a Unix connection
against filesystem grants, so an open socket family would reach every local
service by path. Local services that need Unix-domain sockets will fail.
This includes syslog, socket-based NSS lookups, D-Bus and agents. Plain
`/etc/passwd` lookups remain available. DNS also depends on the network flags.

Seccomp also refuses `ptrace` and `io_uring`. Without seccomp filter mode,
the wall refuses to start (`no_seccomp`) and `check` fails.

### What `--system-roots minimal` refuses on Linux

Beyond the roots and `/dev` above, `minimal` refuses some of the calls
Landlock does not check, by which one wall could leave data for a later wall of
the same uid. It does not close every such channel; what stays open is listed
below. The seccomp filter returns `EPERM` for:

- SysV IPC: `shmget`, `shmat`, `shmctl`, `shmdt`, `msgget`, `msgsnd`,
  `msgrcv`, `msgctl`, `semget`, `semop`, `semctl`, `semtimedop`. These are named
  by key or number, not by a path.
- POSIX message queues: `mq_open`, `mq_unlink`, `mq_timedsend`,
  `mq_timedreceive`, `mq_notify`, `mq_getsetattr`. In the default wall,
  `mq_open` with `O_CREAT` returns `EACCES` (the mqueue filesystem is under no
  grant), but the kernel has made the named queue by then, and it outlives the
  wall; `mq_unlink` of a queue succeeds. So a default wall can create and delete
  queue names another wall can test for, and each leaked queue counts against
  the uid's `RLIMIT_MSGQUEUE`.
- The keyrings: `add_key`, `request_key`, `keyctl`. The uid's user keyring is
  shared by every process of the uid.
- A file's owner and extended attributes: `chown`, `fchown`, `lchown`,
  `fchownat`, `setxattr`, `lsetxattr`, `fsetxattr`, `setxattrat`,
  `removexattr`, `lremovexattr`, `fremovexattr`, `removexattrat` (arm64 has only
  the `*at` and `f*` forms). Landlock does not check these.
- A mode with setuid, setgid or sticky: `chmod`, `fchmod`, `fchmodat` and
  `fchmodat2` are refused when the mode has any of `07000`, read from the call's
  mode argument. Any other mode is allowed.

`chmod` without those bits and every time change (`utime`, `utimes`,
`futimesat`, `utimensat`) stay allowed: GNU ld, CMake, the .NET apphost and
NuGet chmod their output, and installers such as zig's set times. Landlock does
not check either on a path, so under `minimal`, exactly as in the default wall,
they reach any file the wall's uid owns, granted or not: a wall can set the
mode bits and the times of a file outside every grant, and a later wall can
read them back by `stat`. One time call carries about 128 bits (two
timestamps). Also open under `minimal`:

- `mknod` and `open` or `mkdir` with setuid, setgid or sticky in the creation
  mode, inside a `--write`: only `chmod` is filtered.
- `FS_IOC_SETFLAGS` (`chattr` flags such as `nodump` or `noatime`) on any file
  the wall can open and the uid owns.

A caller that needs these closed must run the wall under a uid that owns
nothing the wall should not touch.

A private IPC namespace or keyring would need unprivileged user namespaces,
which the fleet's Linux hosts refuse. A 32-bit caller (the multiplexed
`ipc(2)` included) is another architecture and is killed like every such call.

What this costs under `minimal`: no `chown` and no xattr change on any file,
those in the wall's own `--write` included; no setuid, setgid or sticky by
`chmod`; no SysV shared memory or message queues (some database servers, X11
MIT-SHM); no kernel keyring.

Nor does `minimal` close channels between walls that run at the same time:
`flock` and other locks on a file both can read, `/proc/<pid>` (`cmdline`,
`comm`, `stat` of the other's processes), `inotify` and `futex` on a shared
file, CPU, memory and disk timing, and loopback TCP without `--net-deny`.
Trials must run under `--net-deny`.

### Probe steps

Each step prints `PROBE STEP name=<step> expect=allow|deny got=<what happened>`.

The probe makes temporary `in` and `out` directories and runs a small set of
checks through the same binary. It removes those directories afterward.

| Step | Expected result |
|---|---|
| `write_outside_control` | An unwalled write succeeds. |
| `write_inside` | A write inside the grant succeeds. |
| `write_outside` | A write outside the grant is denied. |
| `read_outside` | A read outside the grant is denied. |
| `read_named` | An added read grant permits the read. |
| `unix_control` | An unwalled connection to the probe's Unix-domain listener succeeds. |
| `unix_deny` | The same connection, outside the grants, is denied inside the wall. |
| `net_control` | A connection to the probe's TCP listener succeeds. |
| `net_deny` | The connection is denied under `--net-deny`. |
| `tcp_allow`, `tcp_other_deny` | The selected TCP port is allowed; another port is denied. |
| `udp_control`, `udp_deny`, `udp_deny_allowmode` | UDP works in the control case and is denied at the ungranted port in the restricted cases. |
| `tfo_control`, `tfo_deny` | Linux TCP Fast Open control and denial checks. |
| `listen_control`, `listen_deny` | Linux listening control and denial checks under an allowed-port rule. |
| `dns_control`, `dns_deny` | DNS works in the control case and is denied with network restrictions. |

Each step prints its expected and observed result. A mismatch adds `FAIL`.
The final line is `PROBE OK` or `PROBE FAILED`; exit codes are 0 and 1.
Setup failures also exit 1 with a reason. Linux has up to 20 steps; platform
support and control results determine which can run. The probe uses local
listeners and performs a DNS lookup.

Where TCP restrictions are unavailable, `net_deny` reports `got=wall_refused`
with a note and does not fail the probe. Where `--net-allow` is refused (no
usable user namespace, as `check` says), `tcp_allow`, `tcp_other_deny`,
`udp_deny_allowmode` and `listen_deny` report `got=wall_refused` the same way. Read the step results as well as the
exit code. A failed DNS or Fast Open control makes the corresponding denial
check `untested`, with an explanation. So does a Unix socket or UDP listener the
probe cannot set up for itself, such as a socket path too long under a deep
`TMPDIR`. These checks cover their named
operations, not every possible use.
