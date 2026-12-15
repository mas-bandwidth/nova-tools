----------------------------- MODULE WatchTrace -----------------------------
(* The code bound to the model: every watch run in trace_functional_test.go (WatchLog.tla, written by that test  *)
(* and held equal to what the code did) is the decision of Watch.tla: the differences it found stuck, the        *)
(* messages it tried, and what it kept as mailed. Reversed witness: the same runs checked with ResetOnClear      *)
(* FALSE, where a cleared finding would stay mailed, must be refused.                                           *)
EXTENDS Watch, WatchLog, Sequences

CONSTANT Log

TraceMatches ==
    /\ runs \in Nat
    /\ \A k \in 1..Len(Log) :
          /\ StuckOf(Log[k].before, Log[k].now) = Log[k].stuck
          /\ ToSend(Log[k].mailed, Log[k].cur, Log[k].rs) = Log[k].tried
          /\ Log[k].sent \subseteq Log[k].tried
          /\ NextMailed(Log[k].mailed, Log[k].cur, Log[k].rs, Log[k].sent) = Log[k].after

TraceNext == UNCHANGED vars
=============================================================================
