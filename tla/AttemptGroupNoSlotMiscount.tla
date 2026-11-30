------------------------ MODULE AttemptGroupNoSlotMiscount ------------------------
\* REVERSED WITNESS of AttemptGroup.tla: the code at 5bacf28 counted a fix
\* round's missing slot as an attempt that never ran, so a group whose
\* candidate passed, got a finding and then no slot for its fix, beside a
\* sibling with no slot, was left staged (NoSlot), its finding and tree
\* thrown away. NoSlotOnlyIfNoneRan must be violated.
EXTENDS AttemptGroup

NoSlotCountsFixes(a) ==
  /\ Racing /\ att[a] = "running"
  /\ att' = [att EXCEPT ![a] = "noslot"]
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ noslots' = noslots + 1
  /\ UNCHANGED <<fixed, ran, queue, cand, rev, phase, worker, submitted, cleared, cancelled>>

NextMiscount ==
  \/ \E a \in Attempts : Pass(a) \/ Fail(a) \/ NoSlotCountsFixes(a) \/ BeginReview(a) \/ Stopped(a) \/ FixStart(a) \/ Remove(a)
  \/ \E r \in Reviewers : ReviewStep(r)
  \/ \E a \in Attempts, r \in Reviewers : RevStopped(a, r)
  \/ GroupStep
  \/ Crash \/ Restart

SpecMiscount == Init /\ [][NextMiscount]_vars
=============================================================================
