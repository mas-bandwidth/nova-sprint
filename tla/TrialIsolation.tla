--------------------------- MODULE TrialIsolation ---------------------------
(***************************************************************************)
(* Trial isolation (2026-11-30; modules/edge/worker/trial.go,              *)
(* trial_wall.go, trial_referee.go; docs/CARD-CONTRACT.md "Trial           *)
(* isolation"). One trial card, its attempts one after another, each:      *)
(*                                                                         *)
(*   Run       the agent alive in its wall (its tree, the proxy);          *)
(*   Harvest   the worker ends the harness; a process of it may outlive    *)
(*             the kill (survivor), its wall still on it, and may act on   *)
(*             whatever its wall reaches (Tamper: a link swapped into the  *)
(*             tree) and read it (Observe) for as long as it lives;        *)
(*   Move      the worker renames the tree out of the job directory, where *)
(*             no wall of the attempt reaches it; Check (no link) and      *)
(*             Collect (inside PATHS) run on the moved tree;               *)
(*   DoneWhen  green or red, on a fresh export in a worker-only directory; *)
(*   Referee   stage and plan by the trusted driver (its ledger: requests  *)
(*             and expected responses), the candidate's build and one      *)
(*             launch per case in fresh candidate walls that get only the  *)
(*             requests, the judge comparing; the cases pass or not, and   *)
(*             the judge prints the run's nonce only when they pass. A     *)
(*             candidate may forge a pass line, never the nonce;           *)
(*   Report    ok only with the DONE-WHENs and the judge's nonce line; a   *)
(*             referee the receipt named and the worker cannot find is a   *)
(*             fault. The reason never carries the referee's output.       *)
(*                                                                         *)
(* Invariants: NoPeek (no agent or survivor reads the referee's output),   *)
(* GreenIsBoth (ok needs the DONE-WHENs green and every case passed),      *)
(* ExpectedNeverInCandidate (no expected response enters a candidate       *)
(* wall), CollectSafe (what is collected is what was checked: no survivor  *)
(* changed it after the check), RefereeAfterAgent.                         *)
(*                                                                         *)
(* Reversed witnesses beside it, each violating the first invariant of its *)
(* cfg: TrialIsolationEarly (the referee's output in the job's tree while  *)
(* the agent runs: NoPeek), TrialIsolationLeak (its output in the reason:  *)
(* NoPeek), TrialIsolationExcused (a referee red at the base excused:      *)
(* GreenIsBoth), TrialIsolationNoNonce (green on the judge's exit 0 alone: *)
(* GreenIsBoth), TrialIsolationMissingPasses (a missing referee skipped:   *)
(* GreenIsBoth), TrialIsolationInPlace (collect in the job directory, no   *)
(* move: CollectSafe), TrialIsolationCandidateInDriver (the candidate run  *)
(* in the driver's wall: ExpectedNeverInCandidate). TrialIsolationNeverOk  *)
(* is a reach check: an ok verdict is reachable.                           *)
(***************************************************************************)
EXTENDS Integers

CONSTANTS MaxAttempts

Phases == {"staged", "running", "harvested", "moved", "checked", "collected", "tested", "refereed", "reported"}

VARIABLES phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad,
          refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine,
          candSees, verdict, reason

vars == <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad,
          refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine,
          candSees, verdict, reason>>

TypeOK ==
  /\ phase \in Phases /\ attempt \in 1..MaxAttempts
  /\ alive \in BOOLEAN /\ survivor \in BOOLEAN
  /\ seen \subseteq {"tree", "report", "referee"}
  /\ treeAt \in {"job", "worker"} /\ swapped \in BOOLEAN /\ collectBad \in BOOLEAN
  /\ refOut \in {"none", "driver", "job"}
  /\ dwGreen \in BOOLEAN /\ required \in BOOLEAN /\ kept \in BOOLEAN /\ refRan \in BOOLEAN
  /\ passed \in BOOLEAN /\ forged \in BOOLEAN /\ judge0 \in BOOLEAN /\ nonceLine \in BOOLEAN
  /\ candSees \subseteq {"request", "expected"}
  /\ verdict \in {"none", "ok", "fail", "fault"}
  /\ reason \in {"none", "plain", "referee"}

Init ==
  /\ phase = "staged" /\ attempt = 1 /\ alive = FALSE /\ survivor = FALSE /\ seen = {}
  /\ treeAt = "job" /\ swapped = FALSE /\ collectBad = FALSE
  /\ refOut = "none" /\ dwGreen = FALSE
  /\ required = TRUE /\ kept \in BOOLEAN
  /\ refRan = FALSE /\ passed = FALSE /\ forged = FALSE /\ judge0 = FALSE /\ nonceLine = FALSE
  /\ candSees = {} /\ verdict = "none" /\ reason = "none"

\* what a process of the attempt reads: its tree (while it is in the job
\* directory), the last report's reason, the referee's output only if it
\* was made in the job's tree or carried in a reason
Visible ==
  (IF treeAt = "job" THEN {"tree"} ELSE {})
    \cup (IF reason # "none" THEN {"report"} ELSE {})
    \cup (IF refOut = "job" \/ reason = "referee" THEN {"referee"} ELSE {})

Run ==
  /\ phase = "staged" /\ phase' = "running" /\ alive' = TRUE /\ treeAt' = "job"
  /\ UNCHANGED <<attempt, survivor, seen, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

Observe ==
  /\ alive \/ survivor
  /\ seen' = seen \cup Visible
  /\ UNCHANGED <<phase, attempt, alive, survivor, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

\* a survivor swaps a link into the tree it still reaches
Tamper ==
  /\ survivor /\ treeAt = "job" /\ phase \in {"harvested", "checked"}
  /\ swapped' = TRUE
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

Harvest ==
  /\ phase = "running" /\ phase' = "harvested" /\ alive' = FALSE
  /\ \E s \in BOOLEAN : survivor' = (survivor \/ s)
  /\ UNCHANGED <<attempt, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

Move ==
  /\ phase = "harvested" /\ phase' = "moved" /\ treeAt' = "worker"
  /\ UNCHANGED <<attempt, alive, survivor, seen, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

CheckFrom(from) ==
  /\ phase = from /\ phase' = "checked" /\ swapped' = FALSE \* a swapped link is refused here
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

Collect ==
  /\ phase = "checked" /\ phase' = "collected" /\ collectBad' = (collectBad \/ swapped)
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

DoneWhen ==
  /\ phase = "collected" /\ phase' = "tested"
  /\ \E g \in BOOLEAN : dwGreen' = g
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>

\* the referee: out is where its output is made; candWall the expected
\* responses a candidate wall gets
RefereeWith(out, candWall) ==
  /\ phase = "tested" /\ dwGreen /\ kept
  /\ refOut' = out /\ refRan' = TRUE
  /\ candSees' = candSees \cup {"request"} \cup candWall
  /\ \E p, f, j \in BOOLEAN : passed' = p /\ forged' = f /\ judge0' = (j \/ p)
  /\ nonceLine' = passed'
  /\ phase' = "refereed"
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, dwGreen, required, kept, verdict, reason>>

Referee == RefereeWith("driver", {})

\* green: the DONE-WHENs and the judge's nonce line (nonce) or, the old
\* rule, its exit 0 alone; a referee red at the base excused (excuse); a
\* missing required referee skipped (skip); the referee's output in the
\* reason (leak)
ReportWith(nonce, excuse, skip, leak) ==
  /\ \/ phase = "tested" /\ ~dwGreen
     \/ phase = "tested" /\ dwGreen /\ ~kept
     \/ phase = "refereed"
  /\ LET green == IF phase = "refereed"
                    THEN (IF nonce THEN nonceLine ELSE judge0 \/ forged) \/ excuse
                    ELSE dwGreen /\ ~kept /\ skip
     IN verdict' = IF green THEN "ok"
                   ELSE IF phase = "tested" /\ dwGreen /\ ~kept /\ required THEN "fault" ELSE "fail"
  /\ reason' = IF leak /\ phase = "refereed" THEN "referee" ELSE "plain"
  /\ phase' = "reported"
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees>>

\* a failed attempt is dealt again: a fresh tree, the report kept; a
\* survivor of an earlier attempt may still live
Retry ==
  /\ phase = "reported" /\ verdict # "ok" /\ attempt < MaxAttempts
  /\ attempt' = attempt + 1 /\ phase' = "staged" /\ treeAt' = "job" /\ swapped' = FALSE
  /\ refOut' = "none" /\ dwGreen' = FALSE /\ refRan' = FALSE /\ passed' = FALSE /\ forged' = FALSE
  /\ judge0' = FALSE /\ nonceLine' = FALSE /\ verdict' = "none"
  /\ UNCHANGED <<alive, survivor, seen, collectBad, required, kept, candSees, reason>>

Common == Run \/ Observe \/ Tamper \/ Harvest \/ DoneWhen \/ Retry

Next == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ Referee \/ ReportWith(TRUE, FALSE, FALSE, FALSE)

Spec == Init /\ [][Next]_vars

NoPeek == "referee" \notin seen

GreenIsBoth == verdict = "ok" => (dwGreen /\ refRan /\ passed)

ExpectedNeverInCandidate == "expected" \notin candSees

CollectSafe == ~collectBad

RefereeAfterAgent == refOut # "none" => ~alive

\* reach check (TrialIsolationNeverOk.cfg): an ok verdict is reachable
NeverOk == verdict # "ok"
=============================================================================
