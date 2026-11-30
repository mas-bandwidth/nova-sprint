---------------------------- MODULE MergeNagPerCard ----------------------------
\* REVERSED WITNESS of MergeNag.tla: one nudge per card past the threshold,
\* so a queue of 130 cards is 130 lines a second. OneLinePerTick must be
\* violated.
EXTENDS MergeNag

TickPerCard ==
  /\ pushed' = IF coord /\ ~nexus THEN Cardinality(Old) ELSE 0
  /\ ticked' = TRUE
  /\ UNCHANGED <<st, coord, nexus>>

NextPerCard ==
  \/ \E c \in Cards : Enter(c) \/ Leave(c)
  \/ \E S \in SUBSET Cards : Ages(S)
  \/ Hook
  \/ Rehook
  \/ TickPerCard

SpecPerCard == Init /\ [][NextPerCard]_vars /\ WF_vars(TickPerCard)
=============================================================================
