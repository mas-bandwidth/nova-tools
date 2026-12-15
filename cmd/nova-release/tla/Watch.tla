-------------------------------- MODULE Watch --------------------------------
(***************************************************************************)
(* nova-release watch (watch.go): findings and the mail they send, across  *)
(* runs that remember what was mailed in a state file.                     *)
(*                                                                         *)
(* GitHub may hold a ref the ledger does not account for (drifted, which   *)
(* comes and goes), and a mirrored ref whose GitHub sha the gate may lag   *)
(* (ghSha, gateSha). A run finds the drift, and a mirror difference at the *)
(* same GitHub sha it saw the run before (StuckOf), mails each finding to  *)
(* each recipient it has not mailed (ToSend; any send may fail and is      *)
(* tried again next run), and keeps as mailed only what is still found     *)
(* (NextMailed). An incident is a finding from the run that first finds it *)
(* to the run that no longer does. StuckOf, ToSend and NextMailed are the  *)
(* code's decisions: WatchTrace.tla checks every run the functional tests  *)
(* saw is theirs. A run that stops between a send and its state write      *)
(* sends again next run (at least once): not modelled.                     *)
(*                                                                         *)
(* Reversed witnesses: ResetOnClear FALSE keeps a cleared finding as       *)
(* mailed, so its next incident is never mailed; StuckOnFirstSight calls a *)
(* mirror stuck the first run it differs.                                  *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS Recipients, MaxRuns, ResetOnClear, MailFails, StuckOnFirstSight

Shas == {1, 2}
StuckKey(s) == IF s = 1 THEN "stuck1" ELSE "stuck2"

\* the mirror differences found stuck: those the run before saw too
StuckOf(before, now) == IF StuckOnFirstSight THEN now ELSE before \cap now

\* the messages a run tries: each finding to each recipient not mailed it
ToSend(mailed, cur, rs) == {p \in cur \X rs : p \notin mailed}

\* what the state file keeps as mailed: what is still found, and what was sent
NextMailed(mailed, cur, rs, sent) == IF ResetOnClear THEN {p \in mailed : p[1] \in cur} \cup sent ELSE mailed \cup sent

VARIABLES drifted, ghSha, gateSha,
          differ,   \* the mirror differences the last run saw (its state file)
          before,   \* the ones the run before it saw
          mailed,   \* the state file's mailed pairs
          present,  \* the last run's findings
          incSent,  \* the pairs sent in each finding's current incident
          allSent,  \* the last run sent every message it tried
          twice,    \* a pair was sent twice in one incident
          runs

vars == <<drifted, ghSha, gateSha, differ, before, mailed, present, incSent, allSent, twice, runs>>

Init == /\ drifted = FALSE /\ ghSha = 1 /\ gateSha = 1
        /\ differ = {} /\ before = {} /\ mailed = {} /\ present = {} /\ incSent = {}
        /\ allSent = TRUE /\ twice = FALSE /\ runs = 0

Drift == /\ drifted' = ~drifted
         /\ UNCHANGED <<ghSha, gateSha, differ, before, mailed, present, incSent, allSent, twice, runs>>

Move == /\ \E s \in Shas \ {ghSha} : ghSha' = s
        /\ UNCHANGED <<drifted, gateSha, differ, before, mailed, present, incSent, allSent, twice, runs>>

CatchUp == /\ gateSha # ghSha /\ gateSha' = ghSha
           /\ UNCHANGED <<drifted, ghSha, differ, before, mailed, present, incSent, allSent, twice, runs>>

Run == /\ runs < MaxRuns
       /\ LET now == IF ghSha # gateSha THEN {ghSha} ELSE {}
              cur == (IF drifted THEN {"drift"} ELSE {}) \cup {StuckKey(s) : s \in StuckOf(differ, now)}
              want == ToSend(mailed, cur, Recipients)
              kept == {p \in incSent : p[1] \in cur /\ p[1] \in present}
          IN \E ok \in SUBSET want :
               /\ MailFails \/ ok = want
               /\ twice' = (twice \/ ok \cap kept # {})
               /\ incSent' = kept \cup ok
               /\ mailed' = NextMailed(mailed, cur, Recipients, ok)
               /\ allSent' = (ok = want)
               /\ before' = differ
               /\ differ' = now
               /\ present' = cur
       /\ runs' = runs + 1
       /\ UNCHANGED <<drifted, ghSha, gateSha>>

Next == Drift \/ Move \/ CatchUp \/ Run

Spec == Init /\ [][Next]_vars

\* each recipient is mailed each incident once: never twice, and by a run whose sends all went
MailOncePerIncident == /\ ~twice
                       /\ allSent => present \X Recipients \subseteq incSent

\* a mirror is stuck only when the run before saw the same difference
StuckNeedsTwoRuns == \A s \in Shas : StuckKey(s) \in present => s \in before
=============================================================================
