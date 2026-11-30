------------------------- MODULE TrialIsolationCandidateInDriver -------------------------
\* REVERSED WITNESS: the candidate run by the referee in the driver's wall,
\* which reads the ledger. ExpectedNeverInCandidate must be violated.
EXTENDS TrialIsolation

NextW == Common \/ Move \/ CheckFrom("moved") \/ Collect \/ RefereeWith("driver", CandGrants \cup {"staged"}) \/ ReportWith(TRUE, FALSE, FALSE, FALSE)

SpecW == Init /\ [][NextW]_vars
=============================================================================
