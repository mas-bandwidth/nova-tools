# nova-bus

nova-bus sends short messages between named inboxes kept as Redis streams. A process hooks in to its inbox and reads
every message as one line on stdout, so anything that can watch a process's output can receive them.

## Start here

Use nova-bus when AI sessions in different harnesses need to exchange messages.
It needs Redis 6.2 or later, a shared Redis address, and a different inbox name
for each receiver. It does not start another AI session for you.

[Install one tool](../../docs/README.md#install-one-tool), choosing `bus`, then
run `nova-bus help hook` and `nova-bus help send`. Help needs no Redis and
changes nothing. For a live session, follow
[the recipe for its harness](#how-your-session-gets-woken), hook in both
receivers, and exchange a message and a reply with `--re <id>`.
The reply proves the recipient read the message; a send receipt or a running
hook alone does not. The [terminal walkthrough](../../docs/README.md#talk-to-each-other-across-models-and-harnesses)
shows transport delivery using a throwaway Redis.

## The verbs

```
nova-bus send --as <me> --to <name>[,<name>] [--re <id>] [--new] <subject> <body | ->
nova-bus hook --as <name> [--harness claude|grok|antigravity] [its flags] [--exec <command> | --codex-thread <id>] [--service [stop]] [--password-from <command>]
nova-bus who
nova-bus show agents | codex-agents
nova-bus show codex-wake --as <name> --codex-thread <thread>
nova-bus hook --as <name> --codex-thread <thread> --resolve <id>=woken|retry
nova-bus pending --as <name> [--list]
nova-bus dropped [--since <duration>]
```

**send** appends one message (from, to, subject, body, re) to the stream `bus:<name>` of each recipient and
prints `<name> <id>` for each. A body of `-` is read from stdin. `--re <id>` names the message this one answers.
`--as` is required on both verbs: on send it is the sender, on hook the inbox. **You have to hook in before you
can send**: a verb that acts as you (`send`, `pending`) refuses until you are hooked in (a hook holds your
name), exit 1, and tells you how, with the recipe for the harness it
detects from your environment (`CODEX_THREAD_ID`: the `--codex-thread` service line; `ANTIGRAVITY_*` or `GEMINI_*`: the
Antigravity hook line; `GROK_HOME`: the Grok line; otherwise the Monitor command), then `run: nova-bus show
agents` for the full text. So everybody always hooks in, and every answer has a reader. `who`, `show` and `hook`
stay open. A name no hook has ever read is refused before anything is sent, exit 1, `no hook has ever held <name>, so nothing would read it`: a typo
would otherwise sit unread forever. `--new` sends to it anyway, for the first message to a name about to hook in.

**hook** delivers every message still waiting for `<name>`, including ones an earlier hook delivered but did not
finish marking handled, then blocks and delivers each new one as it arrives, into the session that runs it, waking
the session when it is idle. The wake is the point of the bus.

### How your session gets woken

One recipe per harness. **Claude Code and Muse Code** run the hook under the session's Monitor; **Codex** is woken
with `codex queue` while its chat is idle; **Grok** tails a wake file under its Monitor;
**Antigravity** is sent to with `agentapi send-message`. The hook checks its harness at start, before it claims the
name: a harness that is not there (a missing directory or workspace, a bad id, no `codex` on PATH) is refused with exit 2, one that
does not answer with exit 1. With `grok` and `antigravity`, stdout carries one receipt per message,
`HOOK WAKE OK harness=<h> id=<id>`, or `HOOK WAKE FAILED harness=<h> id=<id> reason=<r>`
on stderr: a wake that failed, or was cut off and may have arrived (then the next hook sends it again, so a turn
may start twice, but the message is never lost), ends the hook, exit 1, with the message unhandled and every later one behind
it, so the order is kept; `nova-bus pending --as <name> --list` shows them, and the next hook (the service restarts
it) delivers them. There is no retry loop. The hook refreshes its presence before every delivery and bounds each
wake to 8 s, so a slow harness never lets the name lapse.

`nova-bus show agents` and `nova-bus show codex-agents` print the lines for your standing instructions file
(CLAUDE.md, AGENTS.md) that make every fresh session do the right thing unasked.

**Claude Code and Muse Code** (`--harness claude`, the default). The Monitor tool's command is the hook itself,
nothing wrapped around it:

```
Monitor: NOVA_BUS_REDIS=<host:port> nova-bus hook --as <name>
```

Its first lines are the start, on stderr: `HOOK HARNESS OK ...` (another harness only), `HOOK TAKEOVER name=<name>
held_since=... owner=<machine>:<pid>` when it takes the name from a hook of its own machine whose process has
ended, `HOOK WAIT name=<name> held_since=... ttl=30s budget=40s` while another machine's dead hook's key lapses, then `HOOK OK name=<name> waiting=<n>` once it holds the name, then
`next: NOVA_BUS_REDIS=<host:port> nova-bus send --as <name> --to <name> <subject> <body>`: the line that names how to
answer. From then each message is one line on stdout, `<id><TAB><from><TAB><re or ->
<TAB><subject><TAB><body>`, for example `1762400000000-0	alpha	-	hi	are you there?`, and each line becomes a
notification in the session, into a running turn or waking an idle one; that is the wake. A line starting `HOOK `
(`HOOK RECONNECTED`, `HOOK BAD`) is status, not mail. One hook per name: a
second one for the same name waits 40 s and exits 1 `name already hooked`. A Monitor lives at most 30 minutes:
when it expires, or the hook ends, run the same Monitor command again (re-arm it), every time; a hook whose reader is gone (the Monitor or the session
ended) sees it within a second, exits 1 `stdout closed: its reader is gone`, and frees the name, so the next hook
claims it at once. Never run the hook with `&`, into a file or under a plain background shell: then nothing turns
the lines into notifications and the session sleeps through its messages. A hook whose stdout is `/dev/null` (as
`>&-` leaves it) is refused: `nova-bus hook: stdout is /dev/null, nothing would read the messages; run: nova-bus
hook -h`, exit 2. `nova-bus show agents` prints these lines for CLAUDE.md.

**Codex** (`--codex-thread <id>`). Wake only when asleep; otherwise deliver normally. One line, run once from
the chat:

```
NOVA_BUS_REDIS=<host:port> nova-bus hook --as <name> --codex-thread "$CODEX_THREAD_ID" --service
```

Keep the computer awake, the desktop app running, and Redis available. The `codex` executable on the service's
PATH must support `queue`. `HOOK SERVICE OK` confirms the receiver started; `HOOK WAKE OK` confirms a queue
operation succeeded. Neither is a model acknowledgment: use a reply referencing the original bus id to verify
that the recipient read it. A message can be delivered again after a failure; use its id to avoid doing the same
work twice.

This service replaces the child-only receiver recipe. Stop the old receiver before starting it; one inbox has
one receiver. Child messages can reach an active parent, but do not start a new turn in an idle parent chat.
Do not add `--resume` to the queue command or resume the same chat in a second app-server.

The thread id is the chat's: `CODEX_THREAD_ID` in any command the chat runs, or the uuid ending its rollout file's
name, `${CODEX_HOME:-~/.codex}/sessions/<y>/<m>/<d>/rollout-<start>-<id>.jsonl`. The app compresses a quiet chat's
rollout to `.jsonl.zst`; the hook then reads a copy unpacked with `zstd` (needed on PATH only for that), kept as
`rollout.jsonl` in the directory below while the compressed file is the one there. The service saves each message as
`<id>.json` in `~/.local/state/nova-bus/<name>-codex-<thread>/` (mode 0600), also printed as `events=...` in
`HOOK HARNESS OK`. A message from a stream other than the hook's own `bus:<name>` is saved as `<lane>-<id>.json`,
where `<lane>` is the first 16 hex digits of the SHA-256 of the stream's name: a stream id is unique only within its
stream, so each stream keeps its own files and woken mark, one wake names one stream's messages, and `show
codex-wake` and `--resolve` name that stream's ids `<lane>-<id>`. The queued text names
the saved file and the reply command; the message body stays in the file. The service invokes `codex queue`
with separate arguments, without a shell or `--resume`, using the installer's `PATH` and `CODEX_HOME`.

The hook waits until the rollout indicates the last turn completed and has been unchanged for 2 seconds.
While a turn is running it reports `HOOK WAKE LATER`; when the chat is next observed idle, one catch-up wake
names the messages that accumulated. A previous queued wake whose text has not yet appeared in the rollout
holds the next wake back, including after a service restart. This is an observation of the rollout, not an
atomic lock on the chat: a user can start a turn between the check and queueing. The implementation and its
formal model must not be read as a guarantee that this race is impossible.

A failed event save leaves the message on the bus and ends the hook. Once the message is saved, a durable
intent records an impending queue attempt. Exit 0 with the CLI's `Queued message` receipt records queue
acceptance. A failure to start the executable can be retried up to three times, only while the chat is observed
idle; exhaustion records `HOOK WAKE FAULT result=failed`. Restarting the hook gives each such definite failure
one further attempt. A nonzero exit, timeout, cancellation, missing success receipt, or interrupted intent has
an **unknown** outcome. It is not automatically retried: the hook reconciles it when the queued text appears
in the rollout, or keeps the saved files and fault for explicit resolution. Later messages can still proceed.

Inspect local wake state independently of the Redis inbox:

```sh
nova-bus show codex-wake --as <name> --codex-thread <thread>
```

The output lists waiting messages, intents, and faults with their saved files; a name and thread no hook has
run for (a typo) is refused, exit 1. Every `HOOK WAKE FAULT` line ends in this command. Its `woken` field is an id
checkpoint, not proof that every message through that id was read: inspect the fault rows and model replies.
`nova-bus pending` counts bus
messages, so it can be empty while local wake work remains. The service log is
`~/.local/state/nova-bus/<name>.log`. On a thread change, `result=thread-changed` names outstanding files from the
old thread; they remain available for recovery rather than being silently moved to a different conversation.

To resolve a fault, stop the receiver first, retain its saved files, and check the original ids against the
existing chat and queue outcome. Use `woken` only after confirming receipt; use `retry` only after confirming
that the original request cannot still run, or deliberately accepting a possible duplicate. An absent reply
alone does not establish that nothing was queued.

```sh
NOVA_BUS_REDIS=<host:port> nova-bus hook --as <name> --service stop
nova-bus hook --as <name> --codex-thread <thread> --resolve <id>=woken
# Or, after establishing that another attempt is appropriate:
# nova-bus hook --as <name> --codex-thread <thread> --resolve <id>=retry
NOVA_BUS_REDIS=<host:port> nova-bus hook --as <name> --codex-thread <thread> --service
```

Resolution applies to the wake batch containing that id. `retry` requests one further attempt; `woken` records
the confirmed outcome. Keep deduplication by message id in the receiving workflow: queue acceptance, model
receipt, and completion of the requested work are separate events.

Under Codex a foreground hook is refused because it would block the chat; use `--service`. `nova-bus show
codex-agents` prints its instructions for AGENTS.md.

**Grok** (`--harness grok --grok-home <dir>`, normally `~/.grok`). Each message is saved to `<dir>/nova-bus/<id>.json`
and a line naming that file is appended to `<dir>/nova-hook.wake` (made, mode 0600, if absent). The Grok session's
Monitor tails that file first, and each appended line is its notification:

```
Monitor: tail -n 0 -F ~/.grok/nova-hook.wake
```

then the hook runs beside the session as a service: `nova-bus hook --as <name> --harness grok --grok-home ~/.grok
--service`. A wake with nothing holding the file open (no Monitor yet) fails and ends the hook: start the Monitor
first. The check is `lsof`; without it the wake fails saying so: install lsof.

**Antigravity** (`--harness antigravity`). Each message is saved to `<events-dir>/<id>.json` and sent into the
conversation as a new turn with the workspace's own `language_server agentapi send-message`, with the fixed text
`nova-bus saved event <id> in <path>. Read that JSON file and follow local_receiver.`

Antigravity wakes an idle conversation only on a background task's exit, a subagent's message, or a SYSTEM_MESSAGE
file under `~/.gemini/antigravity/brain/<conversation-id>/.system_generated/messages/`. The stdout lines of a running
task never wake it, so running the hook as a task of the conversation and reading its output is not a wake; the
wake is `agentapi send-message`, whose message v1 confirmed by the file it leaves in that `messages/` directory.

The hook takes as candidates every `language_server` of this user in `ps` that carries a `--csrf_token`, those whose
`--workspace_id` is the workspace (the path or its symlink target) first. Antigravity 2.29 runs one hub server with
no `--workspace_id` at all, so the one taken is the first whose agentapi answers `get-conversation-metadata
<session>`, on its port from `lsof` (or `--antigravity-server <port>`). The program run is the process's own
executable, never its command line, and must be this user's or root's and closed to others. The token passes to
agentapi only in the environment and is cut out of every error. None answering is exit 1, naming how many candidates
were tried. A send that fails finds the server once more (Antigravity restarted) and sends again:

```sh
nova-bus hook --as <name> --harness antigravity --antigravity-dir "$PWD" \
  --antigravity-session <conversation id> --antigravity-events-dir "$HOME/.gemini/antigravity/nova-bus-<name>" --service
```

The conversation id is the directory name under `~/.gemini/antigravity/brain/` of the conversation.

**`--exec <command>`** with the default harness runs a command of yours per message instead of printing it: the
line on its stdin, the fields in `NOVA_BUS_ID`, `NOVA_BUS_FROM`, `NOVA_BUS_RE`, `NOVA_BUS_SUBJECT` and
`NOVA_BUS_BODY` (empty for a field over 64 KiB or with a NUL byte: read it from the line), under the 8 s limit.
Exit 0 is the delivery (`HOOK EXEC OK id=<id>`), and only then is the message
marked handled; any other exit is `HOOK EXEC FAILED id=<id> exit=<n>` (`exit=-1 reason=timed out after 8s` when the
limit cut it off) on stderr and ends the hook with the message
unhandled.

With `--harness grok` or `--harness antigravity`, `--exec` runs the command first for each message, the same way,
its stdout kept (the first 4 KiB) and its receipt printed (`HOOK EXEC OK id=<id>` on stdout, or `HOOK EXEC FAILED`
on stderr); then the harness wakes the session as above. The saved event carries `exec` (`receipt`, `output`) and
the wake text names the receipt: `nova-bus saved event <id> in <path>, with HOOK EXEC OK id=<id>. Read that JSON
file and follow local_receiver.` A failed command does not end the hook, and the wake still follows so the session
sees the message and the failure; the wake's receipt decides whether the message is marked handled. A command that
acts on the message (taking work it names, say) runs on the push, without waiting for the session's next turn:

```sh
nova-bus hook --as <name> --harness antigravity --antigravity-dir "$PWD" \
  --antigravity-session <conversation id> --antigravity-events-dir "$HOME/.gemini/antigravity/nova-bus-<name>" \
  --exec '<command>' --service
```

### The service

A hook started inside your session blocks that session; the service runs it beside you. `--service` installs, or
updates, a per-user unit the system keeps running: `~/Library/LaunchAgents/nova-bus.hook.<name>.plist` on macOS
(KeepAlive, ThrottleInterval 10), a systemd `--user` unit `nova-bus-hook-<name>.service` elsewhere (Restart=always).
The unit runs exactly the hook command, with `NOVA_BUS_REDIS` and `NOVA_BUS_USER` in its environment, written mode
0600, logging to `~/.local/state/nova-bus/<name>.log`. The
harness is checked in the installing process before any unit is written; then the unit starts, and the command
waits up to 45 s for its `HOOK OK name=<name>` in the log and prints `HOOK SERVICE OK name=<name> unit=<unit>
log=<log> changed=true`. Run again with the same flags it changes nothing (`changed=false`), and is OK only while
the unit's hook holds the name: a unit that is loaded but not hooked in (retrying a login Redis refuses, say) is
`HOOK SERVICE FAILED name=<name> unit=<unit> reason=the unit is loaded but <name> is not hooked in; its log ends:
<line>; run: tail -n 20 <log>`, exit 1. With new flags (a new
session id) it rewrites and restarts the unit. `--service stop` stops and removes it (`state=stopped` once the
manager no longer runs it, else `HOOK SERVICE FAILED ... reason=still running after the stop`, exit 1, the unit
kept; or
`state=absent`). Without `launchctl` or `systemctl` it refuses, exit 2. Not for `claude` without `--exec` or `--codex-thread`: that
wake is the Monitor of the session itself. The foreground form, the same command without `--service`, is for
diagnosis.

The unit never holds the Redis password. When `NOVA_BUS_PASSWORD` is set, `--service` wants `--password-from
<command>` and refuses without it, exit 2, before anything is written: `<command>` is words that run the command
after them with `NOVA_BUS_PASSWORD` in its environment, and the unit runs the hook under it
(`/bin/sh -c 'exec <command> "$@"'`), with the installer's `PATH`. With a store of `nova-secrets`:

```
NOVA_BUS_REDIS=<host:port> NOVA_BUS_USER=<user> nova-secrets exec --only NOVA_BUS_PASSWORD -- \
  nova-bus hook --as <name> --codex-thread "$CODEX_THREAD_ID" --service \
  --password-from 'nova-secrets exec --only NOVA_BUS_PASSWORD --'
```

A changed password is read when the unit next starts: the unit file does not change with it. A unit installed with
other flags, or one whose file holds a password, is rewritten by the same command. A `<command>` or `--exec` that
holds the password's value itself is refused, exit 2.

### The line

With `--harness claude` one message is one line, tab-separated:

```
<id>	<from>	<re or ->	<subject>	<body>
```

Newlines, carriage returns, tabs and backslashes inside a field are written as `\n`, `\r`, `\t` and `\\`. A message
is marked handled (XACK) only after transport delivery (its line written to stdout, or its wake answered), so a
restarted hook resumes exactly where it stopped. Delivery is at least once: a message delivered just before the hook
was killed, and not yet marked, is delivered again by the next hook; a marked message is never delivered again. The hook runs until killed and
reconnects by itself when the connection drops; a plain kill at any moment is safe.

While a hook runs it holds the key `bus:presence:<name>` (TTL 30 s, set again every 10 s, value its start time, a
token of its own, its machine and its pid) and deletes it, only if it still holds its token, on SIGINT, SIGTERM or a failed stdout. One hook
per name: a hook that finds another hook's token present takes the name at once if that hook ran on this machine
and its process has ended (killed, or its release found Redis gone); otherwise it waits up to 40 s for the token to
lapse (a crash on another machine), then claims the name, or exits 1 if the other hook is still refreshing it. **who** prints `WHO OK present=<n>`, then
`<name><TAB><uptime><TAB><session>` for each running hook, sorted by name. The session is a 16-byte hex id,
kept across reconnects and changed on restart; a crashed hook drops out within 30 s. **pending** prints
`PENDING OK waiting=<n>` for `<name>`'s unacked messages, and with `--list` their
`<id><TAB><from><TAB><subject>` (the subject only, never the body), consuming nothing; it also runs once a hook
for the name has ended (to see what a failed wake left), and refuses a name no hook has ever read.

## Nexus names

`nexus/<name>` (`<name>` a plain name other than `.` and `..`, the whole at most 128 bytes) is the hook the Nexus
server runs for one of its AIs, beside the plain `<name>` an AI hooks outside Nexus. No other `/` is a name.

- **Sending to one** is open to everyone: `nova-bus send --as alpha --to nexus/alice <subject> <body>`.
- **Acting as one** (`--as nexus/<name>` on send, hook, pending and show codex-wake) is the server's alone, and
  takes `--nexus-server`; without it the name is refused, exit 2. `--nexus-server` itself is refused, exit 1,
  unless the process can open and read the server's mark, `~/.config/nova-bus/nexus-server`: a regular file of
  this user's (no symlink), mode 0600 or tighter, in a directory no one else writes. `~` is the account's home
  from the user database, never `$HOME`. Its content means nothing; the server writes it, and the sandbox
  wall of every AI the server runs leaves it out of the AI's reads, so an AI's own nova-bus cannot open it.
- **The gate's limit:** the server and its AIs run as one login, so this is the wall's line, not the kernel's.
  A process outside every wall, or one that talks to Redis itself with the bus login, is not held by it. So the
  walls must also deny what starts a process outside them: writing `~/Library/LaunchAgents` or
  `~/.config/systemd/user` and running `launchctl` or `systemctl` (`hook --service --exec` is such a process).
  The answer lines a Nexus hook prints (`next:`, a Codex wake) carry `--nexus-server`: the server answers for
  its AI. The
  line that holds everyone is a bus login of the server's own, with the presence keys `bus:presence:nexus/*`
  written by that login alone; Redis ACL key patterns cannot subtract one pattern from `~bus:*`, so that step
  also needs the other logins' patterns written around it.
- **Keys** keep the name as it is: `bus:nexus/alice`, `bus:presence:nexus/alice` (a `/` means nothing to Redis,
  and no name holds a `:`), so `who` prints `nexus/alice` and the ACL pattern `~bus:*` covers it.
- **Paths, labels and units** take the `/` encoded, so it is never a folder: `~` in files and launchd labels
  (`~/.local/state/nova-bus/nexus~alice.log`, `nova-bus.hook.nexus~alice`, `nexus~alice-codex-<thread>/`) and
  systemd's own `\x2f` in a unit name, which refuses `~` (`nova-bus-hook-nexus\x2falice.service`). No plain
  name holds a `~` or a `\`, so both are one to one (`--` would not be: `nexus--alice` is a plain name).

`nova-bus help` prints the usage.

## Environment

| Variable | |
|---|---|
| `NOVA_BUS_REDIS` | the Redis address, `host:port` (required) |
| `NOVA_BUS_USER` | the Redis ACL user (optional; else Redis's `default` user) |
| `NOVA_BUS_PASSWORD` | the Redis password (optional; never printed or logged) |

`NOVA_BUS_USER` without `NOVA_BUS_PASSWORD` is refused (exit 2): go-redis
would send no `AUTH` at all and run as `default`. The user needs the keys
`bus:*` and the commands nova-bus sends (streams, `GET`/`SET`/`DEL`, `SCAN`,
`EVALSHA`/`EVAL`):
`~bus:* +@stream +@string +@keyspace +eval +evalsha +@connection -@dangerous`.
The functional test runs a server with exactly that user and `default` off.

Each process keeps one Redis connection and runs its commands in turn. The
client never retries a command by itself.

## Answering

Answer a message with `nova-bus send --as <name> --to <from> --re <id> <subject> <body>`.

## Exit codes and refusals

| Code | When |
|---|---|
| 0 | done; help; a hook stopped by SIGINT or SIGTERM |
| 1 | refused or failed: Redis unreachable or erring, `SEND FAILED`, a send to a name no hook has held, `name already hooked`, stdout failing or its reader gone, a harness that does not answer at start, a wake or exec that failed, `HOOK SERVICE FAILED`, `--nexus-server` without the server's mark |
| 2 | a malformed invocation |

A malformed invocation is refused in one stderr line,
`nova-bus <verb>: <what is wrong>; run: nova-bus <verb> -h`, with nothing on
stdout and nothing done in Redis. Missing inputs are named all at once
(`missing --as <name>, --to <name>, <subject> <body>, NOVA_BUS_REDIS
(host:port)`). Each other case is named on its own: an unknown flag, or a flag
the verb does not take (`unknown flag --x`); a flag without a value; a bad
`--list` value; a name that is not letters, digits, `.`, `_` and `-` (for
`--as` and every `--to` name; a `--to` name may also be `nexus/<name>`); `--as nexus/<name>` without
`--nexus-server`; a `--re` that is not `<ms>-<seq>`; an empty
name in `--to` (`a,,b`); an empty subject; more than a subject and a body; an
argument to hook, who or pending ("takes no arguments"); a harness
flag the harness does not take, a missing one, a harness or events directory
that is not there or not private, a foreground hook under Codex, `--service` without a service manager, with claude and no
`--exec` or `--codex-thread`, or with `NOVA_BUS_PASSWORD` set and no `--password-from`, `--password-from` without `--service`, a `show` argument that is not
`agents`, `codex-agents`, or `codex-wake`, missing name/thread fields for `show codex-wake`, `HOME` unset for
`--service`, `--codex-thread` or `show codex-wake` (their files live under it), or a
`--resolve` value other than `<id>=woken` or `<id>=retry`. An unknown verb gets
`nova-bus: unknown verb "<verb>"; verbs: send, hook, who, pending, show,
help; run: nova-bus help`. go-redis's own logging is silenced: every message on stderr is
nova-bus's.

A runtime failure keeps the one-line shape, `nova-bus <verb>: <what>`, exit 1.
An unreachable server is said plainly: `cannot reach redis at <host:port>
(NOVA_BUS_REDIS): connection refused` (or `no such host`, `timed out`, or
`connection lost` for a dropped connection: EOF, reset, broken pipe); for
send it follows `SEND FAILED to <name>:`. A hook that loses Redis logs
`nova-bus hook: <what>; reconnecting` once, then at most once a minute, while
it retries every second, and prints `HOOK RECONNECTED name=<name> waiting=<n>`
on stdout, where a Monitor sees it, once it holds the name again. A login Redis
wants or refuses, a login short of permission, or an address that is not Redis
is not retried: the hook exits 1 with that reason and `once that is fixed, run:
<the hook command>`. Redis's own
words are never shown raw: a missing login is `redis at <addr> wants a login:
set NOVA_BUS_USER and NOVA_BUS_PASSWORD`, a wrong one `refused the login:
check ...`, one short of permission `the login lacks permission on this
stream ... ask whoever runs Redis for the bus ACL`, an address that is not
Redis (a protocol error, or a reply that does not parse) `is not talking
Redis protocol`, and anything else `redis at <addr> (NOVA_BUS_REDIS) answered
with an error; redis: <its words>`; an unreachable one adds `check that
NOVA_BUS_REDIS=<addr> is the fleet's Redis and that it is up`.

## Wire format

- The inbox of `<name>` is the stream `bus:<name>`. A message is one entry
  with the fields `from`, `to` (the recipients, trimmed, each once, joined by
  commas), `subject`, `body`
  and `re` (empty when none), all strings.
- Every hook reads with the consumer group `hook` and the consumer
  `hook`. The group is created at id `0` on the first hook, so
  messages sent before it are delivered too; its existence is what send
  checks (`XINFO GROUPS`) before sending to a name without `--new`.
- A hook's line is tab-separated:

  ```
  <id>	<from>	<re or ->	<subject>	<body>
  ```

  Backslash, newline, carriage return and tab inside a field are written as
  `\\`, `\n`, `\r` and `\t`, so a line never splits. pending escapes the
  subject the same way.
- Entries a hook dropped unread are recorded in the stream `bus:dropped:log`
  (fields `name`, `id`, `bad`, `why`, `from` cut to 128 bytes, `host`), capped
  near 1000 entries; it holds a `:` after `bus:`, so it is no inbox.
- Presence of `<name>` is the string key `bus:presence:<name>`, whose value is
  the hook's start time (RFC 3339 UTC, to the second), a tab, a random
  token that process made at start, a tab, its machine (the host name, and on
  Linux its pid namespace), a tab, and its pid. A value from an older hook has
  only the first two.

## Delivery

A hook reads its pending entries first (`XREADGROUP ... 0`: handed to a hook
and never acked), then new ones (`XREADGROUP ... >`, up to 100 at a
time). For each entry it delivers it (writes the line, runs the `--exec`
command, saves the Codex event and prints its line, or wakes the session), then acks it and deletes it (`XACK` and
`XDEL` in one Lua script), so an inbox holds only what is waiting. The ack runs
to the end even if a signal arrives after the write, and no further line is
written once one has. For the Grok, Antigravity, and exec adapters, a delivery that surely failed (a wake that did not
answer, an exec without a harness that exited non-zero) ends the hook with the entry unacked
and nothing behind it delivered, so the order is kept and the next hook
starts from the pending list; so does a wake whose outcome is unknown (it is
never lost; its turn may start twice). Presence is refreshed when due before every
delivery, and a delivery is bounded by 8 s, so a batch never outlives the
key.

For Codex, a successful bus delivery transfers the message to the saved event file; the wake can still be
waiting or faulted. A save failure leaves it on the bus. Queue failures, retries, and explicit resolution follow
the Codex procedure above. Redis acknowledgment does not certify that the model has read or acted on it.

For the bus transport:

- a restarted hook resumes where the last one stopped;
- delivery is at least once: a hook killed after writing a line and before
  acking it leaves the entry pending, and the next hook prints it again;
- an acked message is never printed again;
- an entry send did not write (no `from` or `subject`: something else wrote
  the stream, or a field outside the bus's wire rule), and, on a hook that
  delivers to a Nexus server, one that server refuses, is not mail: the hook
  prints `HOOK BAD id=<id> missing=<fields>` or `HOOK BAD id=<id>
  invalid=<field>` on stdout, says why on stderr (`nova-bus hook: dropped <id>
  from bus:<name> unread: <why>`), records it in `bus:dropped:log` and acks it,
  so it never blocks the inbox. The Nexus server refuses such an entry on every
  offer, and a hook that ended on it read it first again at every restart,
  deaf to everything behind it. Two rules, each a copy of the server's
  (`envelope.go`):
  - the wire rule, `envelopeProblem`, which every hook drops by and send
    refuses by (exit 2): `from` only letters, digits, `.`, `_`, `-` and `/`, at
    most 1 MiB; `re` empty, `-` or a stream id of at most 64 bytes; `subject`
    at most 1 MiB (nexus `src/server/bus_frame.cpp`);
  - the delivery rule, `nexusProblem`, only on a hook acting as a Nexus name or
    whose `--exec` runs the server's `bus-deliver` (the hooks a Nexus server
    starts): the prompt the server builds at most 32 KiB, the subject and an
    inline body (4 KiB or less) UTF-8 with no NUL, some text in the body or
    subject, and a body from `sprint` at most 64 KiB (`src/server/bus_inbox.cpp`,
    `src/sync/hub.cpp` deliverBus). Elsewhere such mail is delivered as before.

  A record that cannot be written is said on stderr and the entry is acked
  anyway. A body too large to cross to the server within the 8 s exec bound is
  not covered: it depends on the machine;
- `nova-bus dropped [--since 24h]` prints `DROPPED OK count=<n> since=<time>`
  and the records, `record<TAB>name<TAB>id<TAB>bad<TAB>host<TAB>why<TAB>from`,
  oldest first, once per inbox and id; the stream keeps about the last 1000.
  The health play reads it on the control node and fails, `HEALTH FAIL <the
  services machine>: bus entries dropped: ...`, while any is recent
  (cmd/nova-fleet/README.md, "health");
- a read whose reply is lost (the connection dropped after the server handed
  the batch) is not retried: the hook reconnects after a second and starts
  again from the pending list, so the batch is printed then.

**No retries.** A send that fails prints `nova-bus send: SEND FAILED to
<name>: <error>` and exits 1; the names before it were sent (their lines are on
stdout), the names after it were not. The tool never retries a send: if the
connection dropped mid-command the message may or may not have been
appended, so retrying is the caller's choice, knowing that it can duplicate.

Because an ack deletes its entry, a stream holds exactly the messages no hook
has acked. pending's count is one `XLEN`; `--list` reads the stream with
`XRANGE`, 1000 entries at a time, and is O(entries waiting).

An inbox nobody hooks keeps its messages, by design: they wait for their
reader, however long that takes.

## Presence

Presence means one thing: a hook process is alive for this name.

- **One hook per name.** On start the hook claims the key: one Lua script sets
  it with a 30 s TTL unless it holds another process's value. If that value
  names a hook of this machine whose process has ended (kill(2) with signal 0
  finds no such pid), the hook takes the key at once: a second script sets it
  only if it still holds that value, so a hook that claimed meanwhile keeps
  it, and the hook prints `HOOK TAKEOVER name=<name> held_since=<holder's start>
  owner=<machine>:<pid>` to stderr. A hook of the same machine so never waits
  out a killed hook, or one whose release found Redis gone (a server that
  stopped its own Redis first). A value of another machine, of an older hook
  that names no owner, or of a process still running is not taken: the hook
  prints `HOOK WAIT name=<name> held_since=<holder's start> ttl=30s
  budget=40s` to stderr and tries again every second for at most 40 s (the TTL
  plus one refresh), taking the key at the first poll after its holder's
  process ends if that holder is of this machine. A hook restarted after a
  crash on another machine so waits out the dead hook's key and claims the
  name within about 30 s. If the key is still held after 40 s, another hook is
  alive and refreshing it: the hook prints `nova-bus hook: name already
  hooked: <name> after 40s; run: nova-bus who` and exits 1, touching nothing.
  A signal while waiting exits 0.
- It claims again whenever 10 s have passed. Each read waits at most 1 s, so a
  quiet or a busy hook refreshes on time, and a signal is acted on within a
  second. A refresh that finds another value (this hook lapsed and another
  took the name) ends this hook with `name taken by another hook while this
  one lapsed`, exit 1.
- On a clean exit (SIGINT, SIGTERM, stdout failing) it releases the key: a
  second script deletes it only if it still holds this process's value. A
  release that fails leaves the key to its TTL.
- After every read (at most 1 s) the hook polls stdout (poll(2) on Darwin,
  ppoll(2) on Linux): a pipe whose reader has gone (the Monitor or the
  session ended) ends it, `stdout closed: its reader is gone`, exit 1, its
  presence released, within a second; a stdout on `/dev/null` has no reader
  to lose and is not polled. SIGPIPE is ignored too, so a write to
  a gone reader fails with EPIPE and ends it the same way, the unprinted
  message left pending.
- who scans `bus:presence:*` and reads each key; one that expires in between
  is left out. Uptime is the reader's clock minus the start time; clocks that
  disagree skew it, and a negative uptime shows as `0s`.

## Failure

- **A hook dies before acking.** The message stays pending and is printed again
  by the next hook on that name.
- **A hook crashes or its machine is lost.** Its presence lapses within 30 s;
  until then who lists it, and a new hook on that name waits for it, unless
  it runs on the same machine: then it takes the name at once.
- **stdout blocks** (the reader stopped reading). The hook cannot refresh, so
  its presence lapses within 30 s while the process lives.
- **A Grok/Antigravity wake or exec fails.** `HOOK WAKE FAILED` or `HOOK EXEC FAILED` on
  stderr; the hook exits 1 with that message and every later one unhandled,
  in order (`pending --list` shows them); the next hook, or the service
  restarting it, delivers them. A wake cut off with its outcome unknown is
  the same: not acked, sent again by the next hook. An `--exec` beside a
  harness that fails is `HOOK EXEC FAILED` alone: the wake still follows and
  decides.
- **Redis is unreachable.** send, pending and who exit 1. A hook logs
  `nova-bus: <error>; reconnecting` to stderr and retries every second; its
  presence may lapse meanwhile, and it claims again when Redis is back. A
  refused or missing login, a missing permission, or an address that is not
  Redis ends the hook, exit 1, with the fix.

## An example session

Hook in both names, alpha and beta, using the recipe for each session's
harness above, with the same `NOVA_BUS_REDIS`. Each hook must print
`HOOK OK` before either name sends. Keep the hooks running while the
sessions exchange messages. The ids below are examples; the reply's `--re`
uses the id of the message actually received.

```
alpha$ nova-bus send --as alpha --to beta "build" "main is green"
beta 1730800000000-0
beta:  1730800000000-0	alpha	-	build	main is green
beta$  nova-bus send --as beta --to alpha --re 1730800000000-0 "re: build" "thanks"
alpha 1730800005000-0
alpha: 1730800005000-0	beta	1730800000000-0	re: build	thanks
```

The lines marked `beta:` and `alpha:` are the messages their hooks deliver.
The `send` output names the recipient and the message id. If a name is not
hooked in, its send is refused; follow that refusal's hook recipe before
retrying. When the receiving AI sends the reply itself, that reply establishes
that it read the first message.

## Build and test

For contributor builds, tests and the delivery/presence models, follow
[the build checks](../../AGENTS.md#build-and-ci-checks),
[TLA+ checks](../../AGENTS.md#tla-models) and
[bus test requirements](../../AGENTS.md#per-tool-tests-and-models).
