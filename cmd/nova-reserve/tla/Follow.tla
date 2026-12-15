------------------------------- MODULE Follow -------------------------------
\* nova-reserve follow (cmd/nova-reserve/follow.go follower.tick): one follower
\* beside a server whose load comes and goes, and shared takers on the same
\* machine. Each tick the follower reads the server (busy or quiet), then:
\* wanting the hold and not holding all, it makes one exclusive taker step (the
\* gate exclusive, kept across ticks, then all exclusive, free only once no
\* shared holder is left); not wanting it, it lets go of whatever it holds.
\* It wants the hold while the server is busy and, once it holds all, until
\* the server has been quiet for Idle ticks (holdWanted). The locks themselves
\* are SlotFiles.tla's; here a shared taker passes only a free gate and holds
\* all shared, which is all this model needs of them.
\*
\* Time is the follower's own ticks: quiet counts the ticks since its last busy
\* read, capped at Idle. The server's load is the environment: it changes at
\* most Flips times, so a run ends in a steady load and the liveness below
\* is about that steady load.
\*
\* Not modelled, and why it is safe to leave out:
\*   - Another exclusive taker (a benchmark under run --exclusive) holding the
\*     gate. The follower's step then takes nothing and fpc stays "free" (the
\*     code's waiting flag only quiets the log), so it is the shared-taker case
\*     with no lock held by the follower: SlotFiles.tla checks that two
\*     exclusive takers never overlap, and once the other lets go the
\*     follower's next tick is a tick from "free".
\*   - A probe that keeps failing. The code counts a failed probe as a quiet
\*     read, so a failing probe is load = "quiet" here: QuietReleases covers it,
\*     and the hold ends Idle ticks after the last busy read.
\*
\* Broken = "none" is the design. Reversed witnesses, each must fail:
\*   "noall"      the follower counts itself held once it has the gate, without
\*                taking all: FollowerAlone fails
\*   "norelease"  the follower never lets go once held: QuietReleases fails
EXTENDS Naturals, FiniteSets

CONSTANTS Procs, Idle, Flips, Rounds, Broken

VARIABLES load, flips, fpc, quiet, run, rounds

vars == <<load, flips, fpc, quiet, run, rounds>>

\* fpc: "free" holds nothing; "gate" holds the gate and waits for all; "held"
\* holds gate and all.
TypeOK ==
  /\ load \in {"busy", "quiet"} /\ flips \in 0..Flips
  /\ fpc \in {"free", "gate", "held"} /\ quiet \in 0..Idle
  /\ run \subseteq Procs /\ rounds \in [Procs -> 0..Rounds]

Init ==
  /\ load \in {"busy", "quiet"} /\ flips = 0
  /\ fpc = "free" /\ quiet = Idle
  /\ run = {} /\ rounds = [p \in Procs |-> 0]

\* The environment: the server's load changes.
Flip ==
  /\ flips < Flips
  /\ load' = IF load = "busy" THEN "quiet" ELSE "busy"
  /\ flips' = flips + 1
  /\ UNCHANGED <<fpc, quiet, run, rounds>>

\* A shared taker starts while no exclusive taker holds the gate, and ends.
Start(p) ==
  /\ p \notin run /\ rounds[p] < Rounds /\ fpc = "free"
  /\ run' = run \cup {p} /\ rounds' = [rounds EXCEPT ![p] = @ + 1]
  /\ UNCHANGED <<load, flips, fpc, quiet>>

Finish(p) ==
  /\ p \in run /\ run' = run \ {p}
  /\ UNCHANGED <<load, flips, fpc, quiet, rounds>>

\* holdWanted, with quiet' the ticks since the last busy read after this one.
Want(busy, q) == busy \/ (fpc = "held" /\ q < Idle)

\* One tick: read, decide, step or let go.
Tick ==
  LET busy == load = "busy"
      q == IF busy THEN 0 ELSE IF quiet < Idle THEN quiet + 1 ELSE Idle
  IN /\ quiet' = q
     /\ fpc' = CASE Want(busy, q) /\ fpc # "held" ->
                      IF run = {} \/ Broken = "noall" THEN "held" ELSE "gate"
                 [] Want(busy, q) -> "held"
                 [] Broken = "norelease" /\ fpc = "held" -> "held"
                 [] OTHER -> "free"
     /\ UNCHANGED <<load, flips, run, rounds>>

Next == Tick \/ Flip \/ \E p \in Procs : Start(p) \/ Finish(p)

Spec == Init /\ [][Next]_vars /\ WF_vars(Tick) /\ \A p \in Procs : WF_vars(Finish(p))

\* Mutual exclusion: the follower's hold and a shared run never overlap.
FollowerAlone == fpc = "held" => run = {}

\* The follower holds only within Idle ticks of a busy read.
HeldOnlyWhenRecent == fpc = "held" => quiet < Idle

\* A steady quiet load ends every hold and every wait.
QuietReleases == (load = "quiet" /\ flips = Flips) ~> (fpc = "free")

\* A steady busy load is held, once the running shared takers end.
BusyIsHeld == (load = "busy" /\ flips = Flips) ~> (fpc = "held")
=============================================================================
