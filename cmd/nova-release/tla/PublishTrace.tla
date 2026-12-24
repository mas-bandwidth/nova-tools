---------------------------- MODULE PublishTrace ----------------------------
(* The code bound to the model: every ledger decision publish made in trace_functional_test.go (PublishLog.tla,  *)
(* written by that test and held equal to what the code did) is the decision of Publish.tla. Reversed           *)
(* witnesses: the same decisions checked with IntentFirst FALSE (the ledger written only after the push) or with *)
(* CheckGitHub FALSE (a push without reading GitHub): both must be refused.                                       *)
EXTENDS Publish, PublishLog

CONSTANT Log

\* pc \in ... makes it a state predicate, which TLC checks as an invariant and reports when violated
TraceMatches ==
    /\ pc \in {"idle"}
    /\ \A k \in 1..Len(Log) :
          IF Log[k].stage = "plan"
          THEN /\ ToPushOf(Log[k].github) = Log[k].push
               /\ IntentOf(Log[k].newest, Log[k].push) = Log[k].wrote
          ELSE ConfirmOf(Log[k].github, Log[k].newest) = Log[k].wrote

TraceNext == UNCHANGED vars
=============================================================================
