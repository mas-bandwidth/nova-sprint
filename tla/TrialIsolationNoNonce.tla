------------------------- MODULE TrialIsolationNoNonce -------------------------
\* REVERSED WITNESS: green on the judge's exit 0 (or a pass line the
\* candidate forged), with no nonce. GreenIsBoth must be violated.
EXTENDS TrialIsolation

NextW == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ Referee \/ ReportWith(FALSE, FALSE, FALSE, FALSE)

SpecW == Init /\ [][NextW]_vars
=============================================================================
