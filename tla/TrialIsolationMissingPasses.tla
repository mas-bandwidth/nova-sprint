------------------------- MODULE TrialIsolationMissingPasses -------------------------
\* REVERSED WITNESS: a referee the receipt named and the worker cannot find
\* is skipped, the DONE-WHENs alone deciding. GreenIsBoth must be violated.
EXTENDS TrialIsolation

NextW == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ Referee \/ ReportWith(TRUE, FALSE, TRUE, FALSE)

SpecW == Init /\ [][NextW]_vars
=============================================================================
