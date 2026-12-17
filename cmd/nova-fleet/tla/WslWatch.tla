------------------------------ MODULE WslWatch ------------------------------
(* The Windows-side WSL2 and tailnet self-heal ladder of cmd/nova-fleet/windows-runners.yml                 *)
(* (roles/github-runner/files/wsl-watchdog.ps1, task "WSL2 watchdog (<distro>)"). Once a minute, bounded    *)
(* by a 5-minute Task Scheduler ceiling and per-probe millisecond timeouts, the task reads its inputs:      *)
(*   - wsl: for the host distro and each guest distro (a WSL2 distro of the same Windows with interop off,  *)
(*     cmd/nova-fleet/README.md "A WSL guest distro"; Guests of them), its keepalive task is running,       *)
(*     wsl.exe -d <distro> --exec /bin/true exits 0, and its sshd answers TCP on its own port (WslUp: all   *)
(*     of them do);                                                                                         *)
(*   - tail: Windows Tailscale and the coordination server, turned by Classify into "ok", "local" or        *)
(*     "remote" (an HTTP 200-499 from the coordination server is answering; a 5xx or silence is not, so     *)
(*     an ISP, LAN or control-plane outage is "remote" and never reboots the machine). Reach is judged by   *)
(*     the data plane: tailscaled running and a peer answering `tailscale ping` (DERP allowed) is "ok"      *)
(*     whatever Self.Online says. Self.Online is the coordination server's view of this node and reads     *)
(*     FALSE through a routine control long-poll reconnect while peers still answer (Blip): captain,       *)
(*     2026-12-14..17, ten needless reboots began that way (SelfGate is the reversed witness);              *)
(*   - worker: a Runner.Worker process is running;                                                          *)
(*   - hold: an operator hold file exists in hold.d.                                                        *)
(*                                                                                                          *)
(* A tick with ~wsl or tail # "ok" is a miss. After Threshold consecutive misses (Threshold + TailGrace     *)
(* when WSL2 is up and only the tailnet missed: a grace for transient tailnet faults), waiting Backoff(1)   *)
(* ticks after rung 1:                                                                                      *)
(*   1 restart the broken local side without rebooting Windows: when ~wsl, stop every distro's keepalive,   *)
(*     run wsl --shutdown (the one VM all of them run in), restart WslService and start every keepalive     *)
(*     again (never touching a healthy WSL2 for a tailnet miss alone); when tail # "ok", restart the        *)
(*     Windows Tailscale service properly: stop, wait for STOPPED, then start and wait for RUNNING. A start *)
(*     issued while the stop is still pending is refused and leaves tailscaled down, a local fault the      *)
(*     watch made itself, which rung 2 then reboots for (captain 2026-12-17 16:01Z; RacyRestart is the      *)
(*     reversed witness: NoSelfInflictedReboot);                                                            *)
(*   2 reboot Windows, after rung 1's backoff when ~wsl or tail = "local":                                  *)
(*     - never for a remote tailnet miss while WSL2 is up (raises the alert only);                          *)
(*     - never once MaxReboots in the sliding window or in this outage is spent (raises the alert, halts);  *)
(*     - deferred while an operator hold file is present, or while WSL2 is up and a Runner.Worker runs      *)
(*       (when WSL2 is down, Runner.Worker may be wedged waiting on dead WSL interop, so it does not        *)
(*       block WSL2 recovery or the reboot).                                                                *)
(*                                                                                                          *)
(* Step is the watch's record update; WslWatchTrace.tla binds the C# implementation's ticks to Step,        *)
(* Classify and WslUp.                                                                                      *)
EXTENDS Naturals

CONSTANTS Threshold, BackoffStep, BusyBackoff, MaxFaults, MaxReboots, BusyWaitLimit,
          WslDepths, TailDepths, RemoteFaults, BusyJobs, HoldFiles,
          GuardBusy, AlertOnBusy, RestartWsl, RestartTailscale,
          BlockDeadWslWorker, ResetWslOnTail, SkipRung1, RemoteReboot, Latch, OldClassify, AnyReply,
          Guests, HostOnly, SelfGate, RacyRestart, TailGrace

ASSUME Threshold \in Nat \ {0} /\ BackoffStep \in Nat \ {0} /\ BusyBackoff \in Nat \ {0}
ASSUME MaxFaults \in Nat /\ MaxReboots \in Nat /\ BusyWaitLimit \in Nat \ {0}
ASSUME Guests \in Nat /\ TailGrace \in Nat
ASSUME WslDepths \subseteq {1, 2, 3} /\ TailDepths \subseteq {1, 2, 3}
ASSUME \A c \in {RemoteFaults, BusyJobs, HoldFiles, GuardBusy, AlertOnBusy, RestartWsl, RestartTailscale,
                 BlockDeadWslWorker, ResetWslOnTail, SkipRung1, RemoteReboot, Latch, OldClassify, AnyReply, HostOnly,
                 SelfGate, RacyRestart} : c \in BOOLEAN

RebootRung == 2
Backoff(r) == BackoffStep * r
Min(a, b) == IF a < b THEN a ELSE b
Max(a, b) == IF a > b THEN a ELSE b

\* distro 1 is the host distro (interop on, it runs the play); 2..Guests+1 its guests (interop off)
Distros == 1..(Guests + 1)

\* the watch's WSL2 signal from each distro's probes (ok: a function of distros to BOOLEAN): every one answers.
\* HostOnly (reversed witness) looks at the host distro alone, so a guest that stops is never seen.
WslUp(ok) == IF HostOnly THEN ok[1] ELSE \A d \in DOMAIN ok : ok[d]

VARIABLES
    wdepth,     \* per distro: 0 while it answers its probes; else 1 (rung 1 clears), 2 (reboot clears), 3 (neither)
    tkind,      \* the Windows tailnet: "none", "local" or "remote" fault
    tdepth,     \* a local tailnet fault's depth (0 otherwise): 1 (rung 1 clears), 2 (reboot clears), 3 (neither)
    faults,     \* faults injected so far (bounds the model)
    worker,     \* a Runner.Worker process runs
    hold,       \* an operator hold file in hold.d
    obs,        \* what the watch observes of Windows Tailscale and the coordination server
    inflicted,  \* the local tailnet fault is one the watch's own rung-1 restart made (RacyRestart)
    w           \* [misses, rung, wait, busyWaits, reboots, outage, alerted, halted]

vars == <<wdepth, tkind, tdepth, faults, worker, hold, obs, inflicted, w>>

\* every distro answers (the truth); WslIn is what the watch makes of its probes
AllUp == \A d \in Distros : wdepth[d] = 0
WslIn == WslUp([d \in Distros |-> wdepth[d] = 0])
Down == (\E d \in Distros : wdepth[d] > 0) \/ tkind # "none"

Obs == [backend: {"running", "stopped", "login", "other", "none"}, self: BOOLEAN, peers: BOOLEAN,
        control: {"answers", "error", "silent"}]
Healthy == [backend |-> "running", self |-> TRUE, peers |-> TRUE, control |-> "answers"]
\* a control long-poll reconnect: the coordination server shows the node offline while peers still answer
Blip == [backend |-> "running", self |-> FALSE, peers |-> TRUE, control |-> "answers"]
Answers(o) == o.control = "answers" \/ (AnyReply /\ o.control = "error")

Classify(o) ==
    IF o.backend = "stopped" THEN "ok"
    ELSE IF o.backend = "login" THEN "remote"
    ELSE IF o.backend = "running" /\ o.peers THEN (IF o.self \/ ~SelfGate THEN "ok" ELSE "remote")
    ELSE IF o.backend = "running" /\ o.self /\ ~OldClassify THEN "remote"
    ELSE IF Answers(o) THEN "local"
    ELSE "remote"

LocalObs ==
    {[backend |-> "none", self |-> FALSE, peers |-> FALSE, control |-> "answers"]}
    \cup {[backend |-> "other", self |-> s, peers |-> FALSE, control |-> "answers"] : s \in BOOLEAN}
    \cup {[backend |-> "running", self |-> FALSE, peers |-> FALSE, control |-> "answers"]}
RemoteObs ==
    {o \in Obs : /\ o.backend # "stopped"
                 /\ o.backend = "none" => (~o.self /\ ~o.peers)
                 /\ o.backend # "running" => ~o.peers
                 /\ ~(o.backend = "running" /\ o.peers /\ (o.self \/ ~SelfGate))
                 /\ o \notin LocalObs}
ObsOf(k) == IF k = "none" THEN {Healthy, Blip} ELSE IF k = "local" THEN LocalObs ELSE RemoteObs

TailIn == Classify(obs)

Protected(wsl, wrk, hld) ==
    hld \/ ((wsl \/ BlockDeadWslWorker) /\ wrk)

Rung1Wsl(wsl, tail) == ~wsl \/ (ResetWslOnTail /\ tail # "ok")
Rung1Tail(tail) == tail # "ok"

Thr(wsl) == IF wsl THEN Threshold + TailGrace ELSE Threshold

Watch == [misses: 0..(Threshold + TailGrace), rung: 0..1, wait: 0..Max(Backoff(1), BusyBackoff),
          busyWaits: 0..BusyWaitLimit, reboots: 0..(MaxReboots + 1), outage: 0..(MaxFaults * (MaxReboots + 2)),
          alerted: BOOLEAN, halted: BOOLEAN]

TypeOK ==
    /\ wdepth \in [Distros -> {0} \cup WslDepths]
    /\ tkind \in {"none", "local", "remote"}
    /\ tdepth \in {0} \cup TailDepths
    /\ (tkind = "local") <=> (tdepth > 0)
    /\ faults \in 0..MaxFaults
    /\ worker \in BOOLEAN /\ hold \in BOOLEAN
    /\ obs \in ObsOf(tkind)
    /\ inflicted \in BOOLEAN /\ (inflicted => tkind = "local")
    /\ w \in Watch

Step(s, wsl, tail, wrk, hld) ==
    LET prot == Protected(wsl, wrk, hld) IN
    IF wsl /\ tail = "ok"
    THEN [s EXCEPT !.misses = 0, !.rung = 0, !.wait = 0, !.busyWaits = 0, !.outage = 0,
                   !.alerted = FALSE, !.halted = FALSE]
    ELSE IF s.halted
    THEN s
    ELSE IF s.misses < Thr(wsl)
    THEN [s EXCEPT !.misses = s.misses + 1]
    ELSE IF s.wait > 0
    THEN [s EXCEPT !.wait = s.wait - 1]
    ELSE IF s.rung = 0 /\ ~SkipRung1
    THEN [s EXCEPT !.rung = 1, !.wait = Backoff(1)]
    ELSE IF wsl /\ tail = "remote" /\ ~RemoteReboot
    THEN [s EXCEPT !.alerted = TRUE]
    ELSE IF s.reboots >= MaxReboots \/ (Latch /\ s.outage >= MaxReboots)
    THEN [s EXCEPT !.alerted = TRUE, !.halted = Latch]
    ELSE IF prot /\ GuardBusy
    THEN [s EXCEPT !.busyWaits = Min(s.busyWaits + 1, BusyWaitLimit), !.wait = BusyBackoff,
                   !.alerted = s.alerted \/ (AlertOnBusy /\ s.busyWaits + 1 >= BusyWaitLimit)]
    ELSE [s EXCEPT !.misses = 0, !.rung = 0, !.wait = 0, !.busyWaits = 0,
                   !.reboots = s.reboots + 1, !.outage = s.outage + 1]

WslClears(r, r1wsl, d) ==
    (r = 1 /\ r1wsl /\ wdepth[d] = 1 /\ RestartWsl) \/ (r = RebootRung /\ wdepth[d] <= 2)

TailClears(r, r1tail) ==
    tkind = "local" /\ ((r = 1 /\ r1tail /\ tdepth = 1 /\ RestartTailscale) \/ (r = RebootRung /\ tdepth <= 2))

Init ==
    /\ wdepth = [d \in Distros |-> 0] /\ tkind = "none" /\ tdepth = 0 /\ faults = 0
    /\ worker \in IF BusyJobs THEN BOOLEAN ELSE {FALSE}
    /\ hold \in IF HoldFiles THEN BOOLEAN ELSE {FALSE}
    /\ obs = Healthy
    /\ inflicted = FALSE
    /\ w = [misses |-> 0, rung |-> 0, wait |-> 0, busyWaits |-> 0, reboots |-> 0, outage |-> 0,
            alerted |-> FALSE, halted |-> FALSE]

\* ---- the environment (no fairness) ----
WslFault ==
    /\ faults < MaxFaults
    /\ \E d \in Distros, n \in WslDepths : wdepth[d] = 0 /\ wdepth' = [wdepth EXCEPT ![d] = n]
    /\ faults' = faults + 1
    /\ UNCHANGED <<tkind, tdepth, worker, hold, obs, w, inflicted>>

TailFault ==
    /\ tkind = "none" /\ faults < MaxFaults /\ faults' = faults + 1
    /\ \/ \E d \in TailDepths : tkind' = "local" /\ tdepth' = d
       \/ RemoteFaults /\ tkind' = "remote" /\ tdepth' = 0
    /\ obs' \in ObsOf(tkind')
    /\ UNCHANGED <<wdepth, worker, hold, w, inflicted>>

WslSelfHeal ==
    /\ \E d \in Distros : wdepth[d] > 0 /\ wdepth' = [wdepth EXCEPT ![d] = 0]
    /\ UNCHANGED <<tkind, tdepth, faults, worker, hold, obs, w, inflicted>>

TailSelfHeal ==
    /\ tkind # "none" /\ tkind' = "none" /\ tdepth' = 0 /\ obs' = Healthy /\ inflicted' = FALSE
    /\ UNCHANGED <<wdepth, faults, worker, hold, w>>

Observe ==
    /\ obs' \in ObsOf(tkind) /\ obs' # obs
    /\ UNCHANGED <<wdepth, tkind, tdepth, faults, worker, hold, w, inflicted>>

Worker ==
    /\ BusyJobs /\ worker' = ~worker
    /\ UNCHANGED <<wdepth, tkind, tdepth, faults, hold, obs, w, inflicted>>

Hold ==
    /\ HoldFiles /\ hold' = ~hold
    /\ UNCHANGED <<wdepth, tkind, tdepth, faults, worker, obs, w, inflicted>>

Age ==
    /\ w.reboots > 0 /\ w' = [w EXCEPT !.reboots = w.reboots - 1]
    /\ UNCHANGED <<wdepth, tkind, tdepth, faults, worker, hold, obs, inflicted>>

\* ---- the watch: one tick of the 1-minute task ----
Tick ==
    /\ UNCHANGED <<faults, hold>>
    /\ LET s == Step(w, WslIn, TailIn, worker, hold)
           r == IF s.reboots > w.reboots THEN RebootRung
                ELSE IF s.rung = w.rung + 1 THEN 1
                ELSE 0
           r1wsl == r = 1 /\ Rung1Wsl(WslIn, TailIn)
           r1tail == r = 1 /\ Rung1Tail(TailIn)
       IN /\ w' = s
          /\ wdepth' = [d \in Distros |-> IF r > 0 /\ wdepth[d] > 0 /\ WslClears(r, r1wsl, d) THEN 0 ELSE wdepth[d]]
          /\ worker' = IF r = RebootRung THEN FALSE ELSE worker
          /\ IF r > 0 /\ TailClears(r, r1tail)
             THEN tkind' = "none" /\ tdepth' = 0 /\ obs' = Healthy /\ inflicted' = FALSE
             \* a stop then an immediate start (RacyRestart): the start is refused while the stop is pending and
             \* tailscaled stays down, a local fault only a reboot clears
             ELSE IF RacyRestart /\ r1tail /\ tkind # "local"
             THEN tkind' = "local" /\ tdepth' = 2 /\ obs' \in LocalObs /\ inflicted' = TRUE
             ELSE UNCHANGED <<tkind, tdepth, obs, inflicted>>

Next == WslFault \/ TailFault \/ WslSelfHeal \/ TailSelfHeal \/ Observe \/ Worker \/ Hold \/ Age \/ Tick

Spec == Init /\ [][Next]_vars /\ WF_vars(Tick)

\* ---- safety ----
RebootsBounded == w.reboots <= MaxReboots

OutageRebootsBounded == w.outage <= MaxReboots

\* never reboots under an operator hold, or while WSL2 is healthy and a Runner.Worker runs
NoRebootWhileProtected == [][w'.reboots > w.reboots => ~(hold \/ (AllUp /\ worker))]_vars

\* rung 1 never shuts down or restarts a healthy WSL2 instance when only the tailnet missed
NoWslResetWhileWslHealthy == [][(w'.rung = 1 /\ w.rung = 0 /\ Rung1Wsl(WslIn, TailIn)) => ~AllUp]_vars

\* a remote tailnet or ISP outage with WSL2 healthy never reboots Windows
NoRebootForARemoteTailnet == [][w'.reboots > w.reboots => ~(AllUp /\ tkind = "remote")]_vars

\* the watch never reboots Windows for a tailnet fault it made itself (a botched rung-1 restart)
NoSelfInflictedReboot == [][w'.reboots > w.reboots => ~(AllUp /\ inflicted)]_vars

\* rung 1 never restarts Windows Tailscale while the tailnet is healthy (a Self.Online blip is not a fault)
NoTailRestartWhileTailHealthy == [][(w'.rung = 1 /\ w.rung = 0 /\ Rung1Tail(TailIn)) => tkind # "none"]_vars

NothingWhileHalted == [][w.halted => (w'.reboots <= w.reboots /\ w'.rung \in {0, w.rung})]_vars

LadderInOrder ==
    [][/\ w'.rung \in {0, w.rung, w.rung + 1}
       /\ (w'.reboots > w.reboots => w.rung = 1)]_vars

BackoffHonoured ==
    [][(w'.rung = w.rung + 1 \/ w'.reboots > w.reboots) => (Down /\ w.misses >= Threshold /\ w.wait = 0)]_vars

\* ---- liveness ----
RecoverOrAlert == [](Down ~> (~Down \/ w.alerted))

\* every distro, the guests too, comes back
WslRecovers == \A d \in Distros : [](wdepth[d] > 0 ~> wdepth[d] = 0)

TailRecovers == [](tkind = "local" ~> tkind = "none")
=============================================================================
