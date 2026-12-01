-------------------------------- MODULE Reap --------------------------------
\* nova-sandbox's waiter on Linux (supervise_unix.go, reap.go, reap_linux.go):
\* it waits for the command, then kills and reaps every process the command left
\* below it, and returns. NothingOutlives: when it returns, or dies, no process
\* the command started is running.
\*
\* st[p]      "none" (not forked yet), "alive", "zombie" or "reaped"
\* parent[p]  a process, Waiter, or Init (an orphan out of the waiter's reach)
\* pending[p] a SIGKILL sent to p. Recorded, not acted on: a process may fork
\*            or exit whatever was sent, so a kill that lands late or never
\*            is allowed, and NothingOutlives rests on the end condition alone
\* pc         the waiter: "wait" for the command, then rounds of "list"
\*            (/proc's children lists), "kill" (a SIGKILL to each listed),
\*            "reap" (wait4 until no exited child is left); "done" when wait4
\*            says it has no child (ECHILD), "dead" when a signal killed it
\* snap       the processes the last list showed. /proc's children lists are
\*            exact only for a frozen task, so a list is any subset of the
\*            running processes below the waiter.
\*
\* Broken = "none" is the code. Reversed witnesses, each must fail
\* NothingOutlives:
\*   "nosubreaper"  no PR_SET_CHILD_SUBREAPER: an orphan goes to init and is
\*                  out of the waiter's sight
\*   "listonly"     the reaping ends on an empty list rather than ECHILD
\*   "nosignals"    the four signals stop being caught before the reaping:
\*                  a second Ctrl-C kills the waiter halfway
\*
\* Not checked: that the rounds converge (reapRounds bounds them; a run that
\* hits the bound is a refusal, not a return). Not modelled: pid reuse (killKin's pidfd and parent check; every process
\* here has its own id), the bound of reapRounds (a run that hits it is a
\* refusal, not a return), SIGKILL of the waiter (the README's one gap), and
\* the command's own Pdeathsig.
EXTENDS Naturals, FiniteSets

CONSTANTS N, Broken

Procs == 1..N
Cmd == 1
Waiter == 0     \* the waiter, a pid no forked process has
Init == N + 1   \* init, likewise

VARIABLES st, parent, pending, pc, snap

vars == <<st, parent, pending, pc, snap>>

TypeOK ==
  /\ st \in [Procs -> {"none", "alive", "zombie", "reaped"}]
  /\ parent \in [Procs -> Procs \cup {Waiter, Init}]
  /\ pending \in [Procs -> BOOLEAN]
  /\ pc \in {"wait", "list", "kill", "reap", "done", "dead"}
  /\ snap \subseteq Procs

\* p's chain of parents reaches the waiter.
RECURSIVE BelowIn(_, _)
BelowIn(p, k) ==
  IF k = 0 THEN FALSE
  ELSE IF parent[p] = Waiter THEN TRUE
  ELSE IF parent[p] = Init THEN FALSE
  ELSE BelowIn(parent[p], k - 1)
Below(p) == BelowIn(p, N + 1)

\* Who an orphan goes to: the nearest subreaper above it.
Adopter == IF Broken = "nosubreaper" \/ pc = "dead" THEN Init ELSE Waiter

Init_ ==
  /\ st = [p \in Procs |-> IF p = Cmd THEN "alive" ELSE "none"]
  /\ parent = [p \in Procs |-> Waiter]
  /\ pending = [p \in Procs |-> FALSE]
  /\ pc = "wait"
  /\ snap = {}

\* --- the command's processes ------------------------------------------------

Fork(p) ==
  /\ st[p] = "alive"
  /\ \E q \in Procs :
       /\ st[q] = "none"
       /\ st' = [st EXCEPT ![q] = "alive"]
       /\ parent' = [parent EXCEPT ![q] = p]
  /\ UNCHANGED <<pending, pc, snap>>

\* p ends, by itself or when its SIGKILL lands; its children are orphans.
Exit(p) ==
  /\ st[p] = "alive"
  /\ st' = [st EXCEPT ![p] = "zombie"]
  /\ parent' = [q \in Procs |->
                  IF parent[q] = p /\ st[q] \in {"alive", "zombie"} THEN Adopter ELSE parent[q]]
  /\ UNCHANGED <<pending, pc, snap>>

\* --- the waiter -------------------------------------------------------------

\* cmd.Wait returns: the command is reaped.
CmdWaited ==
  /\ pc = "wait" /\ st[Cmd] = "zombie"
  /\ st' = [st EXCEPT ![Cmd] = "reaped"]
  /\ pc' = "list"
  /\ UNCHANGED <<parent, pending, snap>>

List ==
  /\ pc = "list"
  /\ \E s \in SUBSET {p \in Procs : st[p] = "alive" /\ Below(p)} : snap' = s
  /\ pc' = "kill"
  /\ UNCHANGED <<st, parent, pending>>

Kill ==
  /\ pc = "kill"
  /\ pending' = [p \in Procs |-> pending[p] \/ (p \in snap /\ st[p] = "alive")]
  /\ pc' = "reap"
  /\ UNCHANGED <<st, parent, snap>>

ReapOne ==
  /\ pc = "reap"
  /\ \E p \in Procs :
       /\ st[p] = "zombie" /\ parent[p] = Waiter
       /\ st' = [st EXCEPT ![p] = "reaped"]
  /\ UNCHANGED <<parent, pending, pc, snap>>

NoChild ==
  IF Broken = "listonly" THEN snap = {}
  ELSE ~\E p \in Procs : parent[p] = Waiter /\ st[p] \in {"alive", "zombie"}

EndRound ==
  /\ pc = "reap"
  /\ ~\E p \in Procs : st[p] = "zombie" /\ parent[p] = Waiter
  /\ pc' = IF NoChild THEN "done" ELSE "list"
  /\ UNCHANGED <<st, parent, pending, snap>>

\* A second SIGINT or SIGTERM during the reaping. The code keeps catching it;
\* "nosignals" lets it kill the waiter, whose children go to init.
Interrupt ==
  /\ Broken = "nosignals"
  /\ pc \in {"list", "kill", "reap"}
  /\ pc' = "dead"
  /\ parent' = [q \in Procs |-> IF parent[q] = Waiter THEN Init ELSE parent[q]]
  /\ UNCHANGED <<st, pending, snap>>

Next ==
  \/ \E p \in Procs : Fork(p) \/ Exit(p)
  \/ CmdWaited \/ List \/ Kill \/ ReapOne \/ EndRound \/ Interrupt

Spec == Init_ /\ [][Next]_vars

NothingOutlives == pc \in {"done", "dead"} => \A p \in Procs : st[p] # "alive"
=============================================================================
