--------------------------- MODULE AttemptGroupNoSweep ---------------------------
\* REVERSED WITNESS of AttemptGroup.tla: a restart that gives the card back
\* but sweeps nothing under the attempts root (the processes a dead worker
\* left keep running, their directories stay). NoOrphan must be violated.
EXTENDS AttemptGroup

RestartNoSweep ==
  /\ worker = "down"
  /\ worker' = "up"
  /\ UNCHANGED <<att, dir, fixed, queue, cand, rev, phase, submitted, cleared, cancelled>>

NextNoSweep ==
  \/ \E a \in Attempts : Pass(a) \/ Fail(a) \/ BeginReview(a) \/ Stopped(a)
  \/ \E r \in Reviewers : RevStopped(r) \/ \E v \in {"clear", "finding", "fault"} : Answer(r, v)
  \/ Reject \/ Unreviewed \/ Win \/ Timeout \/ WinnerSubmits \/ Exhausted \/ StopDone
  \/ Crash \/ RestartNoSweep

SpecNoSweep == Init /\ [][NextNoSweep]_vars
=============================================================================
