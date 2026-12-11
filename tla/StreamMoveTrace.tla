-------------------------- MODULE StreamMoveTrace --------------------------
(***************************************************************************)
(* Trace validation of StreamMove.tla: its next-state relation constrained *)
(* to a recording of the code (modules/verbs/streammove_trace_test.go).    *)
(* The walk drives `stream set --repo` on store.Fake and the fake origin;  *)
(* the other steps are the sprint around it, written to the same store and *)
(* origin. One verb run is a MoveRead, and for an ok plan a MoveCommit;   *)
(* a write the walk lands between them (an unhold) is its own record, the  *)
(* commit is fenced and the verb's next MoveRead follows. Each record      *)
(* names a step, its card, its argument (ok: the commit moved the stream;  *)
(* Settle: landed; Hold: held), and the state after, read back from the    *)
(* store and the origin: the stream's repository and hold, each producer's *)
(* phase and recorded head, the branches at each repository, whether the   *)
(* new one has the base, the address each consumer or landing in flight    *)
(* holds, and the move's answer as its output gives it. The plan and its   *)
(* fence (plan, touched) are the model's own. A step whose answer or state *)
(* the model does not give has no successor: TraceMatched is violated and  *)
(* l is the last record matched.                                           *)
(***************************************************************************)
EXTENDS StreamMove, Sequences, StreamMoveTraceLog, TLC

VARIABLE l

traceVars == <<vars, l>>

MatchState(k) ==
  /\ repo = TraceLog[k].repo
  /\ phase = TraceLog[k].phase
  /\ pin = TraceLog[k].pin
  /\ headed = TraceLog[k].headed
  /\ at = TraceLog[k].at
  /\ readable = TraceLog[k].readable
  /\ held = TraceLog[k].held
  /\ said = TraceLog[k].said

MatchNextState(k) ==
  /\ repo' = TraceLog[k].repo
  /\ phase' = TraceLog[k].phase
  /\ pin' = TraceLog[k].pin
  /\ headed' = TraceLog[k].headed
  /\ at' = TraceLog[k].at
  /\ readable' = TraceLog[k].readable
  /\ held' = TraceLog[k].held
  /\ said' = TraceLog[k].said

TraceAction(k) ==
  LET a  == TraceLog[k].action
      c  == TraceLog[k].card
      ok == TraceLog[k].ok
  IN CASE a = "Take"     -> Take(c)
       [] a = "ReadCut"  -> ReadCut(c)
       [] a = "ReadDone" -> ReadDone(c)
       [] a = "Push"     -> Push(c)
       [] a = "Finish"   -> Finish(c)
       [] a = "Withdraw" -> Withdraw(c)
       [] a = "Merge"    -> Merge(c)
       [] a = "Settle"   -> Settle(c, ok)
       [] a = "Mirror"   -> Mirror(c)
       [] a = "Ready"    -> Ready
       [] a = "Lose"     -> Lose
       [] a = "Hold"     -> Hold(ok)
       [] a = "MoveRead" -> MoveRead
       [] a = "MoveCommit" -> MoveCommit(ok)
       [] OTHER          -> FALSE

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
