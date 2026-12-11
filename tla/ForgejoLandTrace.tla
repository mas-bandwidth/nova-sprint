--------------------------- MODULE ForgejoLandTrace ---------------------------
(***************************************************************************)
(* Trace validation of ForgejoLand.tla: its next-state relation           *)
(* constrained to a recording of the code (modules/edge/git                *)
(* forgejo_trace_test.go). The walk runs git.LandPass for two streams on   *)
(* one base through forgejo.Client against forgejotest (Forgejo in memory, *)
(* enforcing required checks, block-on-outdated-branch and head_commit_id) *)
(* over the git fake; pushes, check results and the other stream's whole   *)
(* landing happen inside the window before a merge is answered. Each       *)
(* record names a step, its lander and argument, and the state after, read *)
(* back from the walk: the base's merges, each head's base, version and    *)
(* checks, the gate, and the answer as the code gave it (its LandResult    *)
(* outcome and reason). A step the model does not allow has no successor:  *)
(* TraceMatched is violated and l is the last record matched.              *)
(***************************************************************************)
EXTENDS ForgejoLand, Sequences, ForgejoLandTraceLog, TLC

VARIABLE l

traceVars == <<vars, l>>

MatchState(k) ==
  /\ base = TraceLog[k].base
  /\ on = TraceLog[k].on
  /\ ver = TraceLog[k].ver
  /\ ci = TraceLog[k].ci
  /\ gated = TraceLog[k].gated
  /\ gver = TraceLog[k].gver
  /\ done = TraceLog[k].done
  /\ merged = TraceLog[k].merged
  /\ said = TraceLog[k].said

MatchNextState(k) ==
  /\ base' = TraceLog[k].base
  /\ on' = TraceLog[k].on
  /\ ver' = TraceLog[k].ver
  /\ ci' = TraceLog[k].ci
  /\ gated' = TraceLog[k].gated
  /\ gver' = TraceLog[k].gver
  /\ done' = TraceLog[k].done
  /\ merged' = TraceLog[k].merged
  /\ said' = TraceLog[k].said

TraceAction(k) ==
  LET a == TraceLog[k].action
      x == TraceLog[k].lander
      r == TraceLog[k].arg
  IN CASE a = "Push"  -> Push(x)
       [] a = "CI"    -> CI(x, r)
       [] a = "Pass"  -> Pass(x)
       [] a = "Merge" -> Merge(x)
       [] OTHER       -> FALSE

TraceInit ==
  /\ l = 1
  /\ Init
  /\ MatchState(1)

TraceNext ==
  /\ l < Len(TraceLog)
  /\ l' = l + 1
  /\ TraceAction(l + 1)
  /\ MatchNextState(l + 1)

TraceSpec == TraceInit /\ [][TraceNext]_traceVars /\ WF_traceVars(TraceNext)

TraceMatched == <>(l = Len(TraceLog))
=============================================================================
