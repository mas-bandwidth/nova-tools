------------------------------ MODULE JobCgroup ------------------------------
(***************************************************************************)
(* The forgejo-runner role's job shim (roles/forgejo-runner/files/         *)
(* forgejo-job-shim.py): each step of a job, as it starts, moves itself    *)
(* into its job's own cgroup under the runner's delegated cgroup, with the *)
(* job's memory limit. Shims of different jobs run at once.                *)
(*                                                                         *)
(* A shim first sweeps: it removes the cgroup of any other job that holds  *)
(* no process (rmdir, which the kernel refuses for a cgroup with one), one *)
(* at a time, interleaved with every other shim. Then it tries up to Tries *)
(* times: make its job's cgroup (mkdir -p: a cgroup made afresh has no     *)
(* limit), write the limit, move itself in. A write into a cgroup another  *)
(* shim's sweep removed fails, and the shim tries again; after Tries it    *)
(* runs its step in the runner's cgroup (fallback). A job's steps run one  *)
(* after another: a step's process leaves its job's cgroup when it ends.   *)
(*                                                                         *)
(* LimitEachTry: the limit is written in every try, after the mkdir. FALSE *)
(* is a shim that writes it once, before trying: a sweep between that      *)
(* write and the move leaves the move to a cgroup made again, unlimited.   *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS Jobs, Steps, Tries, LimitEachTry

VARIABLES dir,    \* dir[j]: job j's cgroup exists
          lim,    \* lim[j]: its memory.max is written (lost with the cgroup)
          inside, \* inside[j]: a step of job j runs in its cgroup
          pc,     \* "sweep", "mkdir", "max", "enter", "in", "next", "fallback", "done"
          tries,  \* the tries the step's shim has made
          step    \* the job's steps started

vars == <<dir, lim, inside, pc, tries, step>>

TypeOK == /\ dir \in [Jobs -> BOOLEAN]
          /\ lim \in [Jobs -> BOOLEAN]
          /\ inside \in [Jobs -> BOOLEAN]
          /\ pc \in [Jobs -> {"sweep", "limit", "mkdir", "max", "enter", "in", "fallback", "done"}]
          /\ tries \in [Jobs -> 0..Tries]
          /\ step \in [Jobs -> 1..Steps]

Init == /\ dir = [j \in Jobs |-> FALSE]
        /\ lim = [j \in Jobs |-> FALSE]
        /\ inside = [j \in Jobs |-> FALSE]
        /\ pc = [j \in Jobs |-> "sweep"]
        /\ tries = [j \in Jobs |-> 0]
        /\ step = [j \in Jobs |-> 1]

\* k's sweep removes j's cgroup, which holds no process (rmdir refuses one that does)
Sweep(k, j) == /\ pc[k] = "sweep" /\ j # k /\ dir[j] /\ ~inside[j]
               /\ dir' = [dir EXCEPT ![j] = FALSE] /\ lim' = [lim EXCEPT ![j] = FALSE]
               /\ UNCHANGED <<inside, pc, tries, step>>

SweepDone(k) == /\ pc[k] = "sweep"
                /\ pc' = [pc EXCEPT ![k] = IF LimitEachTry THEN "mkdir" ELSE "limit"]
                /\ UNCHANGED <<dir, lim, inside, tries, step>>

\* the witness: the limit written once, before the tries (into a cgroup made for it)
LimitOnce(k) == /\ pc[k] = "limit"
                /\ dir' = [dir EXCEPT ![k] = TRUE] /\ lim' = [lim EXCEPT ![k] = TRUE]
                /\ pc' = [pc EXCEPT ![k] = "mkdir"]
                /\ UNCHANGED <<inside, tries, step>>

\* a failed write: try again, or after Tries run in the runner's cgroup
Retry(k) == /\ tries' = [tries EXCEPT ![k] = @ + 1]
            /\ pc' = [pc EXCEPT ![k] = IF tries[k] + 1 < Tries THEN "mkdir" ELSE "fallback"]

Mkdir(k) == /\ pc[k] = "mkdir"
            /\ dir' = [dir EXCEPT ![k] = TRUE]
            /\ lim' = IF dir[k] THEN lim ELSE [lim EXCEPT ![k] = FALSE]
            /\ pc' = [pc EXCEPT ![k] = IF LimitEachTry THEN "max" ELSE "enter"]
            /\ UNCHANGED <<inside, tries, step>>

Max(k) == /\ pc[k] = "max"
          /\ IF dir[k]
               THEN /\ lim' = [lim EXCEPT ![k] = TRUE] /\ pc' = [pc EXCEPT ![k] = "enter"]
                    /\ UNCHANGED tries
               ELSE /\ Retry(k) /\ UNCHANGED lim
          /\ UNCHANGED <<dir, inside, step>>

Enter(k) == /\ pc[k] = "enter"
            /\ IF dir[k]
                 THEN /\ inside' = [inside EXCEPT ![k] = TRUE] /\ pc' = [pc EXCEPT ![k] = "in"]
                      /\ UNCHANGED tries
                 ELSE /\ Retry(k) /\ UNCHANGED inside
            /\ UNCHANGED <<dir, lim, step>>

\* the step ends (its process leaves the cgroup); the job's next step starts its own shim
StepEnds(k) == /\ pc[k] \in {"in", "fallback"}
               /\ inside' = [inside EXCEPT ![k] = FALSE]
               /\ IF step[k] < Steps
                    THEN /\ step' = [step EXCEPT ![k] = @ + 1]
                         /\ pc' = [pc EXCEPT ![k] = "sweep"] /\ tries' = [tries EXCEPT ![k] = 0]
                    ELSE /\ pc' = [pc EXCEPT ![k] = "done"] /\ UNCHANGED <<step, tries>>
               /\ UNCHANGED <<dir, lim>>

Next == \E k \in Jobs : \/ SweepDone(k) \/ LimitOnce(k) \/ Mkdir(k) \/ Max(k) \/ Enter(k) \/ StepEnds(k)
                        \/ \E j \in Jobs : Sweep(k, j)

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

\* a step in its job's cgroup is under the job's limit
InsideIsLimited == \A j \in Jobs : inside[j] => dir[j] /\ lim[j]

\* every step of every job ends: in its cgroup or, after Tries failed writes, in the runner's
Terminates == <>(\A j \in Jobs : pc[j] = "done")
==============================================================================
