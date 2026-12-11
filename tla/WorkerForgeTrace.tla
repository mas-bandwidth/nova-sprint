------------------------- MODULE WorkerForgeTrace -------------------------
(***************************************************************************)
(* Trace validation of WorkerForge.tla: its next-state relation            *)
(* constrained to a recording of the code                                  *)
(* (modules/verbs/workerforge_trace_test.go). The walk deals with the      *)
(* run's ticker, runs each bench's pass as the worker's own runner over    *)
(* this package's verbs, beats with the runner's forges, restarts a worker *)
(* (unhook, a new environment, hook) and sets a stream's forge, also       *)
(* between a pass's next and its take. Each record names a step, its card, *)
(* its row, its argument (Restart: the token granted) and the state after, *)
(* read back from the store (each card's stream forge, holder and whether  *)
(* its take acknowledged it, each row's advertised forges) and the walk's  *)
(* own (each worker's environment, the forge a pass read, the forge at a   *)
(* take). A step whose state the model does not give has no successor:     *)
(* TraceMatched is violated and l is the last record matched.              *)
(***************************************************************************)
EXTENDS WorkerForge, Sequences, WorkerForgeTraceLog, TLC

VARIABLE l

traceVars == <<vars, l>>

MatchState(k) ==
  /\ token = TraceLog[k].token
  /\ adv = TraceLog[k].adv
  /\ forge = TraceLog[k].forge
  /\ holder = TraceLog[k].holder
  /\ phase = TraceLog[k].phase
  /\ seen = TraceLog[k].seen
  /\ takenAt = TraceLog[k].takenAt
  /\ said = TraceLog[k].said

MatchNextState(k) ==
  /\ token' = TraceLog[k].token
  /\ adv' = TraceLog[k].adv
  /\ forge' = TraceLog[k].forge
  /\ holder' = TraceLog[k].holder
  /\ phase' = TraceLog[k].phase
  /\ seen' = TraceLog[k].seen
  /\ takenAt' = TraceLog[k].takenAt
  /\ said' = TraceLog[k].said

TraceAction(k) ==
  LET a == TraceLog[k].action
      c == TraceLog[k].card
      r == TraceLog[k].row
  IN CASE a = "Deal"        -> Deal(c, r)
       [] a = "Beat"        -> Beat(r)
       [] a = "Restart"     -> Restart(r, TraceLog[k].ok)
       [] a = "SetForge"    -> SetForge(c, TraceLog[k].forge[c])
       [] a = "Read"        -> Read(c)
       [] a = "Take"        -> Take(c)
       [] a = "ReceiptBack" -> ReceiptBack(c)
       [] OTHER             -> FALSE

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
