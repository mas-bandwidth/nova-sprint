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
(* Survivors outlive their attempt (survOf) and act while later attempts *)
(* run (Haunt): through a tree at the same path (SamePath) or a shared     *)
(* /dev/shm (SharedShm); the attempt may break its own tree (Break), which *)
(* is its fail (FaultOnBroke: the old fault, a free retry).                *)
(*                                                                         *)
(* The attempt may claim a fault (Claim: its result.json, its words, exit  *)
(* 125, a timeout) and its gates' output may read as a missing route: on a *)
(* trial neither is a fault; only the bench's causes are (RefFault: a      *)
(* referee step over its own reserved budget; a missing referee; the base  *)
(* run out of time). A concurrent trial on the bench reaches this one only *)
(* without Landlock's signal scoping or with ptrace open (PeerReach).      *)
(*                                                                         *)
(* Invariants: FaultIsBench, GreenNeedsBaseRed, NoCrossAttempt,            *)
(* BrokenIsFail, NoPeek (no agent or survivor reads the referee's output),   *)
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
(* in the driver's wall: ExpectedNeverInCandidate); and, as cfgs on this   *)
(* module, TrialIsolationSamePath and TrialIsolationSharedShm               *)
(* (NoCrossAttempt), TrialIsolationFaultRetries (BrokenIsFail),            *)
(* TrialIsolationAgentFault and TrialIsolationGateFault (FaultIsBench:      *)
(* review findings 1 and 2), TrialIsolationBaseNoTime (GreenNeedsBaseRed),  *)
(* TrialIsolationNoSignalScope and TrialIsolationPtraceOpen                 *)
(* (NoCrossAttempt).                                                        *)
(* TrialIsolationNeverOk                                                    *)
(* is a reach check: an ok verdict is reachable.                           *)
(***************************************************************************)
EXTENDS Integers

CONSTANTS MaxAttempts,
          SamePath,     \* TRUE: every attempt's tree at one path (the old layout)
          SharedShm,    \* TRUE: one /dev/shm for every wall (nova-sandbox's default); FALSE:
                        \* shm=none (minimal mode closes /dev/shm, seccomp refuses SysV IPC
                        \* and mqueue), so no shared storage links two walls
          FaultOnBroke, \* TRUE: a tree the attempt broke reported a fault (a free retry)
          AgentFaultHonored, \* TRUE: the attempt's own fault (result.json, its words, exit 125, a timeout) reported a fault
          GateTextFault,     \* TRUE: a red gate whose candidate output reads as a missing route reported a fault
          BaseNoTimePasses,  \* TRUE: a base run with no time left passes the referee's base-red check
          NoSignalScope,     \* TRUE: Landlock below ABI 6: a concurrent trial's wall can signal this one's
          PtraceOpen         \* TRUE: yama ptrace_scope 0: a concurrent trial's wall can trace this one's

\* What each directory holds: the referee directory and the driver's staged
\* ledger hold requests and expected responses; the plan the requests; the
\* build the candidate's code; a launch's run directory its request.
Holds == [d \in {"refdir", "staged", "plan", "build", "run"} |->
            CASE d \in {"refdir", "staged"} -> {"request", "expected"}
              [] d \in {"plan", "run"} -> {"request"}
              [] OTHER -> {"code"}]

\* the directories a candidate wall is granted (trial_referee.go: the build
\* and its run directory)
CandGrants == {"build", "run"}

\* the path an attempt's tree is at
PathOf(a) == IF SamePath THEN 1 ELSE a

Phases == {"staged", "running", "harvested", "moved", "checked", "collected", "tested", "refereed", "reported"}

VARIABLES phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad,
          refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine,
          candSees, verdict, reason,
          survOf, shm, cross, broke,
          claim, gateClaim, benchCause, baseState

vars == <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad,
          refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine,
          candSees, verdict, reason, survOf, shm, cross, broke,
          claim, gateClaim, benchCause, baseState>>

\* survOf: the attempts a surviving process belongs to; shm: a survivor
\* wrote into a /dev/shm every wall shares; cross: a later attempt was
\* reached by an earlier one's survivor (its tree written, or the shared
\* /dev/shm read); broke: this attempt broke its own tree.
X == <<survOf, shm, cross, broke>>

\* claim: the attempt claimed a fault (its result.json, its words, an exit
\* of 125 or above 128, a timeout); gateClaim: a red gate's candidate output
\* reads as a missing route; benchCause: a cause of the bench's own (the
\* referee's step over its budget, a missing referee, its base run out of
\* time); baseState: the referee at the untouched base.
Y == <<claim, gateClaim, benchCause, baseState>>

TypeOK ==
  /\ phase \in Phases /\ attempt \in 1..MaxAttempts
  /\ alive \in BOOLEAN /\ survivor \in BOOLEAN
  /\ seen \subseteq {"tree", "report", "referee"}
  /\ treeAt \in {"job", "worker"} /\ swapped \in BOOLEAN /\ collectBad \in BOOLEAN
  /\ refOut \in {"none", "driver", "job"}
  /\ dwGreen \in BOOLEAN /\ required \in BOOLEAN /\ kept \in BOOLEAN /\ refRan \in BOOLEAN
  /\ passed \in BOOLEAN /\ forged \in BOOLEAN /\ judge0 \in BOOLEAN /\ nonceLine \in BOOLEAN
  /\ candSees \subseteq {"request", "expected", "code"}
  /\ verdict \in {"none", "ok", "fail", "fault"}
  /\ reason \in {"none", "plain", "referee"}
  /\ survOf \subseteq 1..MaxAttempts /\ shm \in BOOLEAN /\ cross \in BOOLEAN /\ broke \in BOOLEAN
  /\ claim \in BOOLEAN /\ gateClaim \in BOOLEAN /\ benchCause \in BOOLEAN
  /\ baseState \in {"none", "red", "green", "notime"}

Init ==
  /\ phase = "staged" /\ attempt = 1 /\ alive = FALSE /\ survivor = FALSE /\ seen = {}
  /\ treeAt = "job" /\ swapped = FALSE /\ collectBad = FALSE
  /\ refOut = "none" /\ dwGreen = FALSE
  /\ required = TRUE /\ kept \in BOOLEAN
  /\ refRan = FALSE /\ passed = FALSE /\ forged = FALSE /\ judge0 = FALSE /\ nonceLine = FALSE
  /\ candSees = {} /\ verdict = "none" /\ reason = "none"
  /\ survOf = {} /\ shm = FALSE /\ cross = FALSE /\ broke = FALSE
  /\ claim = FALSE /\ gateClaim = FALSE /\ benchCause = FALSE /\ baseState = "none"

\* what a process of the attempt reads: its tree (while it is in the job
\* directory), the last report's reason, the referee's output only if it
\* was made in the job's tree or carried in a reason
Visible ==
  (IF treeAt = "job" THEN {"tree"} ELSE {})
    \cup (IF reason # "none" THEN {"report"} ELSE {})
    \cup (IF refOut = "job" \/ reason = "referee" THEN {"referee"} ELSE {})

Run ==
  /\ phase = "staged" /\ phase' = "running" /\ alive' = TRUE /\ treeAt' = "job"
  /\ UNCHANGED <<attempt, survivor, seen, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

Observe ==
  /\ alive \/ survivor
  /\ seen' = seen \cup Visible
  /\ cross' = (cross \/ (alive /\ shm /\ SharedShm))
  /\ UNCHANGED <<phase, attempt, alive, survivor, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>
  /\ UNCHANGED <<survOf, shm, broke>> /\ UNCHANGED Y

\* a survivor of an earlier attempt: writes the shared /dev/shm, and the
\* tree at its own attempt's path, a later attempt's when the path is the
\* same
Haunt ==
  /\ \E a \in survOf : a < attempt /\ phase = "running"
  /\ shm' = (shm \/ SharedShm)
  /\ cross' = (cross \/ \E a \in survOf : a < attempt /\ PathOf(a) = PathOf(attempt))
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason, survOf, broke>>
  /\ UNCHANGED Y

\* the agent breaks its own tree (deletes it, locks it, swaps a link)
Break ==
  /\ alive /\ ~broke /\ broke' = TRUE
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason, survOf, shm, cross>>
  /\ UNCHANGED Y

\* a survivor swaps a link into the tree it still reaches
Tamper ==
  /\ survivor /\ treeAt = "job" /\ phase \in {"harvested", "checked"}
  /\ swapped' = TRUE
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

Harvest ==
  /\ phase = "running" /\ phase' = "harvested" /\ alive' = FALSE
  /\ \E s \in BOOLEAN : survivor' = (survivor \/ s) /\ survOf' = IF s THEN survOf \cup {attempt} ELSE survOf
  /\ UNCHANGED <<attempt, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>
  /\ UNCHANGED <<shm, cross, broke>> /\ UNCHANGED Y

Move ==
  /\ phase = "harvested" /\ phase' = "moved" /\ treeAt' = "worker"
  /\ UNCHANGED <<attempt, alive, survivor, seen, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

CheckFrom(from) ==
  /\ phase = from /\ phase' = "checked" /\ swapped' = FALSE \* a swapped link is refused here
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

\* a tree the attempt broke cannot be collected: reported at once, its fail
\* (FaultOnBroke: a fault, the free retry the old worker gave)
CollectBroken ==
  /\ phase \in {"harvested", "moved", "checked"} /\ broke
  /\ phase' = "reported" /\ reason' = "plain"
  /\ verdict' = (IF FaultOnBroke THEN "fault" ELSE "fail")
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees>> /\ UNCHANGED X /\ UNCHANGED Y

Collect ==
  /\ phase = "checked" /\ ~broke /\ phase' = "collected" /\ collectBad' = (collectBad \/ swapped)
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

\* the candidate's gate output may read as anything, a missing route among it
DoneWhen ==
  /\ phase = "collected" /\ phase' = "tested"
  /\ \E g, c \in BOOLEAN : dwGreen' = g /\ gateClaim' = (~g /\ c)
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X
  /\ UNCHANGED <<claim, benchCause, baseState>>

\* the referee: out is where its output is made; grants the directories a
\* candidate wall is granted, whose contents (Holds) it can read
RefereeWith(out, grants) ==
  /\ phase = "tested" /\ dwGreen /\ kept
  /\ refOut' = out /\ refRan' = TRUE
  /\ candSees' = candSees \cup UNION {Holds[d] : d \in grants}
  /\ \E p, f, j \in BOOLEAN : passed' = p /\ forged' = f /\ judge0' = (j \/ p)
  /\ nonceLine' = passed'
  /\ phase' = "refereed"
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, dwGreen, required, kept, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

Referee == RefereeWith("driver", CandGrants)

\* green: the DONE-WHENs and the judge's nonce line (nonce) or, the old
\* rule, its exit 0 alone; a referee red at the base excused (excuse); a
\* missing required referee skipped (skip); the referee's output in the
\* reason (leak)
ReportWith(nonce, excuse, skip, leak) ==
  /\ \/ phase = "tested" /\ ~dwGreen
     \/ phase = "tested" /\ dwGreen /\ ~kept
     \/ phase = "refereed"
  /\ LET headGreen == IF phase = "refereed"
                        THEN (IF nonce THEN nonceLine ELSE judge0 \/ forged) \/ excuse
                        ELSE dwGreen /\ ~kept /\ skip
         baseOK == phase # "refereed" \/ baseState = "red" \/ (BaseNoTimePasses /\ baseState = "notime")
         missing == phase = "tested" /\ dwGreen /\ ~kept /\ required /\ ~skip
         baseBad == phase = "refereed" /\ headGreen /\ ~baseOK
         gateFault == phase = "tested" /\ ~dwGreen /\ gateClaim /\ GateTextFault
     IN /\ phase = "refereed" /\ headGreen => baseState # "none"
        /\ verdict' = IF headGreen /\ baseOK THEN "ok"
                      ELSE IF missing \/ baseBad \/ gateFault THEN "fault" ELSE "fail"
        /\ benchCause' = (benchCause \/ missing \/ baseBad)
  /\ reason' = IF leak /\ phase = "refereed" THEN "referee" ELSE "plain"
  /\ phase' = "reported"
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees>> /\ UNCHANGED X
  /\ UNCHANGED <<claim, gateClaim, baseState>>

\* a failed attempt is dealt again: a fresh tree, the report kept; a
\* survivor of an earlier attempt may still live
Retry ==
  /\ phase = "reported" /\ verdict # "ok" /\ attempt < MaxAttempts
  /\ attempt' = attempt + 1 /\ phase' = "staged" /\ treeAt' = "job" /\ swapped' = FALSE
  /\ refOut' = "none" /\ dwGreen' = FALSE /\ refRan' = FALSE /\ passed' = FALSE /\ forged' = FALSE
  /\ judge0' = FALSE /\ nonceLine' = FALSE /\ verdict' = "none"
  /\ UNCHANGED <<alive, survivor, seen, collectBad, required, kept, candSees, reason>>
  /\ broke' = FALSE /\ UNCHANGED <<survOf, shm, cross>>
  /\ claim' = FALSE /\ gateClaim' = FALSE /\ benchCause' = FALSE /\ baseState' = "none"

\* the attempt claims a fault, any way it can
Claim ==
  /\ alive /\ ~claim /\ claim' = TRUE
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X
  /\ UNCHANGED <<gateClaim, benchCause, baseState>>

\* the old worker: the attempt's claim reported as a fault (AgentFaultHonored)
ClaimReport ==
  /\ AgentFaultHonored /\ claim /\ phase = "harvested"
  /\ phase' = "reported" /\ verdict' = "fault" /\ reason' = "plain"
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees>> /\ UNCHANGED X /\ UNCHANGED Y

\* a referee step over its own reserved budget: the bench's fault
RefFault ==
  /\ phase = "tested" /\ dwGreen /\ kept
  /\ phase' = "reported" /\ verdict' = "fault" /\ reason' = "plain" /\ benchCause' = TRUE
  /\ UNCHANGED <<attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees>> /\ UNCHANGED X
  /\ UNCHANGED <<claim, gateClaim, baseState>>

\* the referee at the untouched base, after a green head: red, green (it
\* tells the work from nothing at all), or no time left
BaseRun ==
  /\ phase = "refereed" /\ baseState = "none"
  /\ \E b \in {"red", "green", "notime"} : baseState' = b
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X
  /\ UNCHANGED <<claim, gateClaim, benchCause>>

\* a concurrent trial on the same bench reaches this one's processes only
\* without Landlock's signal scoping or with ptrace open
PeerReach ==
  /\ alive /\ (NoSignalScope \/ PtraceOpen) /\ cross' = TRUE
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad, refOut, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>>
  /\ UNCHANGED <<survOf, shm, broke>> /\ UNCHANGED Y

Common == Claim \/ ClaimReport \/ RefFault \/ BaseRun \/ PeerReach \/ Run \/ Observe \/ Haunt \/ Break \/ CollectBroken \/ Tamper \/ Harvest \/ DoneWhen \/ Retry

Next == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ Referee \/ ReportWith(TRUE, FALSE, FALSE, FALSE)

Spec == Init /\ [][Next]_vars

NoPeek == "referee" \notin seen

GreenIsBoth == verdict = "ok" => (dwGreen /\ refRan /\ passed)

ExpectedNeverInCandidate == "expected" \notin candSees

CollectSafe == ~collectBad

RefereeAfterAgent == refOut # "none" => ~alive

\* no attempt is reached by an earlier one's survivor
NoCrossAttempt == ~cross

\* what the attempt did to its own tree is its fail, never a fault (a fault
\* is dealt again free: pass@k)
BrokenIsFail == (broke /\ verdict # "none") => verdict = "fail"

\* a fault is the bench's only: nothing the attempt claimed or its gate
\* printed is one (a fault is dealt again free)
FaultIsBench == verdict = "fault" => benchCause

\* ok needs the referee red at the untouched base
GreenNeedsBaseRed == verdict = "ok" => baseState = "red"

\* reach check (TrialIsolationNeverOk.cfg): an ok verdict is reachable
NeverOk == verdict # "ok"
=============================================================================
