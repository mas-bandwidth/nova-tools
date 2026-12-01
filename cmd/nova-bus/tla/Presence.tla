------------------------------ MODULE Presence ------------------------------
\* nova-bus presence: the key bus:presence:<name> and hook processes that
\* compete for it (cmd/nova-bus/main.go runHook, hook; cmd/nova-bus/redis.go claim, release,
\* Presence). Each process in Procs starts at most once, with its own token:
\* owner is the process whose token the key holds.
\*
\* Time is counted in ticks and kept relative, so the state space is finite:
\* keyLeft is the key's remaining TTL, sinceSet the ticks since the key was
\* last set, since[p] the ticks since p last set it. The key is present, as a
\* GET or who sees it, while it exists and its TTL has not run out; Expire is
\* Redis removing it once it has.
\*
\* Claim is the claim script: set the key unless it is present with another
\* token. A hook claims at start; finding another token it waits, polling,
\* and claims once the key is absent (a supervised restart after a crash
\* waits out the dead hook's key); if the key is still held after W ticks
\* (TTL plus a refresh: a live duplicate), it gives up, exits 1 and releases
\* nothing. It claims again when its refresh is due; a refresh that finds
\* another token ends the hook the same way. The code claims when presenceRefresh has passed and never blocks
\* a read past that, and refreshes before every delivery, so a running hook
\* claims at the latest R ticks after its last: Tick may not pass that. R
\* stands for the refresh interval plus one delivery (a wake is bounded by
\* wakeLimit, 8 s, or agentWake, 12 s, for Antigravity) and its ack:
\* 10 + 8 + 2 = 20 s, or 10 + 12 + 2 = 24 s, against a TTL of 30.
\*
\* A hook whose stdout blocks (the reader stopped reading) is stuck: it does
\* not refresh, and Tick is not held for it. When the write returns it claims
\* at once (the atomic Unstick stands for the write returning and the next
\* refresh; the code may print the rest of its batch first).
\*
\* Exit is a clean exit (SIGINT, SIGTERM, stdout failing): the release script
\* deletes the key only if it holds this token, and the DEL may fail (the
\* connection is down), leaving the key to its TTL. Crash is a kill or a lost
\* machine: the key is left to its TTL.
\*
\* The key's value names its hook's machine and pid as well (owner.go). A hook
\* that finds the key held by a hook of its own machine whose process has
\* ended (exited, crashed) takes it over at once, at its start or at its next
\* poll, instead of waiting out the TTL (TakeOver, the take-over script: set
\* the key only if it still holds that dead hook's token). Procs in Remote run
\* on one other machine, the rest on this one: a hook can tell whether a
\* process of its own machine runs (kill(pid, 0)), never one of another, whose
\* key it waits out. A waiting hook polls every second, many times a tick, so
\* Tick waits for each waiting hook's poll; deadWait[p] counts the ticks p has
\* waited while a dead hook of its own machine held the key.
\*
\* A hook's children (an --exec command, a codex queue, an agentapi call) run
\* in a process group of their own that the value names too (owner.go
\* startGroup); group[p] is that group having a member. It is p's from its
\* claim, and outlives p's exit or crash until GroupEnds: a killed hook's child
\* runs on until the group's leader kills the group (or, on Linux, the kernel
\* kills it with the hook), which takes no time the model can rely on. A hook
\* takes over only once the dead hook's group is empty too, so an unacked entry
\* is never run again beside its first run. A key that lapses by its TTL is
\* claimed whatever the group: a child that outlives the TTL (its leader killed
\* as well) is not covered, as before the owner check.
\*
\* The model takes the owner check to be right: Dead and SameMachine are what
\* the hook's kill(pid, 0) and kill(-pgid, 0) and its comparison of machines
\* conclude. That holds only if the machine in the value names one kernel: the
\* machine's id with its boot's, and the pid namespace (owner.go
\* machineIdentity). Were two machines to share one (a cloned machine-id and a
\* shared boot id), a live hook of the other would be judged by a pid of this
\* one: "nohostcheck" is that fault.
\*
\* Broken = "none" is the design. Reversed witnesses:
\*   "noexpire"     the key is set without a TTL (refresh left on): a crashed
\*                  hook stays present (PresentOnlyIfFresh fails)
\*   "norefresh"    the hook never refreshes: a running hook drops out
\*                  (LiveIsPresent fails)
\*   "noclaimcheck" the claim sets the key whatever it holds: a second hook
\*                  starts while the first is live (StartOnlyWhenFree fails)
\*   "nodelcheck"   the release deletes whatever the key holds: a hook that
\*                  exits deletes its successor's key (OnlyOwnerDeletes fails)
\*   "nowait"       a hook that finds another token refuses at once: a
\*                  restart after a crash on another machine never claims
\*                  (WaitClaims fails)
\*   "slowbatch"    a delivery is not bounded: the refresh comes when the
\*                  batch is done, however long that takes, so time passes
\*                  the refresh and the key lapses under a running hook
\*                  (LiveIsPresent fails)
\*   "notakeover"   a hook never takes the key from a dead hook of its own
\*                  machine: it waits out the TTL (DeadTakenInAPoll fails)
\*   "nohostcheck"  a hook judges the owner's pid whatever machine it is on:
\*                  a live hook of another machine is taken for dead and its
\*                  key taken (StartOnlyWhenFree fails)
\*   "nogroupcheck" a hook takes the key from a dead hook of its machine
\*                  whose children still run (TakeOverOnlyWhenGroupEnded fails)
\* LiveIsPresentStrict, which counts a stuck hook too, is the property that
\* is allowed to fail: PresenceStuckStrict.cfg shows it does.
EXTENDS Naturals

CONSTANTS TTL, R, Procs, Remote, Broken

ASSUME R < TTL /\ 0 \notin Procs /\ Remote \subseteq Procs

VARIABLES hs, stuck, since, waited, keyOn, owner, keyTTL, keyLeft, sinceSet, badStart, badDel, polled, deadWait, group, badGroup

vars == <<hs, stuck, since, waited, keyOn, owner, keyTTL, keyLeft, sinceSet, badStart, badDel, polled, deadWait, group, badGroup>>
W == TTL + R
keyVars == <<keyOn, owner, keyTTL, keyLeft, sinceSet>>

Min(a, b) == IF a < b THEN a ELSE b

TypeOK ==
  /\ hs \in [Procs -> {"none", "waiting", "up", "refused", "exited", "crashed"}]
  /\ stuck \in [Procs -> BOOLEAN] /\ since \in [Procs -> 0..R] /\ waited \in [Procs -> 0..W]
  /\ keyOn \in BOOLEAN /\ owner \in Procs \cup {0} /\ keyTTL \in BOOLEAN
  /\ keyLeft \in 0..TTL /\ sinceSet \in 0..TTL
  /\ badStart \in BOOLEAN /\ badDel \in BOOLEAN
  /\ polled \in [Procs -> BOOLEAN] /\ deadWait \in [Procs -> 0..2]
  /\ group \in [Procs -> BOOLEAN] /\ badGroup \in BOOLEAN

Present == keyOn /\ (~keyTTL \/ keyLeft > 0)
Free(p) == ~Present \/ owner = p

SameMachine(p, q) == (p \in Remote) = (q \in Remote)
Dead(q) == hs[q] \in {"exited", "crashed", "refused"}
\* Another hook's token is present and its process runs.
HeldLive(p) == Present /\ owner \in Procs /\ owner /= p /\ ~Dead(owner)
\* Another hook's token is present, and that hook is of p's machine, ended,
\* and no child of it runs.
HeldDead(p) == Present /\ owner \in Procs /\ owner /= p /\ SameMachine(p, owner) /\ Dead(owner) /\ ~group[owner]
\* What the hook's owner check concludes: dead only for a process of its own
\* machine that has ended and whose group is empty (under "nogroupcheck",
\* whatever its group; under "nohostcheck", any hook of another machine).
Takeable(p) ==
  /\ Broken /= "notakeover" /\ Present /\ owner \in Procs /\ owner /= p
  /\ IF SameMachine(p, owner) THEN Dead(owner) /\ (~group[owner] \/ Broken = "nogroupcheck")
                               ELSE Broken = "nohostcheck"

Init ==
  /\ hs = [p \in Procs |-> "none"] /\ stuck = [p \in Procs |-> FALSE]
  /\ since = [p \in Procs |-> 0] /\ waited = [p \in Procs |-> 0]
  /\ keyOn = FALSE /\ owner = 0 /\ keyTTL = TRUE /\ keyLeft = 0 /\ sinceSet = TTL
  /\ badStart = FALSE /\ badDel = FALSE
  /\ polled = [p \in Procs |-> FALSE] /\ deadWait = [p \in Procs |-> 0]
  /\ group = [p \in Procs |-> FALSE] /\ badGroup = FALSE

\* The key set to p's token: a claim or a take-over. A hook that starts while
\* a live hook's token is present is the fault StartOnlyWhenFree rules out;
\* one that starts while the holder's children run, TakeOverOnlyWhenGroupEnded.
SetKey(p) ==
  /\ keyOn' = TRUE /\ owner' = p /\ keyTTL' = (Broken /= "noexpire")
  /\ keyLeft' = TTL /\ sinceSet' = 0 /\ since' = [since EXCEPT ![p] = 0]
  /\ hs' = [hs EXCEPT ![p] = "up"]
  /\ badStart' = (badStart \/ (hs[p] \in {"none", "waiting"} /\ HeldLive(p)))
  /\ group' = [group EXCEPT ![p] = TRUE]
  /\ badGroup' = (badGroup \/ (hs[p] \in {"none", "waiting"} /\ Present /\ owner \in Procs /\ owner /= p /\ group[owner]))

\* The claim script: SET ... PX unless another token is present.
Claim(p) ==
  IF Free(p) \/ Broken = "noclaimcheck"
    THEN SetKey(p)
    ELSE /\ hs' = [hs EXCEPT ![p] = "refused"]
         /\ UNCHANGED <<keyVars, since, badStart, group, badGroup>>

\* A hook's claim at its start or its poll: the claim script, then, if the
\* key is held by a hook it judges dead, the take-over script.
Acquire(p) == (Free(p) \/ Takeable(p) \/ Broken = "noclaimcheck") /\ SetKey(p)

Start(p) ==
  /\ hs[p] = "none"
  /\ \/ Acquire(p)
     \/ /\ ~(Free(p) \/ Takeable(p) \/ Broken = "noclaimcheck")
        /\ hs' = [hs EXCEPT ![p] = "waiting"] /\ UNCHANGED <<keyVars, since, badStart, group, badGroup>>
  /\ polled' = [polled EXCEPT ![p] = TRUE]
  /\ UNCHANGED <<stuck, waited, badDel, deadWait>>

\* A waiting hook's poll (every second): it claims the key if it is absent or
\* held by a dead hook it may take it from, and otherwise waits on (until its
\* wait is over: then GiveUp).
Poll(p) ==
  /\ hs[p] = "waiting" /\ ~polled[p]
  /\ \/ Acquire(p)
     \/ /\ ~(Free(p) \/ Takeable(p) \/ Broken = "noclaimcheck") /\ waited[p] < W
        /\ UNCHANGED <<hs, keyVars, since, badStart, group, badGroup>>
  /\ polled' = [polled EXCEPT ![p] = TRUE]
  /\ UNCHANGED <<stuck, waited, badDel, deadWait>>

\* W ticks of waiting and the key is still held: a live duplicate. Under
\* "nowait" the hook gives up as soon as it finds the key held.
GiveUp(p) ==
  /\ hs[p] = "waiting" /\ (waited[p] = W \/ Broken = "nowait") /\ ~Free(p) /\ ~Takeable(p)
  /\ hs' = [hs EXCEPT ![p] = "refused"]
  /\ UNCHANGED <<stuck, since, waited, keyVars, badStart, badDel, polled, deadWait, group, badGroup>>

Refresh(p) ==
  /\ hs[p] = "up" /\ ~stuck[p] /\ Broken /= "norefresh"
  /\ Claim(p)
  /\ UNCHANGED <<stuck, waited, badDel, polled, deadWait>>

Stick(p) ==
  /\ hs[p] = "up" /\ ~stuck[p]
  /\ stuck' = [stuck EXCEPT ![p] = TRUE]
  /\ UNCHANGED <<hs, since, waited, keyVars, badStart, badDel, polled, deadWait, group, badGroup>>

Unstick(p) ==
  /\ hs[p] = "up" /\ stuck[p]
  /\ stuck' = [stuck EXCEPT ![p] = FALSE]
  /\ IF Broken = "norefresh" THEN UNCHANGED <<hs, since, keyVars, badStart, group, badGroup>> ELSE Claim(p)
  /\ UNCHANGED <<waited, badDel, polled, deadWait>>

\* The release script, or a DEL that fails.
Exit(p) ==
  /\ hs[p] = "up"
  /\ hs' = [hs EXCEPT ![p] = "exited"]
  /\ \/ UNCHANGED <<keyVars, badDel>>
     \/ /\ IF Present /\ (owner = p \/ Broken = "nodelcheck")
             THEN keyOn' = FALSE /\ owner' = 0 /\ badDel' = (badDel \/ owner /= p)
             ELSE UNCHANGED <<keyOn, owner, badDel>>
        /\ UNCHANGED <<keyTTL, keyLeft, sinceSet>>
  /\ UNCHANGED <<stuck, since, waited, badStart, polled, deadWait, group, badGroup>>

Crash(p) ==
  /\ hs[p] = "up"
  /\ hs' = [hs EXCEPT ![p] = "crashed"]
  /\ UNCHANGED <<stuck, since, waited, keyVars, badStart, badDel, polled, deadWait, group, badGroup>>

\* The last member of an ended hook's group ends (its child finishes, or the
\* leader kills the group).
GroupEnds(p) ==
  /\ Dead(p) /\ group[p]
  /\ group' = [group EXCEPT ![p] = FALSE]
  /\ UNCHANGED <<hs, stuck, since, waited, keyVars, badStart, badDel, polled, deadWait, badGroup>>

Expire ==
  /\ keyOn /\ keyTTL /\ keyLeft = 0
  /\ keyOn' = FALSE /\ owner' = 0
  /\ UNCHANGED <<hs, stuck, since, waited, keyTTL, keyLeft, sinceSet, badStart, badDel, polled, deadWait, group, badGroup>>

\* Time passes, but not past a running hook's refresh (unless it never
\* refreshes), and not before each waiting hook has polled (it polls every
\* second; a tick is many seconds).
Tick ==
  /\ ~\E p \in Procs : hs[p] = "up" /\ ~stuck[p] /\ since[p] = R /\ Broken \notin {"norefresh", "slowbatch"}
  /\ \A p \in Procs : hs[p] = "waiting" => polled[p]
  /\ keyLeft' = IF keyOn /\ keyTTL /\ keyLeft > 0 THEN keyLeft - 1 ELSE keyLeft
  /\ sinceSet' = Min(sinceSet + 1, TTL)
  /\ since' = [p \in Procs |-> IF hs[p] = "up" THEN Min(since[p] + 1, R) ELSE since[p]]
  /\ waited' = [p \in Procs |-> IF hs[p] = "waiting" THEN Min(waited[p] + 1, W) ELSE waited[p]]
  /\ deadWait' = [p \in Procs |-> IF hs[p] = "waiting" /\ HeldDead(p) THEN Min(deadWait[p] + 1, 2) ELSE 0]
  /\ polled' = [p \in Procs |-> FALSE]
  /\ UNCHANGED <<hs, stuck, keyOn, owner, keyTTL, badStart, badDel, group, badGroup>>

Next ==
  \/ Expire \/ Tick
  \/ \E p \in Procs : Start(p) \/ Poll(p) \/ GiveUp(p) \/ Refresh(p) \/ Stick(p) \/ Unstick(p) \/ Exit(p) \/ Crash(p) \/ GroupEnds(p)

\* The waiting hook's next poll is fair as one action: it claims if the key is
\* absent, gives up if the wait is over, and otherwise waits on.
Spec == Init /\ [][Next]_vars /\ WF_vars(Tick) /\ WF_vars(Expire)
          /\ \A p \in Procs : WF_vars(Refresh(p)) /\ WF_vars(Poll(p) \/ GiveUp(p))

\* A name is present only if a hook set the key within the TTL.
PresentOnlyIfFresh == Present => owner \in Procs /\ sinceSet < TTL

\* A running hook that is not stuck on stdout is present, with its token.
LiveIsPresent == \A p \in Procs : hs[p] = "up" /\ ~stuck[p] => Present /\ owner = p

\* The same for every running hook: fails once a stuck hook lapses.
LiveIsPresentStrict == \A p \in Procs : hs[p] = "up" => Present /\ owner = p

\* A hook never starts while another live hook's token is present.
StartOnlyWhenFree == ~badStart

\* A key left by a dead hook of the waiting hook's own machine holds it for at
\* most one tick: its next poll takes the key (owner.go, the HOOK TAKEOVER).
DeadTakenInAPoll == \A p \in Procs : deadWait[p] <= 1

\* A hook never takes the key over while a child of the hook that held it
\* still runs: an unacked entry is never run a second time beside its first.
TakeOverOnlyWhenGroupEnded == ~badGroup

\* The key is only ever deleted by the hook whose token it holds.
OnlyOwnerDeletes == ~badDel

\* A hook that exited or crashed is absent within the TTL.
GoneAfterExit == \A p \in Procs : (hs[p] \in {"exited", "crashed", "refused"}) ~> ~(Present /\ owner = p)
\* A waiting hook whose rival crashed, with the rival's key due to lapse
\* inside what is left of the wait, sees the name claimed: by itself, or by
\* another hook that got there first. (The wait is counted from its start: if
\* the name changed hands meanwhile and the new holder's key outlasts the
\* wait, the hook gives up, as for a live duplicate.)
WaitClaims == \A p \in Procs :
  (hs[p] = "waiting" /\ owner \in Procs /\ hs[owner] = "crashed" /\ waited[p] + keyLeft < W)
    ~> (\E q \in Procs : hs[q] = "up" /\ owner = q /\ Present)

\* Waiting ends: the hook claims or gives up.
WaitEnds == \A p \in Procs : (hs[p] = "waiting") ~> (hs[p] \in {"up", "refused"})
=============================================================================
