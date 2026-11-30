-------------------------- MODULE AttemptGroupNoQuorum --------------------------
\* REVERSED WITNESS of AttemptGroup.tla: a candidate wins as soon as no
\* reviewer has a finding against it, with a review still running or one
\* that gave no verdict. SubmitHasQuorum must be violated.
EXTENDS AttemptGroup

WinNoQuorum ==
  /\ Racing /\ cand # None /\ ~Found
  /\ CancelAll(cand)
  /\ rev' = [CancelAllRev EXCEPT ![cand] = IdleRev]
  /\ queue' = {}
  /\ phase' = "winning"
  /\ UNCHANGED <<dir, fixed, ran, noslots, cand, worker, submitted, cleared>>

SpecNoQuorum == Init /\ [][Next \/ WinNoQuorum]_vars
=============================================================================
