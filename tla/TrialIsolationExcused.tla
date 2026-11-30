------------------------- MODULE TrialIsolationExcused -------------------------
\* REVERSED WITNESS: the referee judged as a stream gate is, red at the head
\* excused by red at the base, as it always is. GreenIsBoth must be violated.
EXTENDS TrialIsolation

NextW == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ Referee \/ ReportWith(TRUE, TRUE, FALSE, FALSE)

SpecW == Init /\ [][NextW]_vars
=============================================================================
