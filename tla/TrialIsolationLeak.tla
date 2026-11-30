------------------------- MODULE TrialIsolationLeak -------------------------
\* REVERSED WITNESS: the referee's output kept in the report's reason, as a
\* stream gate's failing lines are; the next attempt reads it. NoPeek must be violated.
EXTENDS TrialIsolation

NextW == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ Referee \/ ReportWith(TRUE, FALSE, FALSE, TRUE)

SpecW == Init /\ [][NextW]_vars
=============================================================================
