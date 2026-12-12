------------------------------ MODULE RelayTrace ------------------------------
(* The code bound to the model: every walk of cmd/nova-sandbox/relay_trace_test.go (RelayLog.tla, *)
(* written by that test and held equal to what the code does) is a behaviour of Relay.tla: from     *)
(* Init, each record is the action it names, ending in the state recorded. TraceAccepted fails at   *)
(* the first record the model refuses. Reversed witnesses: BrokenKeepsListener                      *)
(* (RelayTraceBrokenKeepsListener.cfg), setupRelay over a kernel whose close keeps the child's      *)
(* copy, refused at its first Hand; and BrokenNoFilter (RelayTraceBrokenNoFilter.cfg), readRelay    *)
(* taking every address and every descriptor, refused where it takes the hostile message.           *)
EXTENDS Relay, RelayLog, Naturals, Sequences

CONSTANT Log

VARIABLES w, l

Is(r) ==
  /\ child = r.child /\ made = r.made /\ held = r.held /\ caps = r.caps /\ channel = r.channel
  /\ parent = r.parent /\ relayed = r.relayed /\ cmdHeld = r.cmdHeld /\ cmdCaps = r.cmdCaps /\ ran = r.ran

Becomes(r) ==
  /\ child' = r.child /\ made' = r.made /\ held' = r.held /\ caps' = r.caps /\ channel' = r.channel
  /\ parent' = r.parent /\ relayed' = r.relayed /\ cmdHeld' = r.cmdHeld /\ cmdCaps' = r.cmdCaps /\ ran' = r.ran

\* The record's action as Next takes it.
Act(r) ==
  CASE r.a = "LoUp"     -> LoUp
    [] r.a = "Hand"     -> Hand(r.p)
    [] r.a = "Skip"     -> Skip(r.p)
    [] r.a = "SendEnd"  -> SendEnd
    [] r.a = "DropCaps" -> DropCaps
    [] r.a = "Wall"     -> Wall
    [] r.a = "Exec"     -> Exec
    [] r.a = "Exit"     -> Exit
    [] r.a = "Fail"     -> Fail
    [] r.a = "Inject"   -> Inject
    [] r.a = "Recv"     -> Recv
    [] r.a = "Eof"      -> Eof
    [] r.a = "Done"     -> Done
    [] OTHER            -> FALSE

TraceInit == w \in 1..Len(Log) /\ l = 1 /\ Init /\ Is(Log[w][1])

TraceNext == l < Len(Log[w]) /\ l' = l + 1 /\ UNCHANGED w /\ Act(Log[w][l + 1]) /\ Becomes(Log[w][l + 1])

\* Every record is accepted: the walk is at its end or its next record is a step.
TraceAccepted == l = Len(Log[w]) \/ ENABLED TraceNext
=============================================================================
