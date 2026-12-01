--------------------------- MODULE TrialIsolation ---------------------------
(***************************************************************************)
(* Trial isolation (2026-11-30; modules/edge/worker/trial.go,              *)
(* trial_users.go, trial_out_linux.go, trial_wall.go, trial_referee.go,    *)
(* health.go, recover.go, proxy.go; modules/card/move.go withdraw;         *)
(* modules/verbs/report.go trialFaultCap, trial.go invalidate;             *)
(* docs/CARD-CONTRACT.md "Trial isolation"). One trial card, its attempts  *)
(* one after another from its pinned base, each in slot 1 under the trial  *)
(* user trial1, while a second trial runs beside it in slot 2 under trial2 *)
(* (the peer, an adversary always present: its reach into slot 1 is what   *)
(* the Peer actions are):                                                  *)
(*                                                                         *)
(*   Stage     before the start: the referee kept, its base run red (when  *)
(*             the stream asks it), the provider up at the worker's gate;  *)
(*             a configuration's error holds the card, the bench's is a    *)
(*             fault, counted;                                             *)
(*   Run       the full reset of trial1 (nova-trial-reset), then the       *)
(*             agent alive in its wall: the attempt has started;           *)
(*   Harvest   the wall returns; a process of trial1 may outlive it        *)
(*             (survOf) and keep writing its outputs;                      *)
(*   Kill      nova-trial-reset --kill trial1: every process of            *)
(*             trial1 gone, before any output is read;                     *)
(*   Copy      the outputs read (openat2 beneath the out directory, each   *)
(*             on its own descriptor) into the worker's own tree; Check    *)
(*             and Collect on that tree; never pushed;                     *)
(*   DoneWhen  green or red on a fresh export;                             *)
(*   Referee   the trusted driver and the candidate's walls, the judge's   *)
(*             nonce line only when every case passed;                     *)
(*   Report    ok or fail, on the head the attempt left.                   *)
(*                                                                         *)
(* Every started attempt is scored (Glenn, 2026-11-30: "OK let's do it"):  *)
(* from the harness's launch the outcome is ok or fail on the head (a      *)
(* provider's error, an outage, a step of the worker's own failing, an     *)
(* exhausted budget, a restart, a withdraw, a late report), a fail when    *)
(* nothing scoreable exists. No void, no fault, no hold after the start.   *)
(* A fault, which deals the same attempt again, exists only before the     *)
(* start, counted, and past Cap the card is held. The only exclusion from  *)
(* scoring is the operator's Invalidate (nova-sprint trial invalidate),    *)
(* which never deals anything again. The worker's provider gate only keeps *)
(* a card from starting.                                                   *)
(*                                                                         *)
(* The design's switches are the constants, every one FALSE here; each     *)
(* TRUE is a reversed witness (a cfg on this module) that breaks its       *)
(* invariant:                                                              *)
(*                                                                         *)
(*   NoRetryFromAttempt  AttemptVoid, ProbeVoid, RestartRedeal,            *)
(*                       WithdrawRedeal, ProxyStatusFault, RelaunchOnFault,*)
(*                       AgentFaultHonored, GateTextFault, FaultOnBroke,   *)
(*                       NoCursorFence, CursorEarly                        *)
(*   ModelFixed          EscalateTrial, ProxyAnyModel, ForwardRaw          *)
(*   ExclusionByStart    KeyOnScore                                        *)
(*   FailOnlyStarted     KeyOnAck                                          *)
(*   HeadKeptOnRestart   HoldsWithdrawUnhooked                             *)
(*   FaultIsBench        NoFaultCap, PostStartHold                         *)
(*   NeverPushed         PushHeads                                         *)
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
(* The defences are layered: the reset before and the kill after each      *)
(* wall leave no survivor, and a fresh path and the closed /dev/shm hold  *)
(* even without them; so SamePath and SharedShm break NoCrossAttempt only *)
(* with the reset gone too (their cfgs set SkipReset, which alone breaks  *)
(* NoSurvivorAtStart and CollectSafe but not NoCrossAttempt). Yama's       *)
(* ptrace_scope is still probed, but with the peer under another uid (and  *)
(* Landlock's own ptrace restriction) no reach in this model needs it, so  *)
(* it has no witness here; Landlock's scoping does (abstract sockets cross *)
(* uids).                                                                  *)
(*                                                                         *)
(* The start is store-visible: the worker writes the trial-start cursor     *)
(* just before the harness (Run sets marked); a withdraw before it gives   *)
(* the card back with nothing spent, after it scores a fail. A worker's    *)
(* restart (Unhook, the run's tick, Rehook) is in every configuration, so  *)
(* NoRetryFromAttempt is earned on the real paths, not only the switches.  *)
(*                                                                         *)
(* Reach checks: NeverOk, NeverHeld (a card held at the cap),              *)
(* NeverExcluded (the operator's invalidation), NeverWithdrawn,            *)
(* NeverOkAfterRestart (a restarted worker's collected head scored ok).    *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS MaxAttempts, Cap,
          RefereeEarly, LeakReason, ExcuseAtBase, NoNonceCheck, SkipMissingReferee,
          CandidateInDriver, SamePath, SharedShm, SkipLandlockCheck,
          FaultOnBroke, AgentFaultHonored, GateTextFault, BaseNoTimePasses,
          RelaunchOnFault, BoundsShared, ResumeFromNow, PushHeads, NoFaultCap,
          ProxyStatusFault, RestartRedeal, WithdrawRedeal, AttemptVoid, ProbeVoid,
          PostStartHold, ReadBeforeKill, SkipReset, SameUid,
          KeyOnAck, HoldsWithdrawUnhooked, EscalateTrial, ProxyAnyModel, KeyOnScore,
          ForwardRaw, NoCursorFence, CursorEarly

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
\* the phases with the head collected (a restart scores on it)
Collected == {"collected", "tested", "refereed"}
Phases == Started \cup {"staged", "marked", "reported", "held"}

Init ==
  \E kept, baseRedOn, scoped \in BOOLEAN :
    s = [phase |-> "staged", attempt |-> 1, alive |-> FALSE, survOf |-> {}, killed |-> FALSE,
         seen |-> {}, treeAt |-> "job", lateWrite |-> FALSE, collectBad |-> FALSE,
         broke |-> FALSE, refOut |-> "none", dwGreen |-> FALSE, gateClaim |-> FALSE,
         kept |-> kept, refRan |-> FALSE, passed |-> FALSE, forged |-> FALSE,
         judge0 |-> FALSE, nonceLine |-> FALSE, candSees |-> {}, baseRedOn |-> baseRedOn,
         baseState |-> "none", claim |-> FALSE, verdict |-> "none", why |-> "none",
         reason |-> "none", shm |-> FALSE, cross |-> FALSE, faultAt |-> "none",
         faults |-> 0, uncounted |-> FALSE, overran |-> FALSE, resumed |-> FALSE,
         scoped |-> scoped, down |-> FALSE, pushed |-> FALSE, freeAfterStart |-> FALSE,
         survAtStart |-> FALSE, excl |-> {}, withdrawn |-> FALSE, heldAfterStart |-> FALSE,
         marked |-> FALSE, hooked |-> TRUE, model |-> "card", usedOther |-> FALSE,
         startIn |-> FALSE, scoreIn |-> FALSE, badExcl |-> FALSE, lostHead |-> FALSE,
         failUnstarted |-> FALSE, everUnhooked |-> FALSE]

TypeOK ==
  /\ s.phase \in Phases /\ s.attempt \in 1..MaxAttempts /\ s.faults \in 0..(Cap + 1)
  /\ s.verdict \in {"none", "ok", "fail", "fault", "held", "released"}
  /\ s.faultAt \in {"none", "pre", "post"}
  /\ s.baseState \in {"none", "red", "green", "notime"}
  /\ s.candSees \subseteq {"request", "expected", "code"}
  /\ s.excl \subseteq {"operator", "attempt", "probe"}

\* the kernel as the probe requires it (trial_wall.go trialSandbox_internal)
KernelOK == s.scoped \/ SkipLandlockCheck

\* a fault: counted, and past the cap the card is held for the coordinator
\* (a route fault naming every fault); at says whether the attempt had
\* started
FaultOut(t, at) ==
  IF t.faults >= Cap /\ ~NoFaultCap
    THEN [t EXCEPT !.phase = "held", !.verdict = "held", !.why = "cap", !.faultAt = at,
                   !.reason = "plain", !.alive = FALSE, !.heldAfterStart = @ \/ at = "post"]
    ELSE [t EXCEPT !.phase = "reported", !.verdict = "fault", !.faultAt = at, !.reason = "plain",
                   !.faults = @ + 1, !.alive = FALSE]

\* the attempt scored on its head: v ok or fail (fail: nothing scoreable)
Scored(t, v) == [t EXCEPT !.phase = "reported", !.verdict = v, !.alive = FALSE,
                          !.reason = IF LeakReason THEN "referee" ELSE "plain",
                          !.failUnstarted = @ \/ (v = "fail" /\ ~t.marked)]

\* a configuration's route fault (trial-config): the card held, no deal;
\* only before the start (PostStartHold: after it too)
ConfigHold(t) == [t EXCEPT !.phase = "held", !.verdict = "held", !.why = "config",
                           !.reason = "plain", !.alive = FALSE,
                           !.heldAfterStart = @ \/ t.phase \in Started]

\* a void the design does not have: the attempt excluded from scoring by
\* src, never the operator
VoidOut(t, src) == [t EXCEPT !.phase = "reported", !.verdict = "fail", !.excl = @ \cup {src},
                             !.reason = "plain", !.alive = FALSE]

Visible ==
  (IF s.treeAt = "job" THEN {"tree"} ELSE {})
    \cup (IF s.reason # "none" THEN {"report"} ELSE {})
    \cup (IF s.refOut = "job" \/ s.reason = "referee" THEN {"referee"} ELSE {})

\* --- before the start: the only faults and holds ---------------------------

\* a referee the receipt named and the bench lacks: a configuration's, at
\* staging (SkipMissingReferee: the attempt runs and passes without it)
StageMissingReferee ==
  /\ s.phase = "staged" /\ ~s.kept /\ ~SkipMissingReferee
  /\ s' = ConfigHold(s)

\* the referee at the untouched base, when the stream asks it: red lets
\* the attempt start; green is a configuration's; out of time the bench's
StageBase ==
  /\ s.phase = "staged" /\ s.baseRedOn /\ s.baseState = "none" /\ s.kept
  /\ \E b \in {"red", "green", "notime"} :
       s' = CASE b = "green" -> ConfigHold([s EXCEPT !.baseState = b])
              [] b = "notime" /\ ~BaseNoTimePasses -> FaultOut([s EXCEPT !.baseState = "none"], "pre")
              [] OTHER -> [s EXCEPT !.baseState = b]

StageReady ==
  /\ s.kept \/ SkipMissingReferee
  /\ ~s.baseRedOn \/ s.baseState = "red" \/ (BaseNoTimePasses /\ s.baseState = "notime")

\* the full reset, then the wall: the attempt starts, never while the
\* worker's gate has the provider down
\* every pre-start check passed (the harness, the reads, the PATH, the
\* probe, the slot, the reset, the copy-in): the record's start, then the
\* store's trial-start cursor, at the last instant before the exec
\* (CursorEarly: the cursor before the checks, a check then failing as a
\* fault after the store's start)
MarkStart ==
  /\ s.phase = "staged" /\ KernelOK /\ StageReady /\ ~s.down
  /\ \E inWin \in BOOLEAN :
       s' = [s EXCEPT !.phase = "marked", !.marked = TRUE, !.startIn = inWin]

\* a pre-start check failing after an early cursor (CursorEarly): a fault
\* re-dealt with the store's start written
LateCheckFault ==
  /\ s.phase = "marked" /\ CursorEarly /\ s.faults <= Cap
  /\ s' = FaultOut([s EXCEPT !.faultAt = "post"], "post")

\* the exec: the wall's command runs
Run ==
  /\ s.phase = "marked"
  /\ LET surv == IF SkipReset THEN s.survOf ELSE {}
     IN s' = [s EXCEPT !.phase = "running", !.alive = TRUE, !.treeAt = "job", !.killed = FALSE,
                       !.survOf = surv, !.survAtStart = @ \/ surv # {}]

\* the wall cannot start, no slot, the snapshot or a toolchain missing, too
\* little disk: the worker's evidence, before the start
PreStartFault ==
  /\ s.phase = "staged" /\ s.faults <= Cap
  /\ s' = FaultOut(s, "pre")

\* --- the provider: the worker's gate only keeps a card from starting -------

\* the worker's gate (its own health key's probe, or failures it saw)
\* finds the provider down or up. ProbeVoid: a started attempt during it is
\* excluded from scoring
GateDown ==
  /\ ~s.down
  /\ s' = IF ProbeVoid /\ s.phase \in Started THEN VoidOut([s EXCEPT !.down = TRUE], "probe")
          ELSE [s EXCEPT !.down = TRUE]
GateUp == s.down /\ s' = [s EXCEPT !.down = FALSE]

\* the provider refuses the attempt's own request at its proxy: the attempt
\* goes on, its outcome its head's. ProxyStatusFault: a fault;
\* RelaunchOnFault: the harness launched again in the same attempt;
\* AttemptVoid: the attempt's doing excludes it from scoring
ProxyStatus ==
  /\ s.phase = "running"
  /\ s' = CASE ProxyStatusFault -> FaultOut(s, "post")
            [] RelaunchOnFault -> [s EXCEPT !.uncounted = TRUE]
            [] AttemptVoid -> VoidOut(s, "attempt")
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

\* nova-trial-reset --kill: every process of trial1 gone (SkipReset:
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

\* a survivor of this attempt writes past its bound into the outputs as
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
  /\ s' = IF FaultOnBroke THEN FaultOut(s, "post") ELSE Scored(s, "fail")

Collect ==
  /\ s.phase = "checked" /\ ~s.broke
  /\ s' = [s EXCEPT !.phase = "collected", !.collectBad = @ \/ s.lateWrite]

\* PushHeads: the old worker pushed the head, and a push the head's own
\* content refuses was a fault
PushFail ==
  /\ s.phase = "collected" /\ PushHeads
  /\ s' = FaultOut([s EXCEPT !.pushed = TRUE], "post")

\* a step of the worker's own after the start that fails (an export, the
\* copy, a gate, the referee or its judge, a budget gone): nothing
\* scoreable, a fail (PostStartHold: a configuration's hold instead)
BenchStep ==
  /\ s.phase \in Started \ {"running"}
  /\ s' = IF PostStartHold THEN ConfigHold(s) ELSE Scored(s, "fail")

DoneWhen ==
  /\ s.phase = "collected"
  /\ \E g, c \in BOOLEAN : s' = [s EXCEPT !.phase = "tested", !.dwGreen = g, !.gateClaim = ~g /\ c]

RefereeRun ==
  /\ s.phase = "tested" /\ s.dwGreen /\ s.kept
  /\ \E p, f, j \in BOOLEAN :
       s' = [s EXCEPT !.phase = "refereed", !.refOut = "driver", !.refRan = TRUE,
                      !.candSees = @ \cup UNION {Holds[d] : d \in CandGrants},
                      !.passed = p, !.forged = f, !.judge0 = j \/ p, !.nonceLine = p]

RefereeEarlyAct ==
  /\ RefereeEarly /\ s.phase = "running"
  /\ s' = [s EXCEPT !.refOut = "job"]

\* --- the worker's restart, a withdraw, a late report ---------------------

\* the worker restarts with the attempt started: judged on the head it
\* collected (the judging goes on), a fail when none was (RestartRedeal:
\* given back to be dealt again in the same attempt). Before the start a
\* restart gives the card back with nothing spent.
Restart ==
  /\ s.phase \in (Started \cup {"marked"}) \ Collected /\ s.hooked
  /\ s' = IF RestartRedeal THEN [s EXCEPT !.phase = "reported", !.verdict = "released", !.alive = FALSE]
          ELSE Scored(s, "fail")

\* the coordinator withdraws the card, its deadline passes with no report
\* (late), or its row is silent or gone: keyed on the trial-start cursor
\* (the store-visible start the worker writes just before the harness),
\* the started attempt fails with the note (WithdrawRedeal: given back to be
\* dealt again in the same attempt)
Withdraw ==
  /\ s.phase \in Started \cup {"marked"}
  /\ s' = IF WithdrawRedeal THEN [s EXCEPT !.phase = "reported", !.verdict = "released", !.alive = FALSE]
          ELSE [Scored(s, "fail") EXCEPT !.withdrawn = TRUE]

\* the same withdraw before the trial-start cursor (taken and acknowledged,
\* not started): given back with nothing spent (KeyOnAck: keyed on the
\* take's acknowledgement, a fail for an attempt that never started)
\* a give-back planned before the cursor and committed after it: refused
\* by its fence on the cursor's absence (NoCursorFence: no fence, the
\* started attempt given back free, its run going on)
StaleGiveBack ==
  /\ s.phase \in Started \cup {"marked"} /\ NoCursorFence
  /\ s' = [s EXCEPT !.phase = "reported", !.verdict = "released", !.alive = FALSE]

WithdrawUnstarted ==
  /\ s.phase = "staged" /\ s.attempt \in 1..MaxAttempts
  /\ s' = IF KeyOnAck THEN [Scored(s, "fail") EXCEPT !.withdrawn = TRUE]
          ELSE [s EXCEPT !.phase = "reported", !.verdict = "released", !.faultAt = "pre"]

\* the worker restarts: its row unhooks (its own unhook) and hooks in
\* again; the run's tick between leaves a started trial attempt in its
\* hand when the only cause is the unhook (HoldsWithdrawUnhooked: it
\* withdraws it, a fail, the collected head never scored)
Unhook == s.hooked /\ s.phase \in Started /\ s' = [s EXCEPT !.hooked = FALSE, !.alive = FALSE, !.everUnhooked = TRUE]
Rehook == ~s.hooked /\ s' = [s EXCEPT !.hooked = TRUE]
TickUnhooked ==
  /\ ~s.hooked /\ s.phase \in Started /\ HoldsWithdrawUnhooked
  /\ s' = [Scored(s, "fail") EXCEPT !.withdrawn = TRUE, !.lostHead = s.phase \in Collected]

\* the model and capabilities a trial attempt's requests reach: its run's
\* proxy builds each upstream request itself, a function of the card (its
\* route, its model) and the allowed fields of the attempt's body, with a
\* fixed set of headers (ProxyAnyModel: another model through it;
\* ForwardRaw: the attempt's raw body and headers forwarded, a server-side
\* tool, a beta header or n choices with them)
ProxyOther ==
  /\ s.alive /\ (ProxyAnyModel \/ ForwardRaw) /\ ~s.usedOther
  /\ s' = [s EXCEPT !.usedOther = TRUE]

\* --- the report ----------------------------------------------------------

ReportRed ==
  /\ s.phase = "tested" /\ ~s.dwGreen
  /\ s' = IF s.gateClaim /\ GateTextFault THEN FaultOut(s, "post") ELSE Scored(s, "fail")

\* green DONE-WHENs with no referee kept (only SkipMissingReferee lets it
\* start): ok
ReportNoReferee ==
  /\ s.phase = "tested" /\ s.dwGreen /\ ~s.kept
  /\ s' = Scored(s, "ok")

HeadGreen == (IF NoNonceCheck THEN s.judge0 \/ s.forged ELSE s.nonceLine) \/ ExcuseAtBase

ReportReferee ==
  /\ s.phase = "refereed"
  /\ s' = Scored(s, IF HeadGreen THEN "ok" ELSE "fail")

\* --- the operator --------------------------------------------------------

\* nova-sprint trial invalidate: the coordinator excludes a reported
\* attempt (a window of them) from scoring; nothing is dealt again
\* the operator's window covers the attempt by its start (the trial-start
\* cursor's time), never by when its score was recorded, which the attempt
\* can move (KeyOnScore: by the record's time)
Invalidate ==
  /\ s.phase = "reported" /\ s.verdict \in {"ok", "fail"} /\ "operator" \notin s.excl
  /\ \E scoreIn \in BOOLEAN :
       /\ IF KeyOnScore THEN scoreIn ELSE s.startIn
       /\ s' = [s EXCEPT !.excl = @ \cup {"operator"}, !.badExcl = @ \/ ~s.startIn]

\* the next deal: a fault or a give-back deals the same attempt again; a
\* scored attempt is spent, the next attempt dealt
Retry ==
  /\ s.phase = "reported" /\ s.verdict \in {"fail", "fault", "released"}
  /\ LET same == s.verdict \in {"fault", "released"}
     IN /\ same \/ s.attempt < MaxAttempts
        /\ s' = [s EXCEPT !.attempt = IF same THEN @ ELSE @ + 1,
                    !.freeAfterStart = @ \/ (same /\ s.faultAt # "pre"),
                    !.phase = "staged", !.treeAt = "job", !.lateWrite = FALSE,
                    !.broke = FALSE, !.refOut = "none", !.dwGreen = FALSE, !.gateClaim = FALSE,
                    !.refRan = FALSE, !.passed = FALSE, !.forged = FALSE, !.judge0 = FALSE,
                    !.nonceLine = FALSE, !.claim = FALSE, !.verdict = "none", !.why = "none",
                    !.faultAt = "none", !.overran = FALSE, !.resumed = FALSE, !.killed = FALSE,
                    !.withdrawn = FALSE, !.marked = FALSE, !.everUnhooked = FALSE,
                    \* RepeatedFail's tier or model escalation (EscalateTrial)
                    !.model = IF EscalateTrial /\ ~same THEN "other" ELSE @]

Next ==
  \/ StageMissingReferee \/ StageBase \/ MarkStart \/ LateCheckFault \/ StaleGiveBack \/ Run \/ PreStartFault \/ GateDown \/ GateUp
  \/ ProxyStatus \/ Observe \/ Haunt \/ PeerReach \/ Break \/ Claim \/ Resume \/ Overrun
  \/ Harvest \/ Kill \/ CopyStart \/ CopyDone \/ Tamper \/ Check \/ CollectBroken
  \/ Collect \/ PushFail \/ BenchStep \/ DoneWhen \/ RefereeRun \/ RefereeEarlyAct
  \/ Restart \/ Withdraw \/ WithdrawUnstarted \/ Unhook \/ Rehook \/ TickUnhooked
  \/ ProxyOther \/ ReportRed \/ ReportNoReferee \/ ReportReferee \/ Invalidate \/ Retry

Spec == Init /\ [][Next]_s

\* --- the properties ------------------------------------------------------

\* nothing after the start leads to a deal of the same attempt again (a
\* fresh deadline), a second launch, or an exclusion from scoring: the only
\* exclusion is the operator's
NoRetryFromAttempt == ~s.freeAfterStart /\ ~s.uncounted /\ s.excl \subseteq {"operator"}

\* every attempt measures the card's own model: no escalation, no other
\* model through the run's proxy
ModelFixed == s.model = "card" /\ ~s.usedOther

\* the operator's exclusion covers attempts that started in its window
ExclusionByStart == ~s.badExcl

\* honest attempts: a fail only for an attempt that started, and a
\* worker's restart never loses the head it collected
FailOnlyStarted == ~s.failUnstarted
HeadKeptOnRestart == ~s.lostHead

\* every fault happened before the start, on the worker's evidence, counted
\* within the cap; no hold after the start
FaultIsBench ==
  /\ s.verdict = "fault" => s.faultAt = "pre"
  /\ (s.verdict = "held" /\ s.why = "cap") => s.faultAt = "pre"
  /\ s.faults <= Cap
  /\ ~s.uncounted
  /\ ~s.heldAfterStart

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

\* reach checks: an ok verdict, a card held at the cap, the operator's
\* exclusion, a withdraw scored a fail
NeverOk == s.verdict # "ok"
NeverHeld == ~(s.verdict = "held" /\ s.why = "cap")
NeverExcluded == "operator" \notin s.excl
NeverWithdrawn == ~s.withdrawn
\* a worker that restarted mid-attempt, its head then scored ok
NeverOkAfterRestart == ~(s.everUnhooked /\ s.verdict = "ok")
=============================================================================
