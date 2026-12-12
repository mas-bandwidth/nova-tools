-------------------------------- MODULE Relay --------------------------------
\* nova-sandbox --net-allow on Linux (netns.go, netns_linux.go, wall_linux.go): the hidden
\* child, in a user and network namespace of its own, sets lo up, makes a listener for each
\* named pair, hands each to the parent over a unix socket and closes its copy, sends the
\* end, drops every capability, applies the wall and execs the command. A pair the code
\* may leave out (Optional: localhost's ::1 half on a namespace with no ::1) is skipped.
\* The parent takes listeners until the end, relays them, and closes them all once the
\* child is gone. Any step before the exec may fail, and then no command runs; the
\* socket's end before the end message (Eof) serves nothing.
\*
\* The channel may be hostile (Hostile): before the end it may carry Bad, an address no
\* --net-allow named or a descriptor that is not the listener its header says (a child
\* that is not this code: readRelay's want filter and checkListener). The parent then
\* stops taking, closes what it took, and relays nothing.
\*
\* Broken = "none" is the code. Reversed witnesses, each must fail:
\*   "keepslistener"  the child keeps its copy of each listener it sent:
\*                    CommandHoldsNoListener
\*   "capsatexec"     the child applies the wall and execs before it drops its
\*                    capabilities: CommandHasNoCapability
\*   "nofilter"       the parent takes whatever the channel carries: RelayOnlyNamed
\*
\* Bound to the code by RelayTrace.tla: relay_trace_test.go drives the real setupRelay
\* (the child) and readRelay (the parent) over a recording kernel and a scheduled channel
\* and writes each walk to RelayLog.tla. Not bound: Wall, Exec and Exit, which the test
\* records as execWall does them once setupRelay returns no refusal; the serving after
\* the end (relayHook.serve: the cap of relayMaxConns, each connection closed when it
\* ends), covered by the functional tests; and the kernel's own checks.
EXTENDS Sequences, FiniteSets

CONSTANTS Pairs,     \* the addresses --net-allow names
          Optional,  \* the pairs the child may skip
          Bad,       \* a message that is not a listener for a named pair
          Hostile,   \* the channel may carry Bad
          Broken

VARIABLES child,      \* the child's step
          made,       \* pairs the child has handled: listened on and sent, or skipped
          held,       \* listeners the child holds a descriptor for
          caps,       \* the child still has its namespace capabilities
          channel,    \* messages in flight to the parent: a pair, Bad, or "end"
          parent,     \* the parent's step
          relayed,    \* listeners the parent holds and relays
          cmdHeld,    \* what the command was started holding: listeners
          cmdCaps,    \* and whether it had capabilities
          ran         \* the command started

vars == <<child, made, held, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

Steps == {"start", "lo", "listening", "ended", "dropped", "walled", "running", "exited", "failed"}

Init == /\ child = "start" /\ made = {} /\ held = {} /\ caps = TRUE /\ channel = <<>>
        /\ parent = "receiving" /\ relayed = {} /\ cmdHeld = {} /\ cmdCaps = FALSE /\ ran = FALSE

\* Any step before the exec may fail: the child exits and its end of the socket closes.
Fail == /\ child \in {"start", "lo", "listening", "ended", "dropped", "walled"}
        /\ child' = "failed" /\ held' = {}
        /\ UNCHANGED <<made, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

LoUp == /\ child = "start" /\ child' = "lo"
        /\ UNCHANGED <<made, held, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

\* One pair: listen, send, and close the child's copy (not under "keepslistener").
Hand(a) == /\ child \in {"lo", "listening"} /\ a \in Pairs \ made
           /\ child' = "listening" /\ made' = made \cup {a}
           /\ channel' = Append(channel, a)
           /\ held' = IF Broken = "keepslistener" THEN held \cup {a} ELSE held
           /\ UNCHANGED <<caps, parent, relayed, cmdHeld, cmdCaps, ran>>

\* An optional pair the namespace cannot listen on is left out.
Skip(a) == /\ child \in {"lo", "listening"} /\ a \in Optional \ made
           /\ child' = "listening" /\ made' = made \cup {a}
           /\ UNCHANGED <<held, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

SendEnd == /\ child \in {"lo", "listening"} /\ made = Pairs
           /\ child' = "ended" /\ channel' = Append(channel, "end")
           /\ UNCHANGED <<made, held, caps, parent, relayed, cmdHeld, cmdCaps, ran>>

DropCaps == /\ child = "ended" /\ child' = "dropped" /\ caps' = FALSE
            /\ UNCHANGED <<made, held, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

\* Landlock and seccomp; under "capsatexec" the capabilities are not dropped first.
Wall == /\ \/ child = "dropped"
           \/ Broken = "capsatexec" /\ child = "ended"
        /\ child' = "walled"
        /\ UNCHANGED <<made, held, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

Exec == /\ child = "walled" /\ child' = "running"
        /\ cmdHeld' = held /\ cmdCaps' = caps /\ ran' = TRUE
        /\ UNCHANGED <<made, held, caps, channel, parent, relayed>>

Exit == /\ child = "running" /\ child' = "exited" /\ held' = {}
        /\ UNCHANGED <<made, caps, channel, parent, relayed, cmdHeld, cmdCaps, ran>>

\* A hostile channel carries Bad before the end; one at a time in flight, which keeps the
\* channel finite.
Inject == /\ Hostile /\ child \in {"lo", "listening"} /\ parent = "receiving"
          /\ \A i \in DOMAIN channel : channel[i] # Bad
          /\ channel' = Append(channel, Bad)
          /\ UNCHANGED <<child, made, held, caps, parent, relayed, cmdHeld, cmdCaps, ran>>

ChildNext == \/ Inject \/ Fail \/ LoUp \/ \E a \in Pairs : Hand(a) \/ Skip(a)
             \/ SendEnd \/ DropCaps \/ Wall \/ Exec \/ Exit

\* The parent takes one message: a named pair it holds once, and the end ends the taking.
\* Anything else ends it too, and every listener taken is closed.
Recv == /\ parent = "receiving" /\ channel # <<>>
        /\ LET m == Head(channel) IN
           CASE m = "end" -> parent' = "relaying" /\ relayed' = relayed
             [] m \in Pairs \ relayed \/ Broken = "nofilter" -> parent' = parent /\ relayed' = relayed \cup {m}
             [] OTHER -> parent' = "refused" /\ relayed' = {}
        /\ channel' = Tail(channel)
        /\ UNCHANGED <<child, made, held, caps, cmdHeld, cmdCaps, ran>>

\* The socket's end before the end message: the child stopped early, and nothing taken is
\* served.
Eof == /\ parent = "receiving" /\ channel = <<>> /\ child \in {"failed", "exited"}
       /\ parent' = "refused" /\ relayed' = {}
       /\ UNCHANGED <<child, made, held, caps, channel, cmdHeld, cmdCaps, ran>>

\* The wait and the reaping returned: every listener and connection is closed.
Done == /\ parent \in {"receiving", "relaying", "refused"} /\ child \in {"failed", "exited"}
        /\ parent' = "closed" /\ relayed' = {} /\ channel' = <<>>
        /\ UNCHANGED <<child, made, held, caps, cmdHeld, cmdCaps, ran>>

ParentNext == Recv \/ Eof \/ Done

Finished == parent = "closed" /\ UNCHANGED vars

Next == ChildNext \/ ParentNext \/ Finished

Spec == Init /\ [][Next]_vars /\ WF_vars(ParentNext)

TypeOK == /\ child \in Steps /\ made \subseteq Pairs /\ held \subseteq Pairs /\ caps \in BOOLEAN
          /\ parent \in {"receiving", "relaying", "refused", "closed"} /\ relayed \subseteq Pairs \cup {Bad}
          /\ cmdHeld \subseteq Pairs /\ cmdCaps \in BOOLEAN /\ ran \in BOOLEAN

\* The command never holds a listener: only the relay accepts on them.
CommandHoldsNoListener == ran => cmdHeld = {}
\* The command never starts with a capability, even in its own namespace.
CommandHasNoCapability == ran => ~cmdCaps
\* The command runs only once every named pair is handed over or skipped.
CommandAfterEveryPair == ran => made = Pairs
\* The relay holds only what --net-allow named.
RelayOnlyNamed == relayed \subseteq Pairs
\* A hand-over that went wrong relays nothing.
RefusedRelaysNothing == parent = "refused" => relayed = {}
\* Closed is closed: nothing is relayed after the child is gone.
ClosedHoldsNothing == parent = "closed" => relayed = {}

\* Once the child is gone, the parent closes everything.
Closes == (child \in {"failed", "exited"}) ~> (parent = "closed")
=============================================================================
