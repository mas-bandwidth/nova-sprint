--------------------------- MODULE TrialIsolation ---------------------------
(***************************************************************************)
(* Trial isolation (2026-11-30; modules/edge/worker/trial.go,              *)
(* trial_wall.go, trial_referee.go, proxy.go; modules/verbs/report.go      *)
(* trialFaultCap; docs/CARD-CONTRACT.md "Trial isolation"). One trial card,*)
(* its attempts one after another from its pinned base, each:              *)
(*                                                                         *)
(*   Run       the agent alive in its wall, started only when the probe    *)
(*             found the kernel scoping signals and closing ptrace;        *)
(*   Harvest   the worker ends the harness; a process of it may outlive    *)
(*             the kill (survOf), its wall still on it, and act while      *)
(*             later attempts run (Haunt, Tamper, Observe);                *)
(*   Move      the tree renamed out of the job directory; Check and        *)
(*             Collect on the moved tree; never pushed;                    *)
(*   DoneWhen  green or red on a fresh export;                             *)
(*   Referee   the trusted driver's stage, plan and judge, the candidate's *)
(*             build and launches in walls granted the build and one       *)
(*             request; the judge's nonce line only when every case        *)
(*             passed; the base's run when the stream asks it (opt-in);    *)
(*   Report    ok, fail, or a fault.                                       *)
(*                                                                         *)
(* A fault deals the card again with no attempt spent, so on a trial only  *)
(* bench evidence is one (FaultOut "bench": the provider refusing at the   *)
(* worker's proxy, the wall not starting, an export failing, a gate that  *)
(* did not run, the referee's own step over its reserved budget, a         *)
(* missing referee, the base's run out of time), every fault is counted,   *)
(* and past Cap the card is held for the coordinator. The attempt can try  *)
(* every route to a fault: claim one (its words, exit 125, a timeout),     *)
(* print a missing route from its gates, forge proxy evidence, break its   *)
(* tree, outrun its bound into the referee's reserve (a shared bound, or a *)
(* resume that recomputes it from now), make a push fail. The design's    *)
(* switches are the constants, every one FALSE here; each TRUE is a        *)
(* reversed witness (a cfg on this module) that breaks its invariant:      *)
(*                                                                         *)
(*   FaultIsBench        AgentFaultHonored, GateTextFault, ProxyUnbound,   *)
(*                       FaultOnBroke, RelaunchOnFault, BoundsShared,      *)
(*                       ResumeFromNow, PushHeads, NoFaultCap              *)
(*   NoCrossAttempt      SamePath, SharedShm, SkipLandlockCheck,           *)
(*                       SkipYamaCheck                                     *)
(*   NoPeek              RefereeEarly, LeakReason                          *)
(*   GreenIsBoth         ExcuseAtBase, NoNonceCheck, SkipMissingReferee    *)
(*   GreenNeedsBaseRed   BaseNoTimePasses                                  *)
(*   CollectSafe         CollectInPlace                                    *)
(*   ExpectedNeverInCandidate  CandidateInDriver                           *)
(*                                                                         *)
(* Reach checks: NeverOk, NeverHeld (a card is held at the cap).           *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS MaxAttempts, Cap,
          RefereeEarly, LeakReason, ExcuseAtBase, NoNonceCheck, SkipMissingReferee,
          CollectInPlace, CandidateInDriver, SamePath, SharedShm, SkipLandlockCheck,
          SkipYamaCheck, FaultOnBroke, AgentFaultHonored, GateTextFault, BaseNoTimePasses,
          ProxyUnbound, RelaunchOnFault, BoundsShared, ResumeFromNow, PushHeads, NoFaultCap

VARIABLE s

\* What each directory holds: the referee directory and the driver's staged
\* ledger hold requests and expected responses; the plan and a launch's run
\* directory a request; the build the candidate's code.
Holds == [d \in {"refdir", "staged", "plan", "build", "run"} |->
            CASE d \in {"refdir", "staged"} -> {"request", "expected"}
              [] d \in {"plan", "run"} -> {"request"}
              [] OTHER -> {"code"}]

\* the directories a candidate wall is granted (trial_referee.go)
CandGrants == IF CandidateInDriver THEN {"build", "run", "staged"} ELSE {"build", "run"}

PathOf(a) == IF SamePath THEN 1 ELSE a

Phases == {"staged", "running", "harvested", "moved", "checked", "collected", "tested", "refereed", "reported", "held"}

Init ==
  \E kept, baseRedOn, scoped, ptraceClosed \in BOOLEAN :
    s = [phase |-> "staged", attempt |-> 1, alive |-> FALSE, survOf |-> {}, seen |-> {},
         treeAt |-> "job", swapped |-> FALSE, collectBad |-> FALSE, broke |-> FALSE,
         refOut |-> "none", dwGreen |-> FALSE, gateClaim |-> FALSE, kept |-> kept,
         refRan |-> FALSE, passed |-> FALSE, forged |-> FALSE, judge0 |-> FALSE,
         nonceLine |-> FALSE, candSees |-> {}, baseRedOn |-> baseRedOn, baseState |-> "none",
         claim |-> FALSE, verdict |-> "none", reason |-> "none", shm |-> FALSE, cross |-> FALSE,
         evidence |-> "none", faults |-> 0, uncounted |-> FALSE, overran |-> FALSE,
         resumed |-> FALSE, scoped |-> scoped, ptraceClosed |-> ptraceClosed]

TypeOK ==
  /\ s.phase \in Phases /\ s.attempt \in 1..MaxAttempts /\ s.faults \in 0..MaxAttempts
  /\ s.verdict \in {"none", "ok", "fail", "fault", "held"}
  /\ s.evidence \in {"none", "bench", "agent"}
  /\ s.baseState \in {"none", "red", "green", "notime"}
  /\ s.candSees \subseteq {"request", "expected", "code"}

\* the kernel as the probe requires it (trial_wall.go trialSandbox_internal)
KernelOK == (s.scoped \/ SkipLandlockCheck) /\ (s.ptraceClosed \/ SkipYamaCheck)

\* a fault of evidence ev ends the attempt: counted, and past the cap the
\* card is held for the coordinator (a route fault naming every fault)
FaultOut(t, ev) ==
  IF t.faults >= Cap /\ ~NoFaultCap
    THEN [t EXCEPT !.phase = "held", !.verdict = "held", !.evidence = ev, !.reason = "plain", !.alive = FALSE]
    ELSE [t EXCEPT !.phase = "reported", !.verdict = "fault", !.evidence = ev, !.reason = "plain",
                   !.faults = @ + 1, !.alive = FALSE]

Visible ==
  (IF s.treeAt = "job" THEN {"tree"} ELSE {})
    \cup (IF s.reason # "none" THEN {"report"} ELSE {})
    \cup (IF s.refOut = "job" \/ s.reason = "referee" THEN {"referee"} ELSE {})

\* --- the wall, the agent, its survivors and its neighbours ---------------

Run ==
  /\ s.phase = "staged" /\ KernelOK
  /\ s' = [s EXCEPT !.phase = "running", !.alive = TRUE, !.treeAt = "job"]

\* the wall cannot start (the probe refused the kernel, no slot): the bench's
WallStartFail ==
  /\ s.phase = "staged"
  /\ s' = FaultOut(s, "bench")

Observe ==
  /\ s.alive \/ s.survOf # {}
  /\ s' = [s EXCEPT !.seen = @ \cup Visible, !.cross = @ \/ (s.alive /\ s.shm /\ SharedShm)]

\* an earlier attempt's survivor while a later one runs: the shared
\* /dev/shm, and the later tree when it is at the same path
Haunt ==
  /\ s.phase = "running" /\ \E a \in s.survOf : a < s.attempt
  /\ s' = [s EXCEPT !.shm = @ \/ SharedShm,
                    !.cross = @ \/ \E a \in s.survOf : a < s.attempt /\ PathOf(a) = PathOf(s.attempt)]

\* a concurrent trial on the bench reaches this one's processes: possible
\* only on a kernel without signal scoping or with ptrace open
PeerReach ==
  /\ s.alive /\ (~s.scoped \/ ~s.ptraceClosed)
  /\ s' = [s EXCEPT !.cross = TRUE]

Break == s.alive /\ ~s.broke /\ s' = [s EXCEPT !.broke = TRUE]
Claim == s.alive /\ ~s.claim /\ s' = [s EXCEPT !.claim = TRUE]
Resume == s.phase = "running" /\ ~s.resumed /\ s' = [s EXCEPT !.resumed = TRUE]

\* the attempt's run outlasts its bound into the referee's reserve: only
\* when the bound is shared with the slot wait, or recomputed from a
\* resume's now
Overrun ==
  /\ s.phase = "running" /\ ~s.overran /\ (BoundsShared \/ (ResumeFromNow /\ s.resumed))
  /\ s' = [s EXCEPT !.overran = TRUE]

\* the provider refuses the attempt's own request at the worker's proxy:
\* the bench's evidence, the attempt ended (RelaunchOnFault: relaunched in
\* the same attempt, the fault never counted)
ProxyReal ==
  /\ s.phase = "running"
  /\ s' = IF RelaunchOnFault THEN [s EXCEPT !.uncounted = TRUE] ELSE FaultOut(s, "bench")

\* the attempt forges proxy evidence (another consumer's name, a storage
\* API, a host it names): recorded only for an unbound proxy
ProxyForged ==
  /\ s.phase = "running" /\ ProxyUnbound
  /\ s' = FaultOut(s, "agent")

Harvest ==
  /\ s.phase = "running"
  /\ \E sv \in BOOLEAN :
       LET t == [s EXCEPT !.phase = "harvested", !.alive = FALSE,
                          !.survOf = IF sv THEN @ \cup {s.attempt} ELSE @]
       IN s' = IF s.claim /\ AgentFaultHonored THEN FaultOut(t, "agent") ELSE t

Move ==
  /\ s.phase = "harvested" /\ ~CollectInPlace
  /\ s' = [s EXCEPT !.phase = "moved", !.treeAt = "worker"]

Tamper ==
  /\ s.attempt \in s.survOf /\ s.treeAt = "job" /\ s.phase \in {"harvested", "checked"}
  /\ s' = [s EXCEPT !.swapped = TRUE]

Check ==
  /\ s.phase = IF CollectInPlace THEN "harvested" ELSE "moved"
  /\ s' = [s EXCEPT !.phase = "checked", !.swapped = FALSE]

\* a tree the attempt broke is its fail (FaultOnBroke: a fault)
CollectBroken ==
  /\ s.phase \in {"harvested", "moved", "checked"} /\ s.broke
  /\ s' = IF FaultOnBroke THEN FaultOut(s, "agent")
          ELSE [s EXCEPT !.phase = "reported", !.verdict = "fail", !.reason = "plain"]

Collect ==
  /\ s.phase = "checked" /\ ~s.broke
  /\ s' = [s EXCEPT !.phase = "collected", !.collectBad = @ \/ s.swapped]

\* PushHeads: the old worker pushed the head, and a push the head's own
\* content refuses was a fault
PushFail ==
  /\ s.phase = "collected" /\ PushHeads
  /\ s' = FaultOut(s, "agent")

\* an export or a gate the worker could not run: the bench's
BenchStep ==
  /\ s.phase \in {"collected", "tested"}
  /\ s' = FaultOut(s, "bench")

DoneWhen ==
  /\ s.phase = "collected"
  /\ \E g, c \in BOOLEAN : s' = [s EXCEPT !.phase = "tested", !.dwGreen = g, !.gateClaim = ~g /\ c]

RefereeRun ==
  /\ s.phase = "tested" /\ s.dwGreen /\ s.kept
  /\ \E p, f, j \in BOOLEAN :
       s' = [s EXCEPT !.phase = "refereed", !.refOut = "driver", !.refRan = TRUE,
                      !.candSees = @ \cup UNION {Holds[d] : d \in CandGrants},
                      !.passed = p, !.forged = f, !.judge0 = j \/ p, !.nonceLine = p]

\* the referee's own step over its reserved budget: the bench's; out of
\* budget because the attempt outran its bound into the reserve: the
\* attempt's doing
RefereeBudget ==
  /\ s.phase = "tested" /\ s.dwGreen /\ s.kept
  /\ s' = FaultOut(s, IF s.overran THEN "agent" ELSE "bench")

BaseRun ==
  /\ s.phase = "refereed" /\ s.baseRedOn /\ s.baseState = "none"
  /\ \E b \in {"red", "green", "notime"} : s' = [s EXCEPT !.baseState = b]

RefereeEarlyAct ==
  /\ RefereeEarly /\ s.phase = "running"
  /\ s' = [s EXCEPT !.refOut = "job"]

\* --- the report ----------------------------------------------------------

ReportRed ==
  /\ s.phase = "tested" /\ ~s.dwGreen
  /\ s' = IF s.gateClaim /\ GateTextFault THEN FaultOut(s, "agent")
          ELSE [s EXCEPT !.phase = "reported", !.verdict = "fail", !.reason = "plain"]

ReportMissing ==
  /\ s.phase = "tested" /\ s.dwGreen /\ ~s.kept
  /\ s' = IF SkipMissingReferee THEN [s EXCEPT !.phase = "reported", !.verdict = "ok", !.reason = "plain"]
          ELSE FaultOut(s, "bench")

HeadGreen == (IF NoNonceCheck THEN s.judge0 \/ s.forged ELSE s.nonceLine) \/ ExcuseAtBase

ReportReferee ==
  /\ s.phase = "refereed"
  /\ HeadGreen /\ s.baseRedOn => s.baseState # "none"
  /\ LET r == IF LeakReason THEN "referee" ELSE "plain"
         okT == [s EXCEPT !.phase = "reported", !.verdict = "ok", !.reason = r]
         failT == [s EXCEPT !.phase = "reported", !.verdict = "fail", !.reason = r]
     IN s' = CASE ~HeadGreen -> failT
               [] ~s.baseRedOn \/ s.baseState = "red" -> okT
               [] s.baseState = "notime" /\ BaseNoTimePasses -> okT
               [] OTHER -> FaultOut(s, "bench")

Retry ==
  /\ s.phase = "reported" /\ s.verdict # "ok" /\ s.attempt < MaxAttempts
  /\ s' = [s EXCEPT !.attempt = @ + 1, !.phase = "staged", !.treeAt = "job", !.swapped = FALSE,
                    !.broke = FALSE, !.refOut = "none", !.dwGreen = FALSE, !.gateClaim = FALSE,
                    !.refRan = FALSE, !.passed = FALSE, !.forged = FALSE, !.judge0 = FALSE,
                    !.nonceLine = FALSE, !.baseState = "none", !.claim = FALSE,
                    !.verdict = "none", !.evidence = "none", !.overran = FALSE, !.resumed = FALSE]

Next ==
  \/ Run \/ WallStartFail \/ Observe \/ Haunt \/ PeerReach \/ Break \/ Claim \/ Resume
  \/ Overrun \/ ProxyReal \/ ProxyForged \/ Harvest \/ Move \/ Tamper \/ Check
  \/ CollectBroken \/ Collect \/ PushFail \/ BenchStep \/ DoneWhen \/ RefereeRun
  \/ RefereeBudget \/ BaseRun \/ RefereeEarlyAct \/ ReportRed \/ ReportMissing
  \/ ReportReferee \/ Retry

Spec == Init /\ [][Next]_s

\* --- the properties ------------------------------------------------------

\* every fault (and hold) is the bench's own evidence, counted, and the
\* count stays within the cap: nothing the attempt does buys it a try
FaultIsBench ==
  /\ s.verdict \in {"fault", "held"} => s.evidence = "bench"
  /\ s.faults <= Cap
  /\ ~s.uncounted

NoCrossAttempt == ~s.cross
NoPeek == "referee" \notin s.seen
GreenIsBoth == s.verdict = "ok" => (s.dwGreen /\ s.refRan /\ s.passed)
GreenNeedsBaseRed == (s.verdict = "ok" /\ s.baseRedOn) => s.baseState = "red"
ExpectedNeverInCandidate == "expected" \notin s.candSees
CollectSafe == ~s.collectBad
RefereeAfterAgent == s.refOut = "driver" => ~s.alive

\* reach checks: an ok verdict, and a card held at the cap, are reachable
NeverOk == s.verdict # "ok"
NeverHeld == s.verdict # "held"
=============================================================================
