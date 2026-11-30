--------------------------- MODULE TrialIsolation ---------------------------
(***************************************************************************)
(* Trial isolation (2026-11-30; modules/edge/worker/trial.go,              *)
(* trial_users.go, trial_out_linux.go, trial_wall.go, trial_referee.go,    *)
(* health.go, recover.go, proxy.go; modules/card/move.go withdraw;         *)
(* modules/verbs/report.go trialFaultCap; docs/CARD-CONTRACT.md "Trial     *)
(* isolation"). One trial card, its attempts one after another from its   *)
(* pinned base, each in slot 1 under the trial user trial1, while a second *)
(* trial runs beside it in slot 2 under trial2 (the peer, an adversary     *)
(* always present: its reach into slot 1 is what the Peer actions are):    *)
(*                                                                         *)
(*   Run       the full reset of trial1 (nova-trial-reset), then the       *)
(*             agent alive in its wall: the attempt has started;           *)
(*   Harvest   the wall returns; a process of trial1 may outlive it        *)
(*             (survOf) and keep writing its outputs;                      *)
(*   Kill      nova-trial-reset --kill-only trial1: every process of       *)
(*             trial1 gone, before any output is read;                     *)
(*   Copy      the outputs read (openat2 beneath the out directory, each   *)
(*             on its own descriptor) into the worker's own tree; Check    *)
(*             and Collect on that tree; never pushed;                     *)
(*   DoneWhen  green or red on a fresh export;                             *)
(*   Referee   the trusted driver and the candidate's walls, the judge's   *)
(*             nonce line only when every case passed; the base's run      *)
(*             when the stream asks it (opt-in);                           *)
(*   Report    ok or fail, judged on the head; void; a hold.               *)
(*                                                                         *)
(* No fault after the start: from the harness's launch every outcome is    *)
(* the attempt's result on its head (a provider's error, a timeout, an     *)
(* exit, the referee), void when the worker could not judge it (its        *)
(* restart, a withdraw, a late report, a step of its own that failed, an   *)
(* outage its own probe recorded during the run), or a hold for a          *)
(* configuration (a route fault). A void is final for its attempt: never   *)
(* scored, never pushed, never dealt again; the next attempt is the next   *)
(* (attempt + 1). A fault, which deals the same attempt again, exists      *)
(* only before the start, on the worker's evidence (the wall not starting, *)
(* no slot, the snapshot or a toolchain missing), counted, and past Cap    *)
(* the card is held. Only the worker's own probe opens an outage window.   *)
(*                                                                         *)
(* The design's switches are the constants, every one FALSE here; each     *)
(* TRUE is a reversed witness (a cfg on this module) that breaks its       *)
(* invariant:                                                              *)
(*                                                                         *)
(*   NoRetryFromAttempt  ProxyStatusFault, RestartRedeal, WithdrawRedeal,  *)
(*                       AgentFaultHonored, GateTextFault, FaultOnBroke,   *)
(*                       RelaunchOnFault, PushHeads                        *)
(*   FaultIsBench        NoFaultCap (and every one above but the redeals)  *)
(*   VoidOnWorkerEvidence  AttemptOutage                                   *)
(*   NeverPushed         PushOnVoid, PushHeads                             *)
(*   WithinBound         BoundsShared, ResumeFromNow                       *)
(*   NoSurvivorAtStart   SkipReset                                         *)
(*   CollectSafe         ReadBeforeKill (and SkipReset: nothing killed)    *)
(*   NoCrossAttempt      SameUid, SkipLandlockCheck; SamePath and          *)
(*                       SharedShm (each with SkipReset)                   *)
(*   NoPeek              RefereeEarly, LeakReason                          *)
(*   GreenIsBoth         ExcuseAtBase, NoNonceCheck, SkipMissingReferee    *)
(*   GreenNeedsBaseRed   BaseNoTimePasses                                  *)
(*   ExpectedNeverInCandidate  CandidateInDriver                           *)
(*                                                                         *)
(* The defences are layered: the reset before and the kill-only after each *)
(* wall leave no survivor, and a fresh path and the closed /dev/shm hold  *)
(* even without them; so SamePath and SharedShm break NoCrossAttempt only *)
(* with the reset gone too (their cfgs set SkipReset, which alone breaks  *)
(* NoSurvivorAtStart and CollectSafe but not NoCrossAttempt). The outputs *)
(* are always copied out of the out directory (a collect in place, the    *)
(* old CollectInPlace switch, is no longer a design choice: with the kill *)
(* first nothing could write it, without the kill ReadBeforeKill's race   *)
(* is the same one). Yama's ptrace_scope is                                *)
(* still probed, but with the peer under another uid (and Landlock's own   *)
(* ptrace restriction) no reach in this model needs it, so it has no       *)
(* witness here; Landlock's scoping does (abstract sockets cross uids).    *)
(*                                                                         *)
(* Reach checks: NeverOk, NeverHeld (a card held at the cap), NeverVoid.   *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS MaxAttempts, Cap,
          RefereeEarly, LeakReason, ExcuseAtBase, NoNonceCheck, SkipMissingReferee,
          CandidateInDriver, SamePath, SharedShm, SkipLandlockCheck,
          FaultOnBroke, AgentFaultHonored, GateTextFault, BaseNoTimePasses,
          RelaunchOnFault, BoundsShared, ResumeFromNow, PushHeads, NoFaultCap,
          ProxyStatusFault, RestartRedeal, WithdrawRedeal, AttemptOutage, PushOnVoid,
          ReadBeforeKill, SkipReset, SameUid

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

\* the phases from the start to the report: the attempt has started in each
Started == {"running", "harvested", "copying", "moved", "checked", "collected", "tested", "refereed"}
Phases == Started \cup {"staged", "reported", "held"}

Init ==
  \E kept, baseRedOn, scoped, ptraceClosed \in BOOLEAN :
    s = [phase |-> "staged", attempt |-> 1, alive |-> FALSE, survOf |-> {}, killed |-> FALSE,
         seen |-> {}, treeAt |-> "job", lateWrite |-> FALSE,
         collectBad |-> FALSE, broke |-> FALSE, refOut |-> "none", dwGreen |-> FALSE,
         gateClaim |-> FALSE, kept |-> kept, refRan |-> FALSE, passed |-> FALSE,
         forged |-> FALSE, judge0 |-> FALSE, nonceLine |-> FALSE, candSees |-> {},
         baseRedOn |-> baseRedOn, baseState |-> "none", claim |-> FALSE, verdict |-> "none",
         why |-> "none", reason |-> "none", shm |-> FALSE, cross |-> FALSE,
         faultAt |-> "none", faults |-> 0, uncounted |-> FALSE, overran |-> FALSE,
         resumed |-> FALSE, scoped |-> scoped, ptraceClosed |-> ptraceClosed,
         window |-> {}, runWindow |-> {}, pushed |-> FALSE, freeAfterStart |-> FALSE,
         survAtStart |-> FALSE]

TypeOK ==
  /\ s.phase \in Phases /\ s.attempt \in 1..MaxAttempts /\ s.faults \in 0..(Cap + 1)
  /\ s.verdict \in {"none", "ok", "fail", "fault", "held", "void", "released"}
  /\ s.faultAt \in {"none", "pre", "post"}
  /\ s.baseState \in {"none", "red", "green", "notime"}
  /\ s.candSees \subseteq {"request", "expected", "code"}
  /\ s.window \subseteq {"probe", "attempt"} /\ s.runWindow \subseteq {"probe", "attempt"}

\* the kernel as the probe requires it (trial_wall.go trialSandbox_internal)
KernelOK == s.scoped \/ SkipLandlockCheck

\* a fault: counted, and past the cap the card is held for the coordinator
\* (a route fault naming every fault); at says whether the attempt had
\* started
FaultOut(t, at) ==
  IF t.faults >= Cap /\ ~NoFaultCap
    THEN [t EXCEPT !.phase = "held", !.verdict = "held", !.why = "cap", !.faultAt = at,
                   !.reason = "plain", !.alive = FALSE]
    ELSE [t EXCEPT !.phase = "reported", !.verdict = "fault", !.faultAt = at, !.reason = "plain",
                   !.faults = @ + 1, !.alive = FALSE]

\* the attempt's end the worker could not judge: final, never scored
VoidOut(t, why) == [t EXCEPT !.phase = "reported", !.verdict = "void", !.why = why,
                             !.reason = "plain", !.alive = FALSE]

\* a configuration's route fault (trial-config): the card held, no deal
ConfigHold(t) == [t EXCEPT !.phase = "held", !.verdict = "held", !.why = "config",
                           !.reason = "plain", !.alive = FALSE]

\* the attempt's result on its head (ok or fail): void when the run
\* overlapped an outage window (trialFinal_internal)
Judged(t, v) ==
  IF t.runWindow # {} THEN VoidOut(t, "outage")
  ELSE [t EXCEPT !.phase = "reported", !.verdict = v, !.reason = IF LeakReason THEN "referee" ELSE "plain"]

Visible ==
  (IF s.treeAt = "job" THEN {"tree"} ELSE {})
    \cup (IF s.reason # "none" THEN {"report"} ELSE {})
    \cup (IF s.refOut = "job" \/ s.reason = "referee" THEN {"referee"} ELSE {})

\* --- before the start: the only faults -----------------------------------

\* the full reset, then the wall: the attempt starts
Run ==
  /\ s.phase = "staged" /\ KernelOK
  /\ LET surv == IF SkipReset THEN s.survOf ELSE {}
     IN s' = [s EXCEPT !.phase = "running", !.alive = TRUE, !.treeAt = "job", !.killed = FALSE,
                       !.survOf = surv, !.survAtStart = @ \/ surv # {},
                       !.runWindow = s.window]

\* the wall cannot start, no slot, the snapshot or a toolchain missing: the
\* worker's evidence, before the start
PreStartFault ==
  /\ s.phase = "staged" /\ s.faults <= Cap
  /\ s' = FaultOut(s, "pre")

\* --- the provider: only the worker's own probe opens a window ------------

ProbeDown == "probe" \notin s.window /\ s' = [s EXCEPT !.window = @ \cup {"probe"},
                 !.runWindow = IF s.phase \in Started THEN @ \cup {"probe"} ELSE @]
ProbeUp == "probe" \in s.window /\ s' = [s EXCEPT !.window = @ \ {"probe"}]

\* the provider refuses the attempt's own request at its proxy: logged, the
\* attempt goes on (its outcome stays its head's). ProxyStatusFault: a
\* fault; RelaunchOnFault: the harness launched again in the same attempt;
\* AttemptOutage: the status opens an outage window
ProxyStatus ==
  /\ s.phase = "running"
  /\ s' = CASE ProxyStatusFault -> FaultOut(s, "post")
            [] RelaunchOnFault -> [s EXCEPT !.uncounted = TRUE]
            [] AttemptOutage -> [s EXCEPT !.window = @ \cup {"attempt"}, !.runWindow = @ \cup {"attempt"}]
            [] OTHER -> s

\* --- the wall, the agent, its survivors and the peer ---------------------

Observe ==
  /\ s.alive \/ s.survOf # {}
  /\ s' = [s EXCEPT !.seen = @ \cup Visible, !.cross = @ \/ (s.alive /\ s.shm /\ SharedShm)]

\* an earlier attempt's survivor while a later one runs: the shared
\* /dev/shm, and the later tree when it is at the same path
Haunt ==
  /\ s.phase = "running" /\ \E a \in s.survOf : a < s.attempt
  /\ s' = [s EXCEPT !.shm = @ \/ SharedShm,
                    !.cross = @ \/ \E a \in s.survOf : a < s.attempt /\ PathOf(a) = PathOf(s.attempt)]

\* the peer trial (slot 2) reaches this one: by an abstract socket where
\* the kernel does not scope them (any uid); by its files, /proc environ
\* (the run's proxy token) and signals only under the same uid
PeerReach ==
  /\ s.alive /\ (~s.scoped \/ SameUid)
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

\* the wall returns; a claim (its words, exit 125, a timeout) is a fault
\* only when honoured
Harvest ==
  /\ s.phase = "running"
  /\ \E sv \in BOOLEAN :
       LET t == [s EXCEPT !.phase = "harvested", !.alive = FALSE,
                          !.survOf = IF sv THEN @ \cup {s.attempt} ELSE @]
       IN s' = IF s.claim /\ AgentFaultHonored THEN FaultOut(t, "post") ELSE t

\* nova-trial-reset --kill-only: every process of trial1 gone (SkipReset:
\* nothing killed)
Kill ==
  /\ s.phase \in {"harvested", "copying", "moved"} /\ ~s.killed
  /\ s' = [s EXCEPT !.killed = TRUE, !.survOf = IF SkipReset THEN @ ELSE {}]

\* the outputs read beneath the out directory: only after the kill
\* (ReadBeforeKill: while a survivor may still write)
CopyStart ==
  /\ s.phase = "harvested" /\ (s.killed \/ ReadBeforeKill)
  /\ s' = [s EXCEPT !.phase = "copying"]

CopyDone ==
  /\ s.phase = "copying"
  /\ s' = [s EXCEPT !.phase = "moved", !.treeAt = "worker"]

\* a survivor of this attempt writes past its bound: into the outputs as
\* they are read
Tamper ==
  /\ s.attempt \in s.survOf /\ s.phase = "copying"
  /\ s' = [s EXCEPT !.lateWrite = TRUE]

Check ==
  /\ s.phase = "moved" /\ s.killed
  /\ s' = [s EXCEPT !.phase = "checked"]

\* a tree the attempt broke is its fail (FaultOnBroke: a fault)
CollectBroken ==
  /\ s.phase \in {"moved", "checked"} /\ s.broke
  /\ s' = IF FaultOnBroke THEN FaultOut(s, "post") ELSE Judged(s, "fail")

Collect ==
  /\ s.phase = "checked" /\ ~s.broke
  /\ s' = [s EXCEPT !.phase = "collected", !.collectBad = @ \/ s.lateWrite]

\* PushHeads: the old worker pushed the head, and a push the head's own
\* content refuses was a fault
PushFail ==
  /\ s.phase = "collected" /\ PushHeads
  /\ s' = FaultOut([s EXCEPT !.pushed = TRUE], "post")

\* an export or a gate the worker could not run, after the start: void
BenchStep ==
  /\ s.phase \in {"collected", "tested"}
  /\ s' = VoidOut(s, "bench")

DoneWhen ==
  /\ s.phase = "collected"
  /\ \E g, c \in BOOLEAN : s' = [s EXCEPT !.phase = "tested", !.dwGreen = g, !.gateClaim = ~g /\ c]

RefereeRun ==
  /\ s.phase = "tested" /\ s.dwGreen /\ s.kept
  /\ \E p, f, j \in BOOLEAN :
       s' = [s EXCEPT !.phase = "refereed", !.refOut = "driver", !.refRan = TRUE,
                      !.candSees = @ \cup UNION {Holds[d] : d \in CandGrants},
                      !.passed = p, !.forged = f, !.judge0 = j \/ p, !.nonceLine = p]

\* the referee's own step over its reserved budget: void (the attempt's
\* overrun into the reserve is WithinBound's to forbid)
RefereeBudget ==
  /\ s.phase = "tested" /\ s.dwGreen /\ s.kept
  /\ s' = VoidOut(s, "bench")

BaseRun ==
  /\ s.phase = "refereed" /\ s.baseRedOn /\ s.baseState = "none"
  /\ \E b \in {"red", "green", "notime"} : s' = [s EXCEPT !.baseState = b]

RefereeEarlyAct ==
  /\ RefereeEarly /\ s.phase = "running"
  /\ s' = [s EXCEPT !.refOut = "job"]

\* --- the worker's restart, a withdraw, a late report ---------------------

\* the worker restarts, or the coordinator withdraws the card, with the
\* attempt started: void (RestartRedeal, WithdrawRedeal: given back to be
\* dealt again in the same attempt). Before the start a restart gives the
\* card back with nothing spent, which buys the attempt nothing.
Restart ==
  /\ s.phase \in Started
  /\ s' = IF RestartRedeal THEN [s EXCEPT !.phase = "reported", !.verdict = "released", !.alive = FALSE]
          ELSE VoidOut(s, "restart")

Withdraw ==
  /\ s.phase \in Started
  /\ s' = IF WithdrawRedeal THEN [s EXCEPT !.phase = "reported", !.verdict = "released", !.alive = FALSE]
          ELSE VoidOut(s, "withdraw")

Late ==
  /\ s.phase \in Started \ {"running"}
  /\ s' = VoidOut(s, "late")

\* a void's partial push (harvestPartialPush): PushOnVoid
VoidPush ==
  /\ s.verdict = "void" /\ PushOnVoid /\ ~s.pushed
  /\ s' = [s EXCEPT !.pushed = TRUE]

\* --- the report ----------------------------------------------------------

ReportRed ==
  /\ s.phase = "tested" /\ ~s.dwGreen
  /\ s' = IF s.gateClaim /\ GateTextFault THEN FaultOut(s, "post") ELSE Judged(s, "fail")

\* a referee the receipt named and the bench lacks: a configuration's
ReportMissing ==
  /\ s.phase = "tested" /\ s.dwGreen /\ ~s.kept
  /\ s' = IF SkipMissingReferee THEN Judged(s, "ok") ELSE ConfigHold(s)

HeadGreen == (IF NoNonceCheck THEN s.judge0 \/ s.forged ELSE s.nonceLine) \/ ExcuseAtBase

ReportReferee ==
  /\ s.phase = "refereed"
  /\ HeadGreen /\ s.baseRedOn => s.baseState # "none"
  /\ s' = CASE ~HeadGreen -> Judged(s, "fail")
            [] ~s.baseRedOn \/ s.baseState = "red" -> Judged(s, "ok")
            [] s.baseState = "notime" /\ BaseNoTimePasses -> Judged(s, "ok")
            [] s.baseState = "notime" -> VoidOut(s, "bench")
            [] OTHER -> ConfigHold(s)

\* the next deal: a fault or a give-back deals the same attempt again; a
\* fail or a void is spent, the next attempt dealt
Retry ==
  /\ s.phase = "reported" /\ s.verdict \in {"fail", "void", "fault", "released"}
  /\ LET same == s.verdict \in {"fault", "released"}
     IN /\ same \/ s.attempt < MaxAttempts
        /\ s' = [s EXCEPT !.attempt = IF same THEN @ ELSE @ + 1,
                    !.freeAfterStart = @ \/ (same /\ s.faultAt # "pre"),
                    !.phase = "staged", !.treeAt = "job", !.lateWrite = FALSE,
                    !.broke = FALSE, !.refOut = "none", !.dwGreen = FALSE, !.gateClaim = FALSE,
                    !.refRan = FALSE, !.passed = FALSE, !.forged = FALSE, !.judge0 = FALSE,
                    !.nonceLine = FALSE, !.baseState = "none", !.claim = FALSE,
                    !.verdict = "none", !.why = "none", !.faultAt = "none", !.overran = FALSE,
                    !.resumed = FALSE, !.killed = FALSE, !.runWindow = {}]

Next ==
  \/ Run \/ PreStartFault \/ ProbeDown \/ ProbeUp \/ ProxyStatus \/ Observe \/ Haunt
  \/ PeerReach \/ Break \/ Claim \/ Resume \/ Overrun \/ Harvest \/ Kill \/ CopyStart
  \/ CopyDone \/ Tamper \/ Check \/ CollectBroken \/ Collect \/ PushFail \/ BenchStep
  \/ DoneWhen \/ RefereeRun \/ RefereeBudget \/ BaseRun \/ RefereeEarlyAct \/ Restart
  \/ Withdraw \/ Late \/ VoidPush \/ ReportRed \/ ReportMissing \/ ReportReferee \/ Retry

Spec == Init /\ [][Next]_s

\* --- the properties ------------------------------------------------------

\* nothing after the start deals the same attempt again or launches its
\* harness again: the attempt's outcome is its own, spent
NoRetryFromAttempt == ~s.freeAfterStart /\ ~s.uncounted

\* every fault happened before the start, on the worker's evidence, counted
\* within the cap; a hold at the cap likewise
FaultIsBench ==
  /\ s.verdict = "fault" => s.faultAt = "pre"
  /\ (s.verdict = "held" /\ s.why = "cap") => s.faultAt = "pre"
  /\ s.faults <= Cap
  /\ ~s.uncounted

\* an outage void needs the worker's own probe's window over the run
VoidOnWorkerEvidence == (s.verdict = "void" /\ s.why = "outage") => "probe" \in s.runWindow

NeverPushed == ~s.pushed
WithinBound == ~s.overran
NoSurvivorAtStart == ~s.survAtStart
NoCrossAttempt == ~s.cross
NoPeek == "referee" \notin s.seen
GreenIsBoth == s.verdict = "ok" => (s.dwGreen /\ s.refRan /\ s.passed)
GreenNeedsBaseRed == (s.verdict = "ok" /\ s.baseRedOn) => s.baseState = "red"
ExpectedNeverInCandidate == "expected" \notin s.candSees
CollectSafe == ~s.collectBad
RefereeAfterAgent == s.refOut = "driver" => ~s.alive

\* reach checks: an ok verdict, a card held at the cap, a void
NeverOk == s.verdict # "ok"
NeverHeld == ~(s.verdict = "held" /\ s.why = "cap")
NeverVoid == s.verdict # "void"
=============================================================================
