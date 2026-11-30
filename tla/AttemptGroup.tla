---------------------------- MODULE AttemptGroup ----------------------------
(***************************************************************************)
(* Ultracode mode: one worker's attempt group on one card it holds        *)
(* (modules/edge/worker/attempts.go; Glenn 2026-11-30, "use the lanes!"). *)
(* The card is taken once; inside the worker's hold, N attempts run at    *)
(* once, each in a directory and worktree of its own. An attempt whose     *)
(* tree passes the card's own gate (its DONE-WHENs) is a candidate; one    *)
(* candidate at a time is read by M reviewers at once, read-only. A        *)
(* candidate every reviewer clears is the winner: every sibling attempt    *)
(* and reviewer is cancelled and cleaned, and only then is the winner      *)
(* handed to the job's one push and report. A reviewer's finding cancels   *)
(* the round and sends the candidate back for one fix round, which starts  *)
(* only once that round's reviewers have ended (no reviewer reads a tree   *)
(* being changed), or drops it when a passed sibling is waiting (promoted  *)
(* next) or its fix round is spent. An attempt nova-reserve has no slot    *)
(* for ends there: when no attempt ran at all the job stays staged         *)
(* (NoSlot); a fix round with no slot ends a fail keeping its finding.     *)
(* The card's deadline cancels the whole group; so does a withdraw. A      *)
(* worker crash leaves the processes running until the restart's sweep     *)
(* kills them and removes the directories; the restart gives the card     *)
(* back (Runner.tla Restart). The store's card machine is unchanged: the  *)
(* group is internal to one hold, and at most one report leaves it.        *)
(*                                                                         *)
(* Reviewers belong to the candidate they read (rev[a][r]): a promoted     *)
(* sibling's round may start while the dropped candidate's reviewers are  *)
(* still ending, as in the code.                                          *)
(*                                                                         *)
(* Not yet trace-bound to the code (owed): attempts_test.go walks the     *)
(* same steps on fake hooks; groupOptions.Trace is the seam.              *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Attempts,   \* the attempt ids, N of them
          Reviewers   \* the reviewer seats of a review round, M of them (may be {})

None == "none"

VARIABLES
  att,        \* each attempt: "running" | "passed" | "failed" | "noslot" | "fixwait" | "cancelling" | "cancelled" | "dropped" | "won"
  dir,        \* each attempt: it holds its directory and worktree
  fixed,      \* each attempt: its one fix round is spent
  ran,        \* the attempts whose harness ran (a pass or a fail)
  noslots,    \* the worker's count of attempts that never ran for want of a slot
  queue,      \* the passed attempts waiting for review
  cand,       \* the attempt under review, or None
  rev,        \* each attempt's reviewers: "idle" | "running" | "clear" | "finding" | "fault" | "cancelling"
  phase,      \* "racing" | "winning" | "stopping" | "submitted" | "failed" | "noslot" | "stopped" | "crashed"
  worker,     \* "up" | "down" (crashed, not yet restarted)
  submitted,  \* the attempts that left the group as the job's report
  cleared,    \* each attempt: the reviewers that cleared it in its last round
  cancelled   \* every attempt ever cancelled

vars == <<att, dir, fixed, ran, noslots, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

AttemptStates == {"running", "passed", "failed", "noslot", "fixwait", "cancelling", "cancelled", "dropped", "won"}
ReviewStates  == {"idle", "running", "clear", "finding", "fault", "cancelling"}
Live(a)       == att[a] \in {"running", "cancelling", "fixwait"}   \* its process may be alive, or is about to start
LiveRev(a, r) == rev[a][r] \in {"running", "cancelling"}
Reviewing(a)  == \E r \in Reviewers : LiveRev(a, r)
Finished      == phase \in {"submitted", "failed", "noslot", "stopped"}
Up            == worker = "up"
Racing        == phase = "racing" /\ Up
IdleRev       == [r \in Reviewers |-> "idle"]

TypeOK ==
  /\ att \in [Attempts -> AttemptStates]
  /\ dir \in [Attempts -> BOOLEAN]
  /\ fixed \in [Attempts -> BOOLEAN]
  /\ ran \subseteq Attempts
  /\ noslots \in 0..Cardinality(Attempts)
  /\ queue \subseteq Attempts
  /\ cand \in Attempts \cup {None}
  /\ rev \in [Attempts -> [Reviewers -> ReviewStates]]
  /\ phase \in {"racing", "winning", "stopping", "submitted", "failed", "noslot", "stopped", "crashed"}
  /\ worker \in {"up", "down"}
  /\ submitted \subseteq Attempts
  /\ cleared \in [Attempts -> SUBSET Reviewers]
  /\ cancelled \subseteq Attempts

Init ==
  /\ att = [a \in Attempts |-> "running"]
  /\ dir = [a \in Attempts |-> TRUE]
  /\ fixed = [a \in Attempts |-> FALSE]
  /\ ran = {}
  /\ noslots = 0
  /\ queue = {}
  /\ cand = None
  /\ rev = [a \in Attempts |-> IdleRev]
  /\ phase = "racing"
  /\ worker = "up"
  /\ submitted = {}
  /\ cleared = [a \in Attempts |-> {}]
  /\ cancelled = {}

\* An attempt's harness ended and its gate passed at its head.
Pass(a) ==
  /\ Racing /\ att[a] = "running"
  /\ att' = [att EXCEPT ![a] = "passed"]
  /\ ran' = ran \cup {a}
  /\ queue' = queue \cup {a}
  /\ UNCHANGED <<dir, fixed, noslots, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* An attempt's harness or gate failed: its directory is cleaned at once.
Fail(a) ==
  /\ Racing /\ att[a] = "running"
  /\ att' = [att EXCEPT ![a] = "failed"]
  /\ ran' = ran \cup {a}
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ UNCHANGED <<fixed, noslots, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* nova-reserve had no slot for the attempt's harness: it ends, cleaned.
\* Only a first run counts toward "no attempt ran"; a fix round's miss
\* leaves the finding that sent it back as its outcome.
NoSlot(a) ==
  /\ Racing /\ att[a] = "running"
  /\ att' = [att EXCEPT ![a] = "noslot"]
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ noslots' = IF fixed[a] THEN noslots ELSE noslots + 1
  /\ UNCHANGED <<fixed, ran, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* One passed attempt goes to the reviewers (no round open).
BeginReview(a) ==
  /\ Racing /\ cand = None /\ a \in queue
  /\ \A r \in Reviewers : ~LiveRev(a, r)
  /\ cand' = a
  /\ queue' = queue \ {a}
  /\ rev' = [rev EXCEPT ![a] = [r \in Reviewers |-> "running"]]
  /\ cleared' = [cleared EXCEPT ![a] = {}]
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, phase, worker, submitted, cancelled>>

\* A reviewer answers: clear, a concrete finding, or no verdict (a fault).
Answer(r, v) ==
  /\ Racing /\ cand # None /\ rev[cand][r] = "running"
  /\ rev' = [rev EXCEPT ![cand][r] = v]
  /\ cleared' = IF v = "clear" THEN [cleared EXCEPT ![cand] = @ \cup {r}] ELSE cleared
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, phase, worker, submitted, cancelled>>

Answered == \A r \in Reviewers : rev[cand][r] \in {"clear", "finding", "fault"}
Found    == \E r \in Reviewers : rev[cand][r] = "finding"
Quorum   == cand # None /\ \A r \in Reviewers : rev[cand][r] = "clear"

\* a's reviewers are cancelled: the live ones end later (RevStopped).
CancelRev(a) == [r \in Reviewers |-> IF LiveRev(a, r) THEN "cancelling" ELSE "idle"]

\* A finding: the rest of the round is cancelled. A passed sibling waiting
\* is promoted (the candidate dropped once its reviewers end); else the
\* candidate waits for its reviewers to end, then its one fix round.
Reject ==
  /\ Racing /\ cand # None /\ Found
  /\ rev' = [rev EXCEPT ![cand] = CancelRev(cand)]
  /\ cand' = None
  /\ IF queue = {} /\ ~fixed[cand]
       THEN /\ att' = [att EXCEPT ![cand] = "fixwait"]
            /\ fixed' = [fixed EXCEPT ![cand] = TRUE]
       ELSE /\ att' = [att EXCEPT ![cand] = "dropped"]
            /\ fixed' = fixed
  /\ UNCHANGED <<dir, ran, noslots, queue, phase, worker, submitted, cleared, cancelled>>

\* The fix round starts once the rejected round's reviewers have ended.
FixStart(a) ==
  /\ Racing /\ att[a] = "fixwait" /\ ~Reviewing(a)
  /\ att' = [att EXCEPT ![a] = "running"]
  /\ UNCHANGED <<dir, fixed, ran, noslots, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* A dropped candidate's directory goes once its reviewers have ended.
Remove(a) ==
  /\ Up /\ att[a] = "dropped" /\ dir[a] /\ ~Reviewing(a)
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ UNCHANGED <<att, fixed, ran, noslots, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* Every reviewer answered, none with a finding, one with no verdict: the
\* candidate has no quorum and nothing to fix; it is dropped.
Unreviewed ==
  /\ Racing /\ cand # None /\ Answered /\ ~Found /\ ~Quorum
  /\ att' = [att EXCEPT ![cand] = "dropped"]
  /\ rev' = [rev EXCEPT ![cand] = IdleRev]
  /\ cand' = None
  /\ UNCHANGED <<dir, fixed, ran, noslots, queue, phase, worker, submitted, cleared, cancelled>>

\* Cancel every live attempt but keep (the winner, or none).
CancelAll(keep) ==
  /\ att' = [a \in Attempts |-> IF a # keep /\ att[a] \in {"running", "passed", "fixwait"} THEN "cancelling"
                                ELSE IF a = keep THEN "won" ELSE att[a]]
  /\ cancelled' = cancelled \cup {a \in Attempts : a # keep /\ att[a] \in {"running", "passed", "fixwait"}}

\* Every reviewer of every attempt is cancelled.
CancelAllRev == [a \in Attempts |-> CancelRev(a)]

\* The candidate has its quorum: it wins, and every sibling and reviewer
\* is cancelled. It is not yet submitted (WinnerSubmits waits for them).
Win ==
  /\ Racing /\ Quorum
  /\ CancelAll(cand)
  /\ rev' = [CancelAllRev EXCEPT ![cand] = IdleRev]
  /\ queue' = {}
  /\ phase' = "winning"
  /\ UNCHANGED <<dir, fixed, ran, noslots, cand, worker, submitted, cleared>>

\* The card's deadline, or a withdraw: the whole group is cancelled.
Timeout ==
  /\ Racing
  /\ CancelAll(None)
  /\ rev' = CancelAllRev
  /\ queue' = {}
  /\ cand' = None
  /\ phase' = "stopping"
  /\ UNCHANGED <<dir, fixed, ran, noslots, worker, submitted, cleared>>

\* A cancelled attempt's process ends and its directory is removed.
Stopped(a) ==
  /\ Up /\ att[a] = "cancelling"
  /\ att' = [att EXCEPT ![a] = "cancelled"]
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ UNCHANGED <<fixed, ran, noslots, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* A cancelled reviewer's process ends (its read-only tree is removed).
RevStopped(a, r) ==
  /\ Up /\ rev[a][r] = "cancelling"
  /\ rev' = [rev EXCEPT ![a][r] = "idle"]
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, phase, worker, submitted, cleared, cancelled>>

Quiet == /\ \A a \in Attempts : ~Live(a) /\ att[a] # "passed"
         /\ \A a \in Attempts : ~Reviewing(a)

\* The winner leaves the group once every sibling and reviewer has ended and
\* been cleaned: its clone is handed to the job's push and report.
WinnerSubmits ==
  /\ Up /\ phase = "winning" /\ Quiet
  /\ \A a \in Attempts \ {cand} : ~dir[a]
  /\ submitted' = submitted \cup {cand}
  /\ dir' = [dir EXCEPT ![cand] = FALSE]
  /\ phase' = "submitted"
  /\ UNCHANGED <<att, fixed, ran, noslots, queue, cand, rev, worker, cleared, cancelled>>

\* Nothing is running, waiting or under review: every attempt failed, was
\* dropped or had no slot. With no attempt run at all the job stays staged
\* for a slot (NoSlot); else it reports the group's fail (or fault).
Exhausted ==
  /\ Racing /\ cand = None /\ queue = {}
  /\ \A a \in Attempts : att[a] \in {"failed", "dropped", "noslot"} /\ ~dir[a]
  /\ \A a \in Attempts : ~Reviewing(a)
  /\ phase' = IF noslots = Cardinality(Attempts) THEN "noslot" ELSE "failed"
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, rev, worker, submitted, cleared, cancelled>>

\* A stopped group ends once everything it cancelled has ended.
StopDone ==
  /\ Up /\ phase = "stopping" /\ Quiet /\ \A a \in Attempts : ~dir[a]
  /\ phase' = "stopped"
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, rev, worker, submitted, cleared, cancelled>>

\* The worker dies at any point before the group ends: its processes keep
\* running (reparented) and its directories stay.
Crash ==
  /\ Up /\ ~Finished
  /\ worker' = "down"
  /\ phase' = "crashed"
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, rev, submitted, cleared, cancelled>>

\* The restart's sweep (killLeftovers_internal, sweepAttempts_internal)
\* ends every process under the attempts root and removes every attempt
\* directory before the worker hooks in; the card is given back.
Restart ==
  /\ worker = "down"
  /\ worker' = "up"
  /\ att' = [a \in Attempts |-> IF Live(a) \/ att[a] = "passed" THEN "cancelled" ELSE att[a]]
  /\ cancelled' = cancelled \cup {a \in Attempts : Live(a) \/ att[a] = "passed"}
  /\ dir' = [a \in Attempts |-> FALSE]
  /\ rev' = [a \in Attempts |-> IdleRev]
  /\ queue' = {}
  /\ cand' = None
  /\ UNCHANGED <<fixed, ran, noslots, phase, submitted, cleared>>

AttemptStep(a) == Pass(a) \/ Fail(a) \/ NoSlot(a) \/ BeginReview(a) \/ Stopped(a) \/ FixStart(a) \/ Remove(a)
ReviewStep(r)  == \E v \in {"clear", "finding", "fault"} : Answer(r, v)
GroupStep      == Reject \/ Unreviewed \/ Win \/ Timeout \/ WinnerSubmits \/ Exhausted \/ StopDone

Next ==
  \/ \E a \in Attempts : AttemptStep(a)
  \/ \E r \in Reviewers : ReviewStep(r)
  \/ \E a \in Attempts, r \in Reviewers : RevStopped(a, r)
  \/ GroupStep
  \/ Crash \/ Restart

Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

----------------------------------------------------------------------------
\* At most one attempt of the card leaves the group: one report.
AtMostOneSubmit == Cardinality(submitted) <= 1

\* No attempt submits without the review quorum: every reviewer of its last
\* round cleared it (with M = 0 the quorum is the gate alone).
SubmitHasQuorum == \A a \in submitted : cleared[a] = Reviewers

\* A cancelled attempt never submits.
CancelledNeverSubmits == submitted \cap cancelled = {}

\* Once the card's group has ended (submitted, failed, no slot or stopped),
\* or the worker has restarted after a crash, nothing of the group runs or
\* holds a directory: no attempt, no reviewer.
NoOrphan ==
  (Finished \/ (phase = "crashed" /\ Up)) =>
    /\ \A a \in Attempts : ~Live(a) /\ ~dir[a]
    /\ \A a \in Attempts : ~Reviewing(a)

\* No attempt's harness runs while a reviewer of its tree is still live: a
\* fix round starts only once its rejected round's reviewers have ended.
NoFixWhileReviewed == \A a \in Attempts : att[a] = "running" => ~Reviewing(a)

\* The job is left staged for a slot only when no attempt ran: a fix
\* round's miss never throws away the run and the finding before it.
NoSlotOnlyIfNoneRan == phase = "noslot" => ran = {}

\* Reach checks (each cfg must report it violated): a winner submits; a
\* finding sends a candidate to its fix round; a candidate is dropped; the
\* job is left staged for want of a slot.
NeverSubmits == submitted = {}
NeverFixes   == \A a \in Attempts : ~fixed[a]
NeverDrops   == \A a \in Attempts : att[a] # "dropped"
NeverNoSlot  == phase # "noslot"

\* Liveness: the group always ends, or the worker is down.
Ends == <>(Finished \/ phase = "crashed")
=============================================================================
