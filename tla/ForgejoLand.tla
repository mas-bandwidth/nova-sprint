---------------------------- MODULE ForgejoLand ----------------------------
(***************************************************************************)
(* The landing on a Forgejo stream (docs/LANDING.md "A stream on           *)
(* Forgejo"): git.LandPass through forgejo.Client.MergeOnto (modules/edge  *)
(* git land.go, modules/edge/forgejo forgejo.go), against Forgejo's own    *)
(* merge rules for a protected base (routers/api/v1/repo/pull.go           *)
(* MergePullRequest, services/pull CheckPullBranchProtections,             *)
(* models/issues MergeBlockedByOutdatedBranch).                            *)
(*                                                                         *)
(* Several landers (streams in this process, each landing one head) land   *)
(* onto one base, and others outside this process may merge onto it too    *)
(* (Outside, at most MaxOutside times). Forgejo has no merge queue. The    *)
(* base's tip is the count of merges onto it (base). Each lander's head    *)
(* contains base tip on[l], is at version ver[l] (a push, or a rebuild,    *)
(* makes a new head) and has the checks ci[l]: none yet, pending, green or *)
(* red. rung2[l]: its pull is the group branch's (opened at its first      *)
(* rebuild).                                                               *)
(*                                                                         *)
(* Forgejo's outdated check reads a behind-count it stores per pull        *)
(* (stale[l]): computed when the pull is opened, and again only when its   *)
(* background task rechecks it (Recheck), never at the merge. So it can be *)
(* stale either way: a base that moved is not yet behind, a head rebuilt   *)
(* on the new tip still is.                                                *)
(*                                                                         *)
(* A pass (Pass) reads in one step, as the code does before its merge: a   *)
(* head that does not contain the base tip is rebuilt on it; else the      *)
(* head's checks: none, pending and red are the pass's outcome, and green  *)
(* gates the head (gated, at version gver). Lock(l) is MergeOnto taking    *)
(* the base's lock in this process (one lander at a time) and reading the  *)
(* base live: a tip that is not the gated one is "moved" (ErrBehind before *)
(* any merge call). Commit(l) is Forgejo's answer to the merge call, in    *)
(* its order: required checks on the head as it is now ("checks"), the     *)
(* stored behind-count ("behind"), head_commit_id ("head"); else it merges *)
(* onto the base as it is then, and MergeOnto checks the merge's first     *)
(* parent is the gated tip: when it is not ("incident") the merge is       *)
(* landed and reported. Between Lock and Commit only pushes, check         *)
(* results, rechecks and outside merges come (the lock holds this          *)
(* process's other landers back).                                          *)
(*                                                                         *)
(* Hand: the landers landed by hand (nova-sprint land, a judgement         *)
(* answered land), each in a process of its own: not serial with the run's *)
(* landers or each other. A hand landing refuses a head that does not      *)
(* contain the base tip ("handrefused"), and merges through the same live  *)
(* read and first-parent check, so a race with the run's merges is a       *)
(* reported incident.                                                      *)
(*                                                                         *)
(* NeverMergedRed: every merge was of a head whose checks were green.      *)
(* NeverMergedUngated: every merge was of the head the landing gated.      *)
(* NeverMergedOutdated (serial landing): with no outside merges and no     *)
(* hand landings, every merge was of a head that contained the tip it      *)
(* merged onto.                                                            *)
(* NeverUnreported: a merge onto any other tip is reported.                *)
(*                                                                         *)
(* Break names a reversed witness (ForgejoLand*.cfg, run by ci-tlc.sh):    *)
(* "nolock" (the code before this fix: no lock and no live read, Forgejo's *)
(* stored count the only outdated check) breaks NeverMergedOutdated;       *)
(* "noverify" (no first-parent check) breaks NeverUnreported; "nohead" (no *)
(* head_commit_id) breaks NeverMergedUngated; "laxnocheck" (a landing that *)
(* gates a pending head, and no required checks) breaks NeverMergedRed;    *)
(* "handplain" (the hand landing before this fix: plain Merge, no tip      *)
(* check, no live read, no parent check) breaks NeverUnreported.           *)
(* "lax" alone (the same landing bug, the checks required) must pass.      *)
(* ForgejoLandNever*.cfg are reach checks. ForgejoLandTrace.tla binds the  *)
(* code (modules/edge/git/forgejo_trace_test.go).                          *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Landers,     \* the streams of this process landing onto the base, one head each
  MaxVer,      \* the most versions a head reaches (pushes and rebuilds)
  MaxOutside,  \* the most merges onto the base from outside this process
  Hand,        \* the landers landed by hand, each from a process of its own
  Break        \* "none", or the reversed witness (above)

N      == Cardinality(Landers) + MaxOutside
CIs    == {"none", "pending", "green", "red"}
Saids  == {"none", "pushed", "ci", "rechecked", "outside", "rebuilt", "handrefused", "absent", "pending", "red", "gated",
           "moved", "locked", "ok", "incident", "checks", "behind", "head"}
Merges == [l : Landers, on : 0..N, at : 0..N, ver : 1..MaxVer, gver : 0..MaxVer, ci : CIs, reported : BOOLEAN]

VARIABLES
  base,     \* merges onto the base so far: its tip
  outside,  \* merges from outside this process so far
  on,       \* on[l]: the base tip lander l's head contains
  ver,      \* ver[l]: the version of l's head
  ci,       \* ci[l]: the checks of l's head as they are now
  rung2,    \* rung2[l]: l's pull is its group branch's
  stale,    \* stale[l]: Forgejo's stored behind-count of l's pull is > 0
  gated,    \* gated[l]: l's landing gated its head and has not had Forgejo's answer
  gver,     \* gver[l]: the version l's landing gated (0: none yet)
  locked,   \* locked[l]: l holds the base's lock, its live read passed
  done,     \* done[l]: l merged
  merged,   \* every merge of a lander, as it was made
  said      \* the last step's answer

vars == <<base, outside, on, ver, ci, rung2, stale, gated, gver, locked, done, merged, said>>

TypeOK ==
  /\ base \in 0..N
  /\ outside \in 0..MaxOutside
  /\ on \in [Landers -> 0..N]
  /\ ver \in [Landers -> 1..MaxVer]
  /\ ci \in [Landers -> CIs]
  /\ rung2 \in [Landers -> BOOLEAN]
  /\ stale \in [Landers -> BOOLEAN]
  /\ gated \in [Landers -> BOOLEAN]
  /\ gver \in [Landers -> 0..MaxVer]
  /\ locked \in [Landers -> BOOLEAN]
  /\ done \in [Landers -> BOOLEAN]
  /\ merged \subseteq Merges
  /\ said \in Saids

Init ==
  /\ base = 0
  /\ outside = 0
  /\ on = [l \in Landers |-> 0]
  /\ ver = [l \in Landers |-> 1]
  /\ ci = [l \in Landers |-> "none"]
  /\ rung2 = [l \in Landers |-> FALSE]
  /\ stale = [l \in Landers |-> FALSE]
  /\ gated = [l \in Landers |-> FALSE]
  /\ gver = [l \in Landers |-> 0]
  /\ locked = [l \in Landers |-> FALSE]
  /\ done = [l \in Landers |-> FALSE]
  /\ merged = {}
  /\ said = "none"

Rest == <<base, outside, on, ver, ci, rung2, stale, gated, gver, locked, done, merged>>

\* The head's branch is pushed again (a new head on the same base), at any
\* time, also while its landing waits for Forgejo's answer.
Push(l) ==
  /\ ~done[l]
  /\ ver[l] < MaxVer
  /\ ver' = [ver EXCEPT ![l] = @ + 1]
  /\ ci' = [ci EXCEPT ![l] = "none"]
  /\ said' = "pushed"
  /\ UNCHANGED <<base, outside, on, rung2, stale, gated, gver, locked, done, merged>>

\* Forgejo Actions posts a status of l's head: pending, then green or red.
CI(l, r) ==
  /\ ~done[l]
  /\ ci[l] \in {"none", "pending"}
  /\ r \in {"pending", "green", "red"}
  /\ r # ci[l]
  /\ ci' = [ci EXCEPT ![l] = r]
  /\ said' = "ci"
  /\ UNCHANGED <<base, outside, on, ver, rung2, stale, gated, gver, locked, done, merged>>

\* Forgejo's background task recomputes l's pull's behind-count.
Recheck(l) ==
  /\ ~done[l]
  /\ stale' = [stale EXCEPT ![l] = on[l] # base]
  /\ said' = "rechecked"
  /\ UNCHANGED <<base, outside, on, ver, ci, rung2, gated, gver, locked, done, merged>>

\* A merge onto the base from outside this process.
Outside ==
  /\ outside < MaxOutside
  /\ outside' = outside + 1
  /\ base' = base + 1
  /\ said' = "outside"
  /\ UNCHANGED <<on, ver, ci, rung2, stale, gated, gver, locked, done, merged>>

\* The landing gates a head whose checks are green ("lax": pending too).
Gates(l) == ci[l] = "green" \/ (Break \in {"lax", "laxnocheck"} /\ ci[l] = "pending")

\* One pass of the landing, up to MergeOnto. A rebuild's pull is the group
\* branch's: opened at the first rebuild (its count computed then: not
\* behind), the same pull after (its count as it was).
\* A hand landing that does not contain the base tip is refused (merge the
\* base in first); it never rebuilds. The plain hand landing of before
\* ("handplain") checked nothing of the kind.
HandPlain(l) == Break = "handplain" /\ l \in Hand

Pass(l) ==
  /\ ~done[l]
  /\ ~gated[l]
  /\ IF l \in Hand /\ on[l] # base /\ ~HandPlain(l)
       THEN /\ said' = "handrefused"
            /\ UNCHANGED <<on, ver, ci, rung2, stale, gated, gver>>
     ELSE IF on[l] # base /\ l \notin Hand
       THEN /\ ver[l] < MaxVer
            /\ on' = [on EXCEPT ![l] = base]
            /\ ver' = [ver EXCEPT ![l] = @ + 1]
            /\ ci' = [ci EXCEPT ![l] = "none"]
            /\ rung2' = [rung2 EXCEPT ![l] = TRUE]
            /\ stale' = [stale EXCEPT ![l] = IF rung2[l] THEN @ ELSE FALSE]
            /\ said' = "rebuilt"
            /\ UNCHANGED <<gated, gver>>
       ELSE /\ UNCHANGED <<on, ver, ci, rung2, stale>>
            /\ IF Gates(l)
                 THEN /\ gated' = [gated EXCEPT ![l] = TRUE]
                      /\ gver' = [gver EXCEPT ![l] = ver[l]]
                      /\ said' = "gated"
                 ELSE /\ said' = CASE ci[l] = "none"    -> "absent"
                                  [] ci[l] = "pending" -> "pending"
                                  [] OTHER             -> "red"
                      /\ UNCHANGED <<gated, gver>>
  /\ UNCHANGED <<base, outside, locked, done, merged>>

\* MergeOnto takes the base's lock and reads the base live ("nolock": the
\* code before, neither). The lock is the run's process's: a hand landing
\* takes none that holds the run back, nor does the run hold it.
Lock(l) ==
  /\ gated[l]
  /\ ~locked[l]
  /\ Break = "nolock" \/ l \in Hand \/ \A o \in Landers \ Hand : ~locked[o]
  /\ IF Break # "nolock" /\ ~HandPlain(l) /\ on[l] # base
       THEN /\ gated' = [gated EXCEPT ![l] = FALSE]
            /\ said' = "moved"
            /\ UNCHANGED locked
       ELSE /\ locked' = [locked EXCEPT ![l] = TRUE]
            /\ said' = "locked"
            /\ UNCHANGED gated
  /\ UNCHANGED <<base, outside, on, ver, ci, rung2, stale, gver, done, merged>>

\* Forgejo's answer to the merge call, in its order, and MergeOnto's check
\* of the merge's first parent.
ChecksRefuse(l) == Break # "laxnocheck" /\ ci[l] # "green"
HeadMoved(l)    == Break # "nohead" /\ ver[l] # gver[l]
OffBase(l)      == on[l] # base

Reports(l)      == Break # "noverify" /\ ~HandPlain(l)

Commit(l) ==
  /\ locked[l]
  /\ locked' = [locked EXCEPT ![l] = FALSE]
  /\ gated' = [gated EXCEPT ![l] = FALSE]
  /\ CASE ChecksRefuse(l) -> said' = "checks" /\ UNCHANGED <<base, done, merged>>
       [] stale[l]        -> said' = "behind" /\ UNCHANGED <<base, done, merged>>
       [] HeadMoved(l)    -> said' = "head" /\ UNCHANGED <<base, done, merged>>
       [] OTHER           -> /\ said' = IF OffBase(l) /\ Reports(l) THEN "incident" ELSE "ok"
                             /\ base' = base + 1
                             /\ done' = [done EXCEPT ![l] = TRUE]
                             /\ merged' = merged \cup {[l |-> l, on |-> on[l], at |-> base, ver |-> ver[l], gver |-> gver[l], ci |-> ci[l],
                                                        reported |-> OffBase(l) /\ Reports(l)]}
  /\ UNCHANGED <<outside, on, ver, ci, rung2, stale, gver>>

Next ==
  \/ Outside
  \/ \E l \in Landers :
       \/ Push(l) \/ Recheck(l) \/ Pass(l) \/ Lock(l) \/ Commit(l)
       \/ \E r \in {"pending", "green", "red"} : CI(l, r)

Spec == Init /\ [][Next]_vars

NeverMergedRed      == \A m \in merged : m.ci = "green"
NeverMergedUngated  == \A m \in merged : m.ver = m.gver
NeverMergedOutdated == \A m \in merged : m.on = m.at
NeverUnreported     == \A m \in merged : m.on # m.at => m.reported

\* Reach checks: each must be violated.
NeverMerged        == said # "ok"
NeverMoved         == said # "moved"
NeverBehind        == said # "behind"
NeverRefusedHead   == said # "head"
NeverRefusedChecks == said # "checks"
NeverIncident      == said # "incident"
NeverHandRefused   == said # "handrefused"
NeverTwoGated      == Cardinality({l \in Landers : gated[l]}) < 2
NeverAllMerged     == \E l \in Landers : ~done[l]
=============================================================================
