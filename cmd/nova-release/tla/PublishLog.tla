------------------------------ MODULE PublishLog ------------------------------
(* The ledger decisions publish made in trace_functional_test.go, distinct and in the order first made: the stage *)
(* ("plan" before the push, "confirm" after it), GitHub's main and tag as read, the ledger's newest line for each,  *)
(* the refs pushed and the refs a line was written for. Written by the test (RELEASE_UPDATE_LOG=1);                 *)
(* PublishTrace.tla checks each is the decision of Publish.tla.                                                     *)
N(sha, kind) == [sha |-> sha, kind |-> kind]
P(stage, gm, gt, nm, nt, push, wrote) == [stage |-> stage, github |-> [main |-> gm, tag |-> gt],
                                          newest |-> [main |-> nm, tag |-> nt], push |-> push, wrote |-> wrote]
PublishSteps == <<
    P("plan", "start", "none", N("none", "none"), N("none", "none"), {"main", "tag"}, {"main", "tag"}),
    P("confirm", "target", "target", N("target", "pending"), N("target", "pending"), {}, {"main", "tag"}),
    P("plan", "target", "target", N("target", "pending"), N("target", "pending"), {}, {}),
    P("plan", "target", "target", N("target", "done"), N("target", "done"), {}, {}),
    P("confirm", "target", "target", N("target", "done"), N("target", "done"), {}, {}),
    P("plan", "start", "none", N("target", "pending"), N("target", "pending"), {"main", "tag"}, {}),
    P("plan", "target", "none", N("target", "base"), N("none", "none"), {"tag"}, {"tag"}),
    P("confirm", "target", "target", N("target", "base"), N("target", "pending"), {}, {"tag"})
>>
=============================================================================
