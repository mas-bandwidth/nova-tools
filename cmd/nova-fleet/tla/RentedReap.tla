----------------------------- MODULE RentedReap -----------------------------
(***************************************************************************)
(* nova-fleet rented reap (rented_reap.go): a rented box is a lease,       *)
(* returned at its return_by unless renewed first.                         *)
(*                                                                         *)
(* Four records name handles at a vendor. r1 names h1 and h5, and h5 is a  *)
(* fleet machine; r2 and r4 both name h3; r3 is standing (kept on purpose) *)
(* and names h4; h6 bills and no record names it. A handle is matched      *)
(* exactly when only its record names it and it is no fleet machine       *)
(* (match). The clock ticks; a record is renewed (its return_by moved      *)
(* later) at any time while it is open; a resource may vanish by itself    *)
(* (an instance that died). The reap returns a handle of a record past its *)
(* return_by that is not standing, only one it matched exactly, and closes *)
(* a record once nothing it names is listed.                               *)
(*                                                                         *)
(* The broken constants are the reversed witnesses: a reap that ignores    *)
(* the return_by, one that returns a standing record's handles, and one    *)
(* that returns every handle a record names, matched exactly or not.       *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS MaxT, IgnoreDeadline, IgnoreStanding, ReturnUnmatched

Records == {"r1", "r2", "r3", "r4"}
Handles == {"h1", "h2", "h3", "h4", "h5", "h6"}
Standing == {"r3"}
Machines == {"h5"}
Named(r) == CASE r = "r1" -> {"h1", "h5"}
              [] r = "r2" -> {"h2", "h3"}
              [] r = "r3" -> {"h4"}
              [] r = "r4" -> {"h3"}

Exact(r, h) == /\ h \in Named(r)
               /\ h \notin Machines
               /\ \A o \in Records \ {r} : h \notin Named(o)

VARIABLES now,       \* the clock
          deadline,  \* each record's return_by
          live,      \* the handles the vendor lists
          open,      \* the records not yet closed
          log        \* each return: <<record, handle, time, its return_by then>>

vars == <<now, deadline, live, open, log>>

Init == /\ now = 0
        /\ deadline = [r \in Records |-> IF r = "r4" THEN 2 ELSE 1]
        /\ live = Handles
        /\ open = Records
        /\ log = {}

Due(r) == /\ (IgnoreStanding \/ r \notin Standing)
          /\ (IgnoreDeadline \/ now >= deadline[r])

Tick == /\ now < MaxT
        /\ now' = now + 1
        /\ UNCHANGED <<deadline, live, open, log>>

Renew(r) == /\ r \in open /\ r \notin Standing /\ deadline[r] < MaxT
            /\ deadline' = [deadline EXCEPT ![r] = @ + 1]
            /\ UNCHANGED <<now, live, open, log>>

Vanish(h) == /\ h \in live
             /\ live' = live \ {h}
             /\ UNCHANGED <<now, deadline, open, log>>

Reap(r, h) == /\ r \in open /\ Due(r) /\ h \in live
              /\ IF ReturnUnmatched THEN h \in Named(r) ELSE Exact(r, h)
              /\ live' = live \ {h}
              /\ log' = log \cup {<<r, h, now, deadline[r]>>}
              /\ UNCHANGED <<now, deadline, open>>

Close(r) == /\ r \in open /\ Due(r) /\ Named(r) \cap live = {}
            /\ open' = open \ {r}
            /\ UNCHANGED <<now, deadline, live, log>>

Next == \/ Tick
        \/ \E r \in Records : Renew(r) \/ Close(r)
        \/ \E h \in Handles : Vanish(h)
        \/ \E r \in Records, h \in Handles : Reap(r, h)

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

TypeOK == /\ now \in 0..MaxT
          /\ deadline \in [Records -> 0..MaxT]
          /\ live \subseteq Handles
          /\ open \subseteq Records

\* the reap returns only a handle its record names and matched exactly
OnlyExact == \A e \in log : Exact(e[1], e[2])

\* never before the return_by in force when it returned it
NotBeforeDeadline == \A e \in log : e[3] >= e[4]

\* never a standing record's
NeverStanding == \A e \in log : e[1] \notin Standing

\* a closed record names nothing the vendor still lists
ClosedMeansNothingLeft == \A r \in Records \ open : Named(r) \cap live = {}

\* every handle matched exactly, of a record that is not standing, is returned in the end
Returned == \A r \in Records \ Standing : \A h \in Named(r) : Exact(r, h) => <>(h \notin live)
=============================================================================
