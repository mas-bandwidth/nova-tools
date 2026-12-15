------------------------------- MODULE WatchLog -------------------------------
(* The runs watch made in trace_functional_test.go, distinct and in the order first made: the mirror differences  *)
(* seen the run before and this run, the ones found stuck, the findings, the recipients, what had been mailed, the *)
(* messages tried, the ones sent and what is recorded as mailed after. Written by the test (RELEASE_UPDATE_LOG=1); *)
(* WatchTrace.tla checks each is the decision of Watch.tla.                                                        *)
W(before, now, stuck, cur, rs, mailed, tried, sent, after) ==
    [before |-> before, now |-> now, stuck |-> stuck, cur |-> cur, rs |-> rs, mailed |-> mailed, tried |-> tried,
     sent |-> sent, after |-> after]
WatchRuns == <<
    W({}, {}, {}, {}, {"r1", "r2"}, {}, {}, {}, {}),
    W({}, {}, {}, {"k1"}, {"r1", "r2"}, {}, {<<"k1", "r1">>, <<"k1", "r2">>}, {<<"k1", "r1">>, <<"k1", "r2">>}, {<<"k1", "r1">>, <<"k1", "r2">>}),
    W({}, {}, {}, {"k1"}, {"r1", "r2"}, {<<"k1", "r1">>, <<"k1", "r2">>}, {}, {}, {<<"k1", "r1">>, <<"k1", "r2">>}),
    W({}, {}, {}, {}, {"r1", "r2"}, {<<"k1", "r1">>, <<"k1", "r2">>}, {}, {}, {}),
    W({}, {}, {}, {"k1", "k2"}, {"r1", "r2"}, {<<"k1", "r1">>, <<"k1", "r2">>}, {<<"k2", "r1">>, <<"k2", "r2">>}, {}, {<<"k1", "r1">>, <<"k1", "r2">>}),
    W({}, {}, {}, {"k1", "k2"}, {"r1", "r2"}, {<<"k1", "r1">>, <<"k1", "r2">>}, {<<"k2", "r1">>, <<"k2", "r2">>}, {<<"k2", "r1">>, <<"k2", "r2">>}, {<<"k1", "r1">>, <<"k1", "r2">>, <<"k2", "r1">>, <<"k2", "r2">>}),
    W({}, {"d1"}, {}, {}, {"r1"}, {}, {}, {}, {}),
    W({"d1"}, {"d1"}, {"d1"}, {"k3"}, {"r1"}, {}, {<<"k3", "r1">>}, {<<"k3", "r1">>}, {<<"k3", "r1">>}),
    W({"d1"}, {"d1"}, {"d1"}, {"k3"}, {"r1"}, {<<"k3", "r1">>}, {}, {}, {<<"k3", "r1">>}),
    W({"d1"}, {}, {}, {}, {"r1"}, {<<"k3", "r1">>}, {}, {}, {})
>>
=============================================================================
