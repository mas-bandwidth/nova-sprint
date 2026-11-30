---------------------------- MODULE MergeNagToNexus ----------------------------
\* REVERSED WITNESS of MergeNag.tla: the behaviour before 2026-11-30. The
\* nag goes to a coordinator on the bus whatever its hook shows, so a Nexus
\* AI (hooked as nexus/<name>) is sent a MERGING line a second it never
\* acts on. NoneToNexus must be violated.
EXTENDS MergeNag

TickToNexus ==
  /\ pushed' = IF coord /\ Old # {} THEN 1 ELSE 0
  /\ ticked' = TRUE
  /\ UNCHANGED <<st, coord, nexus>>

NextToNexus ==
  \/ \E c \in Cards : Enter(c) \/ Leave(c)
  \/ \E S \in SUBSET Cards : Ages(S)
  \/ Hook
  \/ Rehook
  \/ TickToNexus

SpecToNexus == Init /\ [][NextToNexus]_vars /\ WF_vars(TickToNexus)
=============================================================================
