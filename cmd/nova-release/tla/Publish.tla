------------------------------- MODULE Publish -------------------------------
(***************************************************************************)
(* nova-release publish (publish.go, ledger.go): the refs it writes to     *)
(* GitHub and the ledger lines that account for them, across runs that can *)
(* stop at any point and be run again.                                     *)
(*                                                                         *)
(* GitHub holds main at "start" and no tag; the ledger holds main's        *)
(* baseline. A run reads GitHub's refs and decides which to push           *)
(* (ToPushOf), writes a pending line for each it has not written already   *)
(* (IntentOf), pushes them atomically (the push lands whole, or GitHub     *)
(* refuses it and the run ends), and confirms each ref GitHub holds at its *)
(* target (ConfirmOf). A run can stop between any two steps (Crash); the   *)
(* checks before the push, the release and the comments write no ref and  *)
(* are not modelled. ToPushOf, IntentOf and ConfirmOf are the code's       *)
(* decisions: PublishTrace.tla checks every decision the functional tests  *)
(* saw the code make is theirs.                                            *)
(*                                                                         *)
(* Reversed witnesses: IntentFirst FALSE is the ledger written only after  *)
(* the push, so a run that stops between them leaves a ref on GitHub no    *)
(* line accounts for; CheckGitHub FALSE is a run that pushes without       *)
(* reading what GitHub holds, so a run after one that pushed pushes again. *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS MaxRuns, IntentFirst, CheckGitHub

Refs == {"main", "tag"}
Start == [r \in Refs |-> IF r = "main" THEN "start" ELSE "none"]
Pending == [sha |-> "target", kind |-> "pending"]

\* the refs a run pushes: those GitHub does not hold at their target (publish.go)
ToPushOf(github) == IF CheckGitHub THEN {r \in Refs : github[r] # "target"} ELSE Refs

\* the pending lines written before the push (ledger.go intentLines)
IntentOf(newest, push) == IF IntentFirst THEN {r \in push : newest[r] # Pending} ELSE {}

\* the lines written once GitHub holds the refs (ledger.go confirmLines)
ConfirmOf(github, newest) ==
    {r \in Refs : github[r] = "target" /\ ~(newest[r].sha = "target" /\ newest[r].kind \in {"base", "done"})}

VARIABLES gh,      \* GitHub's refs
          ledger,  \* the ledger's lines, in order
          pc,      \* where the current run is
          push,    \* the refs it decided to push
          runs,    \* runs begun
          again    \* a push carried a ref GitHub held at its target already

vars == <<gh, ledger, pc, push, runs, again>>

Lines(rs, kind) == (IF "main" \in rs THEN <<[ref |-> "main", sha |-> "target", kind |-> kind]>> ELSE <<>>)
                   \o (IF "tag" \in rs THEN <<[ref |-> "tag", sha |-> "target", kind |-> kind]>> ELSE <<>>)

Max(s) == CHOOSE i \in s : \A j \in s : j <= i

LastOf(r) == LET is == {i \in 1..Len(ledger) : ledger[i].ref = r}
             IN IF is = {} THEN [sha |-> "none", kind |-> "none"]
                ELSE [sha |-> ledger[Max(is)].sha, kind |-> ledger[Max(is)].kind]

Newest == [r \in Refs |-> LastOf(r)]

\* what watch accounts for (ledger.go accounted): the newest confirmed line's sha and each pending one's after it
Known(r) == LET cs == {i \in 1..Len(ledger) : ledger[i].ref = r /\ ledger[i].kind # "pending"}
                c == IF cs = {} THEN 0 ELSE Max(cs)
            IN {ledger[i].sha : i \in {j \in 1..Len(ledger) :
                                          ledger[j].ref = r /\ (j = c \/ (j > c /\ ledger[j].kind = "pending"))}}

Init == /\ gh = Start
        /\ ledger = <<[ref |-> "main", sha |-> "start", kind |-> "base"]>>
        /\ pc = "idle"
        /\ push = {}
        /\ runs = 0
        /\ again = FALSE

Begin == /\ pc = "idle" /\ runs < MaxRuns
         /\ pc' = "plan" /\ runs' = runs + 1
         /\ UNCHANGED <<gh, ledger, push, again>>

Plan == /\ pc = "plan"
        /\ push' = ToPushOf(gh)
        /\ ledger' = ledger \o Lines(IntentOf(Newest, ToPushOf(gh)), "pending")
        /\ pc' = "push"
        /\ UNCHANGED <<gh, runs, again>>

Push == /\ pc = "push"
        /\ again' = (again \/ \E r \in push : gh[r] = "target")
        /\ \/ /\ gh' = [r \in Refs |-> IF r \in push THEN "target" ELSE gh[r]]
              /\ pc' = "confirm"
           \/ /\ push # {}
              /\ gh' = gh
              /\ pc' = "idle"
        /\ UNCHANGED <<ledger, push, runs>>

Settle == /\ pc = "confirm"
          /\ ledger' = ledger \o Lines(ConfirmOf(gh, Newest), "done")
          /\ pc' = "done"
          /\ UNCHANGED <<gh, push, runs, again>>

Finish == /\ pc = "done"
          /\ pc' = "idle"
          /\ UNCHANGED <<gh, ledger, push, runs, again>>

Crash == /\ pc \in {"plan", "push", "confirm"}
         /\ pc' = "idle"
         /\ UNCHANGED <<gh, ledger, push, runs, again>>

Next == Begin \/ Plan \/ Push \/ Settle \/ Finish \/ Crash

Spec == Init /\ [][Next]_vars

TypeOK == /\ gh \in [Refs -> {"start", "none", "target"}]
          /\ pc \in {"idle", "plan", "push", "confirm", "done"}
          /\ push \subseteq Refs
          /\ runs \in 0..MaxRuns

\* every ref GitHub holds is one the ledger accounts for, whenever the run stops
NoUnledgeredRef == \A r \in Refs : gh[r] = "none" \/ gh[r] \in Known(r)

\* no run pushes a ref GitHub holds at its target already: a run after any partial one never pushes twice
NoDoublePush == ~again

\* a run that ended well leaves GitHub at the targets and the ledger confirming them
DoneMeansConfirmed == pc = "done" => \A r \in Refs : gh[r] = "target" /\ Newest[r] = [sha |-> "target", kind |-> "done"]
=============================================================================
