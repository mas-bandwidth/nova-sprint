------------------------ MODULE TrialIsolationExcused ------------------------
\* REVERSED WITNESS of TrialIsolation.tla: the referee judged as a stream
\* gate is, a red at the head excused when it is red at the base too. The
\* referee is red at the base by design, so every attempt would pass.
\* GreenIsBoth must be violated.
EXTENDS TrialIsolation

NextExcused == Run \/ Observe \/ Harvest \/ DoneWhen \/ Referee \/ ReportWith(TRUE, FALSE) \/ Retry

SpecExcused == Init /\ [][NextExcused]_vars
=============================================================================
