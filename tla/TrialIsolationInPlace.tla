------------------------- MODULE TrialIsolationInPlace -------------------------
\* REVERSED WITNESS: the old order, the tree checked and collected in the job
\* directory, where a survivor still reaches it. CollectSafe must be violated.
EXTENDS TrialIsolation

NextW == Common \/ CheckFrom("harvested") \/ Collect \/ Referee \/ ReportWith(TRUE, FALSE, FALSE, FALSE)

SpecW == Init /\ [][NextW]_vars
=============================================================================
