------------------------- MODULE TrialIsolationEarly -------------------------
\* REVERSED WITNESS of TrialIsolation.tla: the referee run as a stream gate
\* is, in the job's tree, and before the worker has killed the agent (a
\* gate step that does not wait for the harvest). NoPeek must be violated.
EXTENDS TrialIsolation

\* the referee's output made in the job's tree while the agent runs
RefereeEarly ==
  /\ phase = "running"
  /\ refOut' = "job"
  /\ UNCHANGED <<phase, attempt, alive, seen, dwGreen, refHead, refBase, verdict, reason>>

NextEarly == Run \/ Observe \/ Harvest \/ DoneWhen \/ RefereeEarly \/ Report \/ Retry

SpecEarly == Init /\ [][NextEarly]_vars
=============================================================================
