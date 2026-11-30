------------------------- MODULE TrialIsolationLeak -------------------------
\* REVERSED WITNESS of TrialIsolation.tla: the referee's output kept in the
\* report's reason (as a stream gate's failing lines are), which the next
\* attempt reads through its brief. NoPeek must be violated.
EXTENDS TrialIsolation

NextLeak == Run \/ Observe \/ Harvest \/ DoneWhen \/ Referee \/ ReportWith(FALSE, TRUE) \/ Retry

SpecLeak == Init /\ [][NextLeak]_vars
=============================================================================
