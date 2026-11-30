------------------------------ MODULE MergeNag ------------------------------
(***************************************************************************)
(* The merge-queue nag (layer 3, modules/steps/nag.go; Glenn 2026-11-15:  *)
(* "You should be getting pested every 1s when cards are in the merge     *)
(* queue longer than 5 minutes"). Each card is not merging, merging       *)
(* young (up to timeouts merging_nag) or merging old (past it). Each tick *)
(* (one a second: merging_nag_every rides it) plans the nag: one line for *)
(* the whole queue to the coordinator while any card is old and the       *)
(* coordinator is hooked on the bus, none otherwise. pushed is the lines  *)
(* the last tick planned.                                                  *)
(*                                                                         *)
(* A coordinator whose hook nova-bus who shows as nexus/<name> (nexus) is  *)
(* a Nexus AI: Nexus never starts a turn on a MERGING line, so it is sent  *)
(* none (Glenn 2026-11-30: the run sends Nexus only what it acts on).      *)
(* nexus is the hook layer 6 last saw (Inputs.Nexus): it holds across a  *)
(* failed who read and a moment off the bus; that keeping is the run's    *)
(* and is held by modules/run/nexus_nag_test.go, not by this model.       *)
(*                                                                         *)
(* Bound to the code by modules/steps/nagtrace_test.go                     *)
(* (TestMergeNagTraceWalk: mergingNag on a View the walk moves, its clock *)
(* an argument), checked by tla/check-trace.sh MergeNag.                   *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANT Cards

VARIABLES
  st,      \* each card: "none" (not merging), "young" or "old" (merging past the threshold)
  coord,   \* a coordinator is hooked and on the bus
  nexus,   \* the coordinator's hook shows as nexus/<name> (a Nexus AI)
  pushed,  \* the nag lines the last tick planned
  ticked   \* the last step was a tick

vars == <<st, coord, nexus, pushed, ticked>>

Old == {c \in Cards : st[c] = "old"}
Past == coord /\ ~nexus /\ Old # {}

Init ==
  /\ st = [c \in Cards |-> "none"]
  /\ coord \in BOOLEAN
  /\ nexus \in BOOLEAN
  /\ pushed = 0
  /\ ticked = FALSE

\* A card enters merging (its producer passed its reads).
Enter(c) ==
  /\ st[c] = "none"
  /\ st' = [st EXCEPT ![c] = "young"]
  /\ ticked' = FALSE
  /\ UNCHANGED <<coord, nexus, pushed>>

\* Time passes: some young cards pass the threshold together.
Ages(S) ==
  /\ S # {}
  /\ \A c \in S : st[c] = "young"
  /\ st' = [c \in Cards |-> IF c \in S THEN "old" ELSE st[c]]
  /\ ticked' = FALSE
  /\ UNCHANGED <<coord, nexus, pushed>>

\* A card leaves merging: landed, sent to fix, or withdrawn.
Leave(c) ==
  /\ st[c] # "none"
  /\ st' = [st EXCEPT ![c] = "none"]
  /\ ticked' = FALSE
  /\ UNCHANGED <<coord, nexus, pushed>>

\* The coordinator hooks on or drops off the bus.
Hook ==
  /\ coord' = ~coord
  /\ ticked' = FALSE
  /\ UNCHANGED <<st, nexus, pushed>>

\* The coordinator's hook moves between its own name and nexus/<name>
\* (its seat is the same row either way).
Rehook ==
  /\ nexus' = ~nexus
  /\ ticked' = FALSE
  /\ UNCHANGED <<st, coord, pushed>>

\* The tick plans the nag: one line for the whole queue while any card is
\* past the threshold and the coordinator is there to read it (on the bus,
\* and not a Nexus AI).
Tick ==
  /\ pushed' = IF Past THEN 1 ELSE 0
  /\ ticked' = TRUE
  /\ UNCHANGED <<st, coord, nexus>>

Next ==
  \/ \E c \in Cards : Enter(c) \/ Leave(c)
  \/ \E S \in SUBSET Cards : Ages(S)
  \/ Hook
  \/ Rehook
  \/ Tick

Spec == Init /\ [][Next]_vars /\ WF_vars(Tick)

-----------------------------------------------------------------------------
TypeOK ==
  /\ st \in [Cards -> {"none", "young", "old"}]
  /\ coord \in BOOLEAN
  /\ nexus \in BOOLEAN
  /\ pushed \in Nat
  /\ ticked \in BOOLEAN

\* One line for the whole queue, never one per card.
OneLinePerTick == pushed <= 1

\* Past the threshold, every tick pushes the coordinator.
PushedWhilePast == ticked /\ Past => pushed = 1

\* The nag stops the tick the queue clears.
StopsWhenClear == ticked /\ Old = {} => pushed = 0

\* Nothing is queued on the bus for a coordinator who is not on it.
NoneOffBus == ticked /\ ~coord => pushed = 0

\* Nothing is sent to a coordinator hooked as nexus/<name>.
NoneToNexus == ticked /\ nexus => pushed = 0

\* Past the threshold, the coordinator is pushed until the queue clears
\* (or the coordinator leaves the bus, or hooks as nexus/<name>).
PushedUntilClear == Past ~> (~Past \/ (ticked /\ pushed = 1))

\* Reachability: expected VIOLATED.
NeverNags == pushed = 0

\* Reachability: expected VIOLATED (a nag due to a Nexus AI is skipped).
NeverSkipsNexus == ~(ticked /\ coord /\ nexus /\ Old # {} /\ pushed = 0)
=============================================================================
