-------------------------- MODULE StreamMoveTrace --------------------------
(***************************************************************************)
(* Trace validation of StreamMove.tla: its next-state relation constrained *)
(* to a recording of the code (modules/verbs/streammove_trace_test.go).    *)
(* The walk drives `stream set --repo` on store.Fake and the fake origin;  *)
(* the other steps are the sprint around it, written to the same store and *)
(* origin. Each record names a step, its card and argument, whether the    *)
(* code moved the stream (ok), and the state after, read back from the     *)
(* store and the origin: the stream's repository, each producer's phase    *)
(* and recorded head, the branches at each repository, whether the new one *)
(* has the base, the address each attempt or landing in flight holds, and  *)
(* the move's answer as its output gives it. A step whose answer or state  *)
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
  /\ said = TraceLog[k].said

MatchNextState(k) ==
  /\ repo' = TraceLog[k].repo
  /\ phase' = TraceLog[k].phase
  /\ pin' = TraceLog[k].pin
  /\ headed' = TraceLog[k].headed
  /\ at' = TraceLog[k].at
  /\ readable' = TraceLog[k].readable
  /\ said' = TraceLog[k].said

TraceAction(k) ==
  LET a  == TraceLog[k].action
      c  == TraceLog[k].card
      ok == TraceLog[k].ok
  IN CASE a = "Take"     -> Take(c)
       [] a = "Push"     -> Push(c)
       [] a = "Finish"   -> Finish(c)
       [] a = "Withdraw" -> Withdraw(c)
       [] a = "Merge"    -> Merge(c)
       [] a = "Settle"   -> Settle(c, ok)
       [] a = "Mirror"   -> Mirror(c)
       [] a = "Ready"    -> Ready
       [] a = "Lose"     -> Lose
       [] a = "Move"     -> Move(ok)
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
