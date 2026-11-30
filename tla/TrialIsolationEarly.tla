------------------------- MODULE TrialIsolationEarly -------------------------
\* REVERSED WITNESS: the referee run as a gate is, its output made in the
\* job's tree while the agent may still run. NoPeek must be violated.
EXTENDS TrialIsolation

RefereeEarly ==
  /\ phase = "running" /\ refOut' = "job"
  /\ UNCHANGED <<phase, attempt, alive, survivor, seen, treeAt, swapped, collectBad, dwGreen, required, kept, refRan, passed, forged, judge0, nonceLine, candSees, verdict, reason>> /\ UNCHANGED X /\ UNCHANGED Y

NextW == Next \/ RefereeEarly

SpecW == Init /\ [][NextW]_vars
=============================================================================
