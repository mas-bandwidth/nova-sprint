--------------------------- MODULE AttemptGroupNoWait ---------------------------
\* REVERSED WITNESS of AttemptGroup.tla: the winner is handed on at once,
\* its siblings cancelled but not waited for or cleaned. NoOrphan must be
\* violated.
EXTENDS AttemptGroup

SubmitNoWait ==
  /\ Up /\ phase = "winning"
  /\ submitted' = submitted \cup {cand}
  /\ dir' = [dir EXCEPT ![cand] = FALSE]
  /\ phase' = "submitted"
  /\ UNCHANGED <<att, fixed, ran, noslots, queue, cand, rev, worker, cleared, cancelled>>

SpecNoWait == Init /\ [][Next \/ SubmitNoWait]_vars
=============================================================================
