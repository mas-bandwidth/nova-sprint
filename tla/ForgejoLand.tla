---------------------------- MODULE ForgejoLand ----------------------------
(***************************************************************************)
(* The landing on a Forgejo stream (docs/LANDING.md "A stream on           *)
(* Forgejo"): git.LandPass through forgejo.Client (modules/edge/git        *)
(* land.go, modules/edge/forgejo forgejo.go), against Forgejo's own merge  *)
(* rules for a protected base (routers/api/v1/repo/pull.go                 *)
(* MergePullRequest, services/pull CheckPullBranchProtections).            *)
(*                                                                         *)
(* Several landers (streams, each landing one head) land onto one base.    *)
(* Forgejo has no merge queue. The base's tip is the count of merges onto  *)
(* it (base). Each lander's head (what CI checks and the PR's head) was    *)
(* built containing base tip on[l], is at version ver[l] (a push, or a     *)
(* rebuild, makes a new head) and carries the checks ci[l] of that head:   *)
(* none yet, pending, green or red.                                        *)
(*                                                                         *)
(* A pass of the landing (Pass) reads, in one step as the code does before *)
(* its merge call: a head that does not contain the base's tip is rebuilt  *)
(* on it (rung 2's group branch: a new head, no checks yet); else the      *)
(* head's checks: none, pending and red are the pass's outcome, and green  *)
(* gates the head (gated, at version gver). The merge (Merge) is a later   *)
(* step: other landers' merges, pushes and check results can come between *)
(* (the window between the landing's last read of the base and Forgejo's   *)
(* answer). Forgejo answers it in its own order: the base's required       *)
(* status checks on the head as it is now ("checks"), the head behind the  *)
(* base, block-on-outdated-branch ("behind", which the landing reads as    *)
(* base_moved and rebuilds), the head no longer the gated one,             *)
(* head_commit_id ("head"); else it merges ("ok"): the base moves on.      *)
(*                                                                         *)
(* NeverMergedRed: every merge was of a head whose checks were green.      *)
(* NeverMergedUngated: every merge was of the head the landing gated.      *)
(* NeverMergedOutdated (serial landing): every merge was of a head that    *)
(* contained the base tip it merged onto, so what CI passed is what lands. *)
(*                                                                         *)
(* Break names a reversed witness (ForgejoLand*.cfg, run by ci-tlc.sh):    *)
(* "nooutdated" (no block-on-outdated-branch) breaks NeverMergedOutdated;  *)
(* "nohead" (no head_commit_id) breaks NeverMergedUngated; "laxnocheck"    *)
(* (a landing that gates a pending head, and no required checks) breaks    *)
(* NeverMergedRed. "lax" alone (the same landing bug, the checks required) *)
(* must pass: Forgejo's protection holds the gate by itself.               *)
(* ForgejoLandNever*.cfg are reach checks. ForgejoLandTrace.tla binds the  *)
(* code (modules/edge/git/forgejo_trace_test.go).                          *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Landers,  \* the streams landing onto the base, one head each
  MaxVer,   \* the most versions a head reaches (pushes and rebuilds)
  Break     \* "none", or the reversed witness (above)

N      == Cardinality(Landers)
CIs    == {"none", "pending", "green", "red"}
Saids  == {"none", "pushed", "ci", "rebuilt", "absent", "pending", "red", "gated", "ok", "checks", "behind", "head"}
Merges == [l : Landers, on : 0..N, at : 0..N, ver : 1..MaxVer, gver : 0..MaxVer, ci : CIs]

VARIABLES
  base,    \* merges onto the base so far: its tip
  on,      \* on[l]: the base tip lander l's head contains
  ver,     \* ver[l]: the version of l's head
  ci,      \* ci[l]: the checks of l's head as they are now
  gated,   \* gated[l]: l's landing gated its head and has not had Forgejo's answer
  gver,    \* gver[l]: the version l's landing gated (0: none yet)
  done,    \* done[l]: l merged
  merged,  \* every merge, as it was made
  said     \* the last step's answer

vars == <<base, on, ver, ci, gated, gver, done, merged, said>>

TypeOK ==
  /\ base \in 0..N
  /\ on \in [Landers -> 0..N]
  /\ ver \in [Landers -> 1..MaxVer]
  /\ ci \in [Landers -> CIs]
  /\ gated \in [Landers -> BOOLEAN]
  /\ gver \in [Landers -> 0..MaxVer]
  /\ done \in [Landers -> BOOLEAN]
  /\ merged \subseteq Merges
  /\ said \in Saids

Init ==
  /\ base = 0
  /\ on = [l \in Landers |-> 0]
  /\ ver = [l \in Landers |-> 1]
  /\ ci = [l \in Landers |-> "none"]
  /\ gated = [l \in Landers |-> FALSE]
  /\ gver = [l \in Landers |-> 0]
  /\ done = [l \in Landers |-> FALSE]
  /\ merged = {}
  /\ said = "none"

\* The head's branch is pushed again (a new head on the same base), at any
\* time, also while its landing waits for Forgejo's answer.
Push(l) ==
  /\ ~done[l]
  /\ ver[l] < MaxVer
  /\ ver' = [ver EXCEPT ![l] = @ + 1]
  /\ ci' = [ci EXCEPT ![l] = "none"]
  /\ said' = "pushed"
  /\ UNCHANGED <<base, on, gated, gver, done, merged>>

\* Forgejo Actions posts a status of l's head: pending, then green or red.
CI(l, r) ==
  /\ ~done[l]
  /\ ci[l] \in {"none", "pending"}
  /\ r \in {"pending", "green", "red"}
  /\ r # ci[l]
  /\ ci' = [ci EXCEPT ![l] = r]
  /\ said' = "ci"
  /\ UNCHANGED <<base, on, ver, gated, gver, done, merged>>

\* The landing gates a head whose checks are green ("lax": pending too, a
\* landing that reads no verdict as one).
Gates(l) == ci[l] = "green" \/ (Break \in {"lax", "laxnocheck"} /\ ci[l] = "pending")

\* One pass of the landing, up to its merge call.
Pass(l) ==
  /\ ~done[l]
  /\ ~gated[l]
  /\ IF on[l] # base
       THEN /\ ver[l] < MaxVer
            /\ on' = [on EXCEPT ![l] = base]
            /\ ver' = [ver EXCEPT ![l] = @ + 1]
            /\ ci' = [ci EXCEPT ![l] = "none"]
            /\ said' = "rebuilt"
            /\ UNCHANGED <<gated, gver>>
       ELSE /\ UNCHANGED <<on, ver, ci>>
            /\ IF Gates(l)
                 THEN /\ gated' = [gated EXCEPT ![l] = TRUE]
                      /\ gver' = [gver EXCEPT ![l] = ver[l]]
                      /\ said' = "gated"
                 ELSE /\ said' = CASE ci[l] = "none"    -> "absent"
                                  [] ci[l] = "pending" -> "pending"
                                  [] OTHER             -> "red"
                      /\ UNCHANGED <<gated, gver>>
  /\ UNCHANGED <<base, done, merged>>

\* Forgejo's answer to the merge of l's gated head, in Forgejo's order.
ChecksRefuse(l) == Break # "laxnocheck" /\ ci[l] # "green"
Behind(l)       == Break # "nooutdated" /\ on[l] # base
HeadMoved(l)    == Break # "nohead" /\ ver[l] # gver[l]

Merge(l) ==
  /\ gated[l]
  /\ gated' = [gated EXCEPT ![l] = FALSE]
  /\ CASE ChecksRefuse(l) -> said' = "checks" /\ UNCHANGED <<base, done, merged>>
       [] Behind(l)       -> said' = "behind" /\ UNCHANGED <<base, done, merged>>
       [] HeadMoved(l)    -> said' = "head" /\ UNCHANGED <<base, done, merged>>
       [] OTHER           -> /\ said' = "ok"
                             /\ base' = base + 1
                             /\ done' = [done EXCEPT ![l] = TRUE]
                             /\ merged' = merged \cup {[l |-> l, on |-> on[l], at |-> base, ver |-> ver[l], gver |-> gver[l], ci |-> ci[l]]}
  /\ UNCHANGED <<on, ver, ci, gver>>

Next ==
  \E l \in Landers :
    \/ Push(l) \/ Pass(l) \/ Merge(l)
    \/ \E r \in {"pending", "green", "red"} : CI(l, r)

Spec == Init /\ [][Next]_vars

NeverMergedRed      == \A m \in merged : m.ci = "green"
NeverMergedUngated  == \A m \in merged : m.ver = m.gver
NeverMergedOutdated == \A m \in merged : m.on = m.at

\* Reach checks: each must be violated.
NeverMerged          == said # "ok"
NeverBehind          == said # "behind"
NeverRefusedHead     == said # "head"
NeverRefusedChecks   == said # "checks"
NeverTwoGated        == Cardinality({l \in Landers : gated[l]}) < 2
NeverAllMerged       == \E l \in Landers : ~done[l]
=============================================================================
