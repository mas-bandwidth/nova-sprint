--------------------------- MODULE AttemptGroupNoSweep ---------------------------
\* REVERSED WITNESS of AttemptGroup.tla: a restart that gives the card back
\* but sweeps nothing under the attempts root (the processes a dead worker
\* left keep running, their directories stay). NoOrphan must be violated.
EXTENDS AttemptGroup

RestartNoSweep ==
  /\ worker = "down"
  /\ worker' = "up"
  /\ UNCHANGED <<att, dir, fixed, ran, noslots, queue, cand, rev, phase, submitted, cleared, cancelled>>

NextNoSweep ==
  \/ \E a \in Attempts : AttemptStep(a)
  \/ \E r \in Reviewers : ReviewStep(r)
  \/ \E a \in Attempts, r \in Reviewers : RevStopped(a, r)
  \/ GroupStep
  \/ Crash \/ RestartNoSweep

SpecNoSweep == Init /\ [][NextNoSweep]_vars
=============================================================================
