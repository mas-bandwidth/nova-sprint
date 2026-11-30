----------------------- MODULE AttemptGroupKeepsReviewers -----------------------
\* REVERSED WITNESS of AttemptGroup.tla: the card's deadline cancels the
\* attempts but not the reviewers of the open round, and the group ends
\* when its attempts have. NoOrphan must be violated.
EXTENDS AttemptGroup

TimeoutAttemptsOnly ==
  /\ Racing
  /\ CancelAll(None)
  /\ queue' = {}
  /\ phase' = "stopping"
  /\ UNCHANGED <<dir, fixed, ran, noslots, cand, rev, worker, submitted, cleared>>

StopDoneAttemptsOnly ==
  /\ Up /\ phase = "stopping"
  /\ \A a \in Attempts : ~Live(a) /\ ~dir[a] /\ att[a] # "passed"
  /\ phase' = "stopped"
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, rev, worker, submitted, cleared, cancelled>>

SpecKeeps == Init /\ [][Next \/ TimeoutAttemptsOnly \/ StopDoneAttemptsOnly]_vars
=============================================================================
