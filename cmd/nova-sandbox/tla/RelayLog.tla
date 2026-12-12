------------------------------- MODULE RelayLog -------------------------------
(* The walks of cmd/nova-sandbox/relay_trace_test.go (TestRelayTracesAreBehavioursOfTheModel), *)
(* as Relay.tla's state after each action: the action and the pair it names, then child, made, *)
(* held, caps, channel, parent, relayed, cmdHeld, cmdCaps and ran. Written by that test         *)
(* (SANDBOX_UPDATE_LOG=1); RelayTrace.tla checks each walk is a behaviour of Relay.tla.          *)
(* BrokenKeepsListener is the same code over a kernel whose close keeps the child's copy, and   *)
(* BrokenNoFilter the same code with readRelay taking every address and every descriptor: each  *)
(* must be refused.                                                                              *)
R(a, p, child, made, held, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran) ==
    [a |-> a, p |-> p, child |-> child, made |-> made, held |-> held, caps |-> caps, channel |-> channel,
     parent |-> parent, relayed |-> relayed, cmdHeld |-> cmdHeld, cmdCaps |-> cmdCaps, ran |-> ran]
BrokenKeepsListener == <<
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {"p4"}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {"p4", "p6"}, TRUE, <<"p4", "p6">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {"p4", "p6"}, TRUE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {"p4", "p6"}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {"p4", "p6"}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {"p4", "p6"}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {"p4", "p6"}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {"p4", "p6"}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "receiving", {"p4"}, {"p4", "p6"}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"end">>, "receiving", {"p4", "p6"}, {"p4", "p6"}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {"p4", "p6"}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {"p4", "p6"}, FALSE, TRUE)
    >>
>>
BrokenNoFilter == <<
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Inject", "-", "lo", {}, {}, TRUE, <<"bad">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"bad", "p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {"bad"}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"bad", "p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"bad", "p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"bad", "p4", "p6"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"bad", "p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"bad", "p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"bad", "p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"bad", "p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"bad", "p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"bad", "p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>
>>
Walks == <<
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "p6">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "p6">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Skip", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Skip", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"end">>, "receiving", {"p4"}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Skip", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Skip", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "relaying", {"p4"}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {"p4"}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "failed", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {"p4"}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {"p4"}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {"p4"}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Eof", "-", "failed", {}, {}, TRUE, <<>>, "refused", {}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4", "p6"}, {}, TRUE, <<>>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "p6">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "failed", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "failed", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"end">>, "receiving", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Fail", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "relaying", {"p4", "p6"}, {}, FALSE, FALSE),
        R("Done", "-", "failed", {"p4", "p6"}, {}, TRUE, <<>>, "closed", {}, {}, FALSE, FALSE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Inject", "-", "lo", {}, {}, TRUE, <<"bad">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"bad", "p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<"p4">>, "refused", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "p6">>, "refused", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Inject", "-", "lo", {}, {}, TRUE, <<"bad">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"bad", "p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"bad", "p4", "p6">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"bad", "p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"bad", "p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"bad", "p4", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"bad", "p4", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"bad", "p4", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Inject", "-", "lo", {}, {}, TRUE, <<"bad">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"bad", "p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<"p4">>, "refused", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "p6">>, "refused", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Inject", "-", "lo", {}, {}, TRUE, <<"bad">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"bad", "p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<"p4">>, "refused", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "p6">>, "refused", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Inject", "-", "listening", {"p4"}, {}, TRUE, <<"bad">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"bad", "p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4", "p6"}, {}, TRUE, <<"p6">>, "refused", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Inject", "-", "listening", {"p4"}, {}, TRUE, <<"p4", "bad">>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"p4", "bad", "p6">>, "receiving", {}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p4", "bad", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p4", "bad", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p4", "bad", "p6", "end">>, "receiving", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p4", "bad", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p4", "bad", "p6", "end">>, "receiving", {}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"bad", "p6", "end">>, "receiving", {"p4"}, {}, FALSE, TRUE),
        R("Recv", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Inject", "-", "listening", {"p4"}, {}, TRUE, <<"bad">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"bad", "p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"bad", "p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>,
    <<
        R("Init", "-", "start", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("LoUp", "-", "lo", {}, {}, TRUE, <<>>, "receiving", {}, {}, FALSE, FALSE),
        R("Hand", "p4", "listening", {"p4"}, {}, TRUE, <<"p4">>, "receiving", {}, {}, FALSE, FALSE),
        R("Recv", "-", "listening", {"p4"}, {}, TRUE, <<>>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Inject", "-", "listening", {"p4"}, {}, TRUE, <<"bad">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Hand", "p6", "listening", {"p4", "p6"}, {}, TRUE, <<"bad", "p6">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("SendEnd", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"bad", "p6", "end">>, "receiving", {"p4"}, {}, FALSE, FALSE),
        R("Recv", "-", "ended", {"p4", "p6"}, {}, TRUE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("DropCaps", "-", "dropped", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Wall", "-", "walled", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, FALSE),
        R("Exec", "-", "running", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Exit", "-", "exited", {"p4", "p6"}, {}, FALSE, <<"p6", "end">>, "refused", {}, {}, FALSE, TRUE),
        R("Done", "-", "exited", {"p4", "p6"}, {}, FALSE, <<>>, "closed", {}, {}, FALSE, TRUE)
    >>
>>
=============================================================================
