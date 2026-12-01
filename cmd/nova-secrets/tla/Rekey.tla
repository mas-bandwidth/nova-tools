------------------------------- MODULE Rekey -------------------------------
\* nova-secrets rekey: every seat file re-sealed from the old keys to new post-quantum ones, write-ahead
\* (main.go, rekey). A file on disk is
\*   "old"    sealed to the seat's old key and the old recovery key (--key opens it)
\*   "new"    sealed to the seat's new key and the new recovery key, and the new recovery key opens it
\*   "bad"    a file no key held opens (a seal that went wrong, put in the file's place)
\*   "mixed"  sealed to a classic key beside a post-quantum one, which a quantum attacker opens
\* A copy beside a file (.<file>.rekey.yaml) is "none", or what seal wrote: "good", "bad" or "mixed".
\* verified is the copies (and kept files) this run opened with --verify-key; a stop loses it, and loses the run's
\* copies too (the next run seals each again before it is verified). rules is .sops.yaml with recovery.pub, pins the
\* control node's pins. A stop is a crash, a kill or a refusal, after which a person runs the same rekey again;
\* MaxStops bounds them so the run can be shown to end.
\*
\* Actions and the code: Seal = seal and writeFile of the copy; Verify = openFile with --verify-key and maps.Equal;
\* Keep = a file sealedTo its new keys, opened with --verify-key; Replace = t.rename; Rules = .sops.yaml,
\* recovery.pub and the commit; Pins = the pin writes.
\*
\* Broken = "none" is the design. Reversed witnesses:
\*   "noverify"   a copy replaces its file unopened (AlwaysOpens)
\*   "mixed"      seal does not refuse a classic key beside a post-quantum one (NeverMixed)
\*   "inplace"    seal writes over the file itself, no copy (AlwaysOpens)
\*   "rulesfirst" .sops.yaml names the new keys before every file is replaced (RulesFollowFiles)
\*   "pinsfirst"  the pins name the new keys before the rules do (PinsFollowRules)
\*   "nokeep"     a run after a stop does not keep a file re-sealed already, and never finishes (Ends)
EXTENDS Naturals

CONSTANTS Files, MaxStops, Broken

VARIABLES disk, copy, verified, rules, pins, pc, stops

vars == <<disk, copy, verified, rules, pins, pc, stops>>

Outcomes == {"good", "bad"} \cup (IF Broken = "mixed" THEN {"mixed"} ELSE {})

TypeOK ==
  /\ disk \in [Files -> {"old", "new", "bad", "mixed"}]
  /\ copy \in [Files -> {"none", "good", "bad", "mixed"}]
  /\ verified \subseteq Files
  /\ rules \in {"old", "new"} /\ pins \in {"old", "new"}
  /\ pc \in {"stage", "replace", "rules", "pins", "done", "refused"}
  /\ stops \in 0..MaxStops

Init ==
  /\ disk = [f \in Files |-> "old"]
  /\ copy = [f \in Files |-> "none"]
  /\ verified = {}
  /\ rules = "old" /\ pins = "old"
  /\ pc = "stage"
  /\ stops = 0

Seal(f) ==
  /\ pc = "stage" /\ f \notin verified /\ disk[f] = "old" /\ copy[f] = "none"
  /\ \E o \in Outcomes :
       IF Broken = "inplace"
       THEN /\ disk' = [disk EXCEPT ![f] = IF o = "good" THEN "new" ELSE o]
            /\ verified' = verified \cup {f}
            /\ UNCHANGED copy
       ELSE /\ copy' = [copy EXCEPT ![f] = o]
            /\ UNCHANGED <<disk, verified>>
  /\ UNCHANGED <<rules, pins, pc, stops>>

\* A copy that does not open to the file's values refuses the run, and its copies are removed.
Verify(f) ==
  /\ pc = "stage" /\ copy[f] # "none" /\ f \notin verified
  /\ IF copy[f] = "bad" /\ Broken # "noverify"
     THEN pc' = "refused" /\ copy' = [g \in Files |-> "none"] /\ UNCHANGED verified
     ELSE verified' = verified \cup {f} /\ UNCHANGED <<pc, copy>>    \* a mixed copy opens: only seal can refuse it
  /\ UNCHANGED <<disk, rules, pins, stops>>

Keep(f) ==
  /\ Broken # "nokeep"
  /\ pc = "stage" /\ disk[f] = "new" /\ f \notin verified
  /\ verified' = verified \cup {f}
  /\ UNCHANGED <<disk, copy, rules, pins, pc, stops>>

StartReplace ==
  /\ pc = "stage" /\ verified = Files
  /\ pc' = "replace"
  /\ UNCHANGED <<disk, copy, verified, rules, pins, stops>>

Replace(f) ==
  /\ pc = "replace" /\ copy[f] # "none"
  /\ disk' = [disk EXCEPT ![f] = IF copy[f] = "good" THEN "new" ELSE copy[f]]
  /\ copy' = [copy EXCEPT ![f] = "none"]
  /\ UNCHANGED <<verified, rules, pins, pc, stops>>

Rules ==
  /\ IF Broken = "rulesfirst" THEN pc \in {"stage", "replace"} ELSE pc = "replace" /\ \A f \in Files : copy[f] = "none"
  /\ rules' = "new" /\ pc' = IF pc = "replace" THEN "pins" ELSE pc
  /\ UNCHANGED <<disk, copy, verified, pins, stops>>

Pins ==
  /\ IF Broken = "pinsfirst" THEN pc \in {"stage", "pins"} ELSE pc = "pins"
  /\ pins' = "new" /\ pc' = IF pc = "pins" THEN "done" ELSE pc
  /\ UNCHANGED <<disk, copy, verified, rules, stops>>

\* A stop anywhere before the end, or a refusal, then the same rekey run again.
Stop ==
  /\ pc \notin {"done"} /\ stops < MaxStops
  /\ pc' = "stage" /\ verified' = {} /\ copy' = [f \in Files |-> "none"] /\ stops' = stops + 1
  /\ UNCHANGED <<disk, rules, pins>>

Progress == \/ \E f \in Files : Seal(f) \/ Verify(f) \/ Keep(f) \/ Replace(f)
            \/ StartReplace \/ Rules \/ Pins

Next == Progress \/ Stop

Spec == Init /\ [][Next]_vars /\ WF_vars(Progress)

\* Every file opens, at every step, with the old recovery key or the new one (a mixed file opens too: NeverMixed).
AlwaysOpens == \A f \in Files : disk[f] # "bad"
NeverMixed == \A f \in Files : disk[f] # "mixed"
RulesFollowFiles == rules = "new" => \A f \in Files : disk[f] = "new"
PinsFollowRules == pins = "new" => rules = "new"
DoneIsPostQuantum == pc = "done" => (\A f \in Files : disk[f] = "new") /\ rules = "new" /\ pins = "new"

\* A run ends: done, or refused with nothing replaced.
Ends == <>(pc \in {"done", "refused"})
=============================================================================
