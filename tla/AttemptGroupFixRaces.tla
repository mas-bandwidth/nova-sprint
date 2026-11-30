--------------------------- MODULE AttemptGroupFixRaces ---------------------------
\* REVERSED WITNESS of AttemptGroup.tla: a finding puts the candidate back
\* to running in the same step that cancels its round, without waiting for
\* that round's reviewers to end (the model before 2026-11-30's review), so
\* the fix round changes a tree a reviewer is still reading.
\* NoFixWhileReviewed must be violated.
EXTENDS AttemptGroup

RejectNoWait ==
  /\ Racing /\ cand # None /\ Found /\ queue = {} /\ ~fixed[cand]
  /\ rev' = [rev EXCEPT ![cand] = CancelRev(cand)]
  /\ cand' = None
  /\ att' = [att EXCEPT ![cand] = "running"]
  /\ fixed' = [fixed EXCEPT ![cand] = TRUE]
  /\ UNCHANGED <<dir, ran, noslots, queue, phase, worker, submitted, cleared, cancelled>>

SpecFixRaces == Init /\ [][Next \/ RejectNoWait]_vars
=============================================================================
