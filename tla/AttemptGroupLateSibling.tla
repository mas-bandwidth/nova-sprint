------------------------- MODULE AttemptGroupLateSibling -------------------------
\* REVERSED WITNESS of AttemptGroup.tla: the winner is handed on without
\* waiting for its siblings, and a sibling being cancelled whose harness
\* ends just after still reports its own head (each attempt reporting for
\* itself, with no group). AtMostOneSubmit must be violated.
EXTENDS AttemptGroup

LateSubmit(a) ==
  /\ Up /\ phase = "submitted" /\ att[a] = "cancelling"
  /\ submitted' = submitted \cup {a}
  /\ att' = [att EXCEPT ![a] = "cancelled"]
  /\ dir' = [dir EXCEPT ![a] = FALSE]
  /\ UNCHANGED <<fixed, ran, noslots, queue, cand, rev, phase, worker, cleared, cancelled>>

WinnerSubmitsEarly ==
  /\ Up /\ phase = "winning"
  /\ submitted' = submitted \cup {cand}
  /\ dir' = [dir EXCEPT ![cand] = FALSE]
  /\ phase' = "submitted"
  /\ UNCHANGED <<att, fixed, ran, noslots, queue, cand, rev, worker, cleared, cancelled>>

NextLate == Next \/ WinnerSubmitsEarly \/ \E a \in Attempts : LateSubmit(a)
SpecLate == Init /\ [][NextLate]_vars
=============================================================================
