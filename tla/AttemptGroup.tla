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
(* handed to the job's one push and report. A reviewer's finding sends the *)
(* candidate back for one fix round, or drops it when a passed sibling is  *)
(* waiting (promoted next) or its fix round is spent. The card's deadline  *)
(* cancels the whole group; so does a withdraw. A worker crash leaves the  *)
(* processes running until the restart's sweep kills them and removes     *)
(* the directories; the restart gives the card back (Runner.tla Restart).  *)
(* The store's card machine is unchanged: the group is internal to one    *)
(* hold, and at most one report leaves it.                                 *)
(*                                                                         *)
(* Not yet trace-bound to the code (owed): attempts_test.go walks the     *)
(* same steps on a fake clock and fake runners.                           *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Attempts,   \* the attempt ids, N of them
          Reviewers   \* the reviewer seats of a review round, M of them (may be {})

None == "none"

VARIABLES
  att,        \* each attempt: "running" | "passed" | "failed" | "cancelling" | "cancelled" | "dropped" | "won"
  dir,        \* each attempt: it holds its directory and worktree
  fixed,      \* each attempt: its one fix round is spent
  queue,      \* the passed attempts waiting for review
  cand,       \* the attempt under review, or None
  rev,        \* each reviewer: "idle" | "running" | "clear" | "finding" | "fault" | "cancelling"
  phase,      \* "racing" | "winning" | "stopping" (timeout or withdraw) | "submitted" | "failed" | "stopped" | "crashed"
  worker,     \* "up" | "down" (crashed, not yet restarted)
  submitted,  \* the attempts that left the group as the job's report
  cleared,    \* each attempt: the reviewers that cleared it in its last round
  cancelled   \* every attempt ever cancelled

vars == <<att, dir, fixed, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

AttemptStates == {"running", "passed", "failed", "cancelling", "cancelled", "dropped", "won"}
ReviewStates  == {"idle", "running", "clear", "finding", "fault", "cancelling"}
Live(a)       == att[a] \in {"running", "cancelling"}       \* its process may be alive
LiveRev(r)    == rev[r] \in {"running", "cancelling"}
Finished      == phase \in {"submitted", "failed", "stopped"}
Up            == worker = "up"
Racing        == phase = "racing" /\ Up

TypeOK ==
  /\ att \in [Attempts -> AttemptStates]
  /\ dir \in [Attempts -> BOOLEAN]
  /\ fixed \in [Attempts -> BOOLEAN]
  /\ queue \subseteq Attempts
  /\ cand \in Attempts \cup {None}
  /\ rev \in [Reviewers -> ReviewStates]
  /\ phase \in {"racing", "winning", "stopping", "submitted", "failed", "stopped", "crashed"}
  /\ worker \in {"up", "down"}
  /\ submitted \subseteq Attempts
  /\ cleared \in [Attempts -> SUBSET Reviewers]
  /\ cancelled \subseteq Attempts

Init ==
  /\ att = [a \in Attempts |-> "running"]
  /\ dir = [a \in Attempts |-> TRUE]
  /\ fixed = [a \in Attempts |-> FALSE]
  /\ queue = {}
  /\ cand = None
  /\ rev = [r \in Reviewers |-> "idle"]
  /\ phase = "racing"
  /\ worker = "up"
  /\ submitted = {}
  /\ cleared = [a \in Attempts |-> {}]
  /\ cancelled = {}

\* An attempt's harness ended and its gate passed at its head.
Pass(a) ==
  /\ Racing /\ att[a] = "running"
  /\ att' = [att EXCEPT ![a] = "passed"]
  /\ queue' = queue \cup {a}
  /\ UNCHANGED <<dir, fixed, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* An attempt's harness or gate failed: its directory is cleaned at once.
Fail(a) ==
  /\ Racing /\ att[a] = "running"
  /\ att' = [att EXCEPT ![a] = "failed"]
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ UNCHANGED <<fixed, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* One passed attempt goes to the reviewers (no round open).
BeginReview(a) ==
  /\ Racing /\ cand = None /\ a \in queue
  /\ cand' = a
  /\ queue' = queue \ {a}
  /\ rev' = [r \in Reviewers |-> "running"]
  /\ cleared' = [cleared EXCEPT ![a] = {}]
  /\ UNCHANGED <<att, dir, fixed, phase, worker, submitted, cancelled>>

\* A reviewer answers: clear, a concrete finding, or no verdict (a fault).
Answer(r, v) ==
  /\ Racing /\ cand # None /\ rev[r] = "running"
  /\ rev' = [rev EXCEPT ![r] = v]
  /\ cleared' = IF v = "clear" THEN [cleared EXCEPT ![cand] = @ \cup {r}] ELSE cleared
  /\ UNCHANGED <<att, dir, fixed, queue, cand, phase, worker, submitted, cancelled>>

Answered == \A r \in Reviewers : rev[r] \in {"clear", "finding", "fault"}
Found    == \E r \in Reviewers : rev[r] = "finding"
Quorum   == cand # None /\ \A r \in Reviewers : rev[r] = "clear"

\* The reviewers of the round are cancelled: their processes are ended.
CancelReviewers == [r \in Reviewers |-> IF LiveRev(r) THEN "cancelling" ELSE "idle"]

\* A finding: the rest of the round is cancelled. A passed sibling waiting
\* is promoted (the candidate dropped); else the candidate's one fix round.
Reject ==
  /\ Racing /\ cand # None /\ Found
  /\ rev' = CancelReviewers
  /\ cand' = None
  /\ IF queue = {} /\ ~fixed[cand]
       THEN /\ att' = [att EXCEPT ![cand] = "running"]
            /\ fixed' = [fixed EXCEPT ![cand] = TRUE]
            /\ dir' = dir
       ELSE /\ att' = [att EXCEPT ![cand] = "dropped"]
            /\ dir' = [dir EXCEPT ![cand] = FALSE]
            /\ fixed' = fixed
  /\ UNCHANGED <<queue, phase, worker, submitted, cleared, cancelled>>

\* Every reviewer answered, none with a finding, one with no verdict: the
\* candidate has no quorum and nothing to fix; it is dropped.
Unreviewed ==
  /\ Racing /\ cand # None /\ Answered /\ ~Found /\ ~Quorum
  /\ att' = [att EXCEPT ![cand] = "dropped"]
  /\ dir' = [dir EXCEPT ![cand] = FALSE]
  /\ rev' = [r \in Reviewers |-> "idle"]
  /\ cand' = None
  /\ UNCHANGED <<fixed, queue, phase, worker, submitted, cleared, cancelled>>

\* Cancel every live attempt but keep (the winner, or none).
CancelAll(keep) ==
  /\ att' = [a \in Attempts |-> IF a # keep /\ att[a] \in {"running", "passed"} THEN "cancelling"
                                ELSE IF a = keep THEN "won" ELSE att[a]]
  /\ cancelled' = cancelled \cup {a \in Attempts : a # keep /\ att[a] \in {"running", "passed"}}

\* The candidate has its quorum: it wins, and every sibling and reviewer
\* is cancelled. It is not yet submitted (WinnerSubmits waits for them).
Win ==
  /\ Racing /\ Quorum
  /\ CancelAll(cand)
  /\ rev' = [r \in Reviewers |-> "idle"]
  /\ queue' = {}
  /\ phase' = "winning"
  /\ UNCHANGED <<dir, fixed, cand, worker, submitted, cleared>>

\* The card's deadline, or a withdraw: the whole group is cancelled.
Timeout ==
  /\ Racing
  /\ CancelAll(None)
  /\ rev' = CancelReviewers
  /\ queue' = {}
  /\ cand' = None
  /\ phase' = "stopping"
  /\ UNCHANGED <<dir, fixed, worker, submitted, cleared>>

\* A cancelled process ends and its directory is removed.
Stopped(a) ==
  /\ Up /\ att[a] = "cancelling"
  /\ att' = [att EXCEPT ![a] = "cancelled"]
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ UNCHANGED <<fixed, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

\* A cancelled reviewer's process ends (its read-only tree is removed).
RevStopped(r) ==
  /\ Up /\ rev[r] = "cancelling"
  /\ rev' = [rev EXCEPT ![r] = "idle"]
  /\ UNCHANGED <<att, dir, fixed, queue, cand, phase, worker, submitted, cleared, cancelled>>

Quiet == /\ \A a \in Attempts : ~Live(a) /\ att[a] # "passed"
         /\ \A r \in Reviewers : ~LiveRev(r)

\* The winner leaves the group once every sibling and reviewer has ended and
\* been cleaned: its clone is handed to the job's push and report.
WinnerSubmits ==
  /\ Up /\ phase = "winning" /\ Quiet
  /\ \A a \in Attempts \ {cand} : ~dir[a]
  /\ submitted' = submitted \cup {cand}
  /\ dir' = [dir EXCEPT ![cand] = FALSE]
  /\ phase' = "submitted"
  /\ UNCHANGED <<att, fixed, queue, cand, rev, worker, cleared, cancelled>>

\* Nothing is running, waiting or under review: every attempt failed or was
\* dropped. The job reports the group's fail (or fault); nothing submits.
Exhausted ==
  /\ Racing /\ cand = None /\ queue = {}
  /\ \A a \in Attempts : att[a] \in {"failed", "dropped"}
  /\ \A r \in Reviewers : ~LiveRev(r)
  /\ phase' = "failed"
  /\ UNCHANGED <<att, dir, fixed, queue, cand, rev, worker, submitted, cleared, cancelled>>

\* A stopped group ends once everything it cancelled has ended.
StopDone ==
  /\ Up /\ phase = "stopping" /\ Quiet /\ \A a \in Attempts : ~dir[a]
  /\ phase' = "stopped"
  /\ UNCHANGED <<att, dir, fixed, queue, cand, rev, worker, submitted, cleared, cancelled>>

\* The worker dies at any point before the group ends: its processes keep
\* running (reparented) and its directories stay.
Crash ==
  /\ Up /\ ~Finished
  /\ worker' = "down"
  /\ phase' = "crashed"
  /\ UNCHANGED <<att, dir, fixed, queue, cand, rev, submitted, cleared, cancelled>>

\* The restart's sweep (killLeftovers_internal, sweepAttempts_internal)
\* ends every process under the attempts root and removes every attempt
\* directory before the worker hooks in; the card is given back.
Restart ==
  /\ worker = "down"
  /\ worker' = "up"
  /\ att' = [a \in Attempts |-> IF Live(a) \/ att[a] = "passed" THEN "cancelled" ELSE att[a]]
  /\ cancelled' = cancelled \cup {a \in Attempts : Live(a) \/ att[a] = "passed"}
  /\ dir' = [a \in Attempts |-> FALSE]
  /\ rev' = [r \in Reviewers |-> "idle"]
  /\ queue' = {}
  /\ cand' = None
  /\ UNCHANGED <<fixed, phase, submitted, cleared>>

Next ==
  \/ \E a \in Attempts : Pass(a) \/ Fail(a) \/ BeginReview(a) \/ Stopped(a)
  \/ \E r \in Reviewers : RevStopped(r) \/ \E v \in {"clear", "finding", "fault"} : Answer(r, v)
  \/ Reject \/ Unreviewed \/ Win \/ Timeout \/ WinnerSubmits \/ Exhausted \/ StopDone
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

\* Once the card's group has ended (submitted, failed or stopped), or the
\* worker has restarted after a crash, nothing of the group runs or holds a
\* directory: no attempt, no reviewer.
NoOrphan ==
  (Finished \/ (phase = "crashed" /\ Up)) =>
    /\ \A a \in Attempts : ~Live(a) /\ ~dir[a]
    /\ \A r \in Reviewers : ~LiveRev(r)

\* Reach checks (each cfg must report it violated): a winner submits; a
\* finding sends a candidate to its fix round; a candidate is dropped.
NeverSubmits == submitted = {}
NeverFixes   == \A a \in Attempts : ~fixed[a]
NeverDrops   == \A a \in Attempts : att[a] # "dropped"

\* Liveness: the group always ends, or the worker is down.
Ends == <>(Finished \/ phase = "crashed")
=============================================================================
