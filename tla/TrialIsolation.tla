--------------------------- MODULE TrialIsolation ---------------------------
(***************************************************************************)
(* Trial isolation (2026-11-30; modules/edge/worker/trial.go,              *)
(* docs/CARD-CONTRACT.md "Trial isolation"). One trial card, its attempts  *)
(* one after another, each: Stage (a plain tree of the start head), Run    *)
(* (the agent alive in its wall, which reads its tree and nothing of the   *)
(* worker's), Harvest (the worker kills every process of the job and       *)
(* collects the tree inside PATHS), DoneWhen (green or red), Referee (in   *)
(* its own wall, a scratch copy outside the job directory: its output is   *)
(* made there and logged outside every job directory), Report (the         *)
(* verdict and a reason without the referee's output). A failed attempt   *)
(* is dealt again (Retry), and the next agent reads the last report.       *)
(*                                                                         *)
(* NoPeek: no agent ever observes the referee's output. GreenIsBoth: a     *)
(* verdict ok needs the DONE-WHENs green and the referee exit 0 at the     *)
(* head, whatever the referee said at the base. RefereeAfterAgent: the     *)
(* referee runs only with no agent alive.                                  *)
(*                                                                         *)
(* Reversed witnesses beside it, each must violate its first invariant:    *)
(* TrialIsolationEarly.tla (the referee run in the job's tree while the    *)
(* agent may still be alive: NoPeek), TrialIsolationLeak.tla (the         *)
(* referee's output in the report's reason, read by the next attempt:      *)
(* NoPeek), TrialIsolationExcused.tla (a referee red at the base excused   *)
(* as a stream gate is: GreenIsBoth). TrialIsolationNeverOk.cfg is a reach *)
(* check: an ok verdict is reachable.                                      *)
(***************************************************************************)
EXTENDS Integers

CONSTANTS MaxAttempts

Phases == {"staged", "running", "harvested", "tested", "refereed", "reported"}

VARIABLES phase, attempt, alive, seen, refOut, dwGreen, refHead, refBase, verdict, reason

vars == <<phase, attempt, alive, seen, refOut, dwGreen, refHead, refBase, verdict, reason>>

TypeOK ==
  /\ phase \in Phases
  /\ attempt \in 1..MaxAttempts
  /\ alive \in BOOLEAN
  /\ seen \subseteq {"tree", "report", "referee"}
  /\ refOut \in {"none", "scratch", "job"}
  /\ dwGreen \in BOOLEAN
  /\ refHead \in {-1, 0, 1}
  /\ refBase \in {-1, 0, 1}
  /\ verdict \in {"none", "ok", "fail"}
  /\ reason \in {"none", "plain", "referee"}

Init ==
  /\ phase = "staged" /\ attempt = 1 /\ alive = FALSE /\ seen = {}
  /\ refOut = "none" /\ dwGreen = FALSE /\ refHead = -1 /\ refBase = -1
  /\ verdict = "none" /\ reason = "none"

\* What an alive agent can read: its tree; the last report's reason
\* through its brief; the referee's output only if it was made in the job's
\* tree, or carried in a reason.
Visible ==
  {"tree"} \cup (IF reason # "none" THEN {"report"} ELSE {})
           \cup (IF refOut = "job" \/ reason = "referee" THEN {"referee"} ELSE {})

Run ==
  /\ phase = "staged"
  /\ phase' = "running" /\ alive' = TRUE
  /\ UNCHANGED <<attempt, seen, refOut, dwGreen, refHead, refBase, verdict, reason>>

Observe ==
  /\ alive
  /\ seen' = seen \cup Visible
  /\ UNCHANGED <<phase, attempt, alive, refOut, dwGreen, refHead, refBase, verdict, reason>>

Harvest ==
  /\ phase = "running"
  /\ phase' = "harvested" /\ alive' = FALSE
  /\ UNCHANGED <<attempt, seen, refOut, dwGreen, refHead, refBase, verdict, reason>>

DoneWhen ==
  /\ phase = "harvested"
  /\ \E g \in BOOLEAN : dwGreen' = g
  /\ phase' = "tested"
  /\ UNCHANGED <<attempt, alive, seen, refOut, refHead, refBase, verdict, reason>>

\* the referee in its own scratch tree: at the head, and at the base
RefereeIn(where, from) ==
  /\ phase \in from /\ dwGreen
  /\ \E h \in {0, 1}, b \in {0, 1} : refHead' = h /\ refBase' = b
  /\ refOut' = where
  /\ phase' = "refereed"
  /\ UNCHANGED <<attempt, alive, seen, dwGreen, verdict, reason>>

Referee == RefereeIn("scratch", {"tested"})

\* green only with the DONE-WHENs green and the referee at exit 0 at the
\* head; the reason never carries the referee's output
ReportWith(excuse, leak) ==
  /\ \/ phase = "tested" /\ ~dwGreen
     \/ phase = "refereed"
  /\ verdict' = IF phase = "refereed" /\ (refHead = 0 \/ (excuse /\ refBase = 1)) THEN "ok" ELSE "fail"
  /\ reason' = IF leak /\ phase = "refereed" THEN "referee" ELSE "plain"
  /\ phase' = "reported"
  /\ UNCHANGED <<attempt, alive, seen, refOut, dwGreen, refHead, refBase>>

Report == ReportWith(FALSE, FALSE)

\* a failed attempt is dealt again: a fresh tree, the report kept
Retry ==
  /\ phase = "reported" /\ verdict = "fail" /\ attempt < MaxAttempts
  /\ attempt' = attempt + 1
  /\ phase' = "staged" /\ refOut' = "none" /\ dwGreen' = FALSE
  /\ refHead' = -1 /\ refBase' = -1 /\ verdict' = "none"
  /\ UNCHANGED <<alive, seen, reason>>

Next == Run \/ Observe \/ Harvest \/ DoneWhen \/ Referee \/ Report \/ Retry

Spec == Init /\ [][Next]_vars

NoPeek == "referee" \notin seen

GreenIsBoth == verdict = "ok" => (dwGreen /\ refHead = 0)

RefereeAfterAgent == refOut # "none" => ~alive

\* reach check (TrialIsolationNeverOk.cfg): an ok verdict is reachable
NeverOk == verdict # "ok"
=============================================================================
