----------------------------- MODULE StreamMove -----------------------------
(***************************************************************************)
(* A stream moved to another repository: `nova-sprint stream set <s>       *)
(* --repo <r>` (modules/verbs/stream.go runStreamSet, repoHeld,            *)
(* repoPinned, headsAt), and the work of its cards around it.              *)
(*                                                                         *)
(* The stream's repository is old until a move makes it new; there is one  *)
(* move (a move back is another move, the same rule). A producer rests     *)
(* (waiting, ready or review: nothing in flight), is working (its work     *)
(* consumer took it), is reading (a read of its head was cut), is merging  *)
(* (the landing has it) or is landed. An attempt or a read holds the       *)
(* address its take receipt named (pin), which the worker pushes and       *)
(* fetches at and never changes (edge/worker runner.go jobRemote_internal);*)
(* a landing holds the repository it cloned for every pass (run/edges.go   *)
(* land). A head a producer records is at a repository when its branch's   *)
(* tip is there, or the head is on that tip or on the base there (at).     *)
(* Finish reads the head at the stream's repository as the store has it   *)
(* then (verbs/head.go headReady). The deal and the read cut start no      *)
(* consumer in a held stream (card move.go stream).                        *)
(*                                                                         *)
(* The coordinator holds and unholds the stream, copies a card's branch to *)
(* the new repository (Mirror) and makes it readable with the base on it   *)
(* (Ready); the old repository may be deleted at any time (Lose: the case  *)
(* that made the move needed).                                             *)
(*                                                                         *)
(* The move is two steps, as the verb is: MoveRead plans on what it read   *)
(* and answers, in the code's order, unheld (the stream is not held),      *)
(* pinned (a producer working, reading or merging), unreadable (the new    *)
(* repository cannot be read or has no base), unreachable (a resting       *)
(* producer's recorded head is not there) or ok; MoveCommit commits an ok  *)
(* plan unless its fence moved since (touched: a write to the stream, or   *)
(* to a card it read, whose gen moves), when it is fenced and the verb     *)
(* reads again. A read cut moves no gen the plan read (it adds a consumer  *)
(* and leaves its producer's gen), so the fence cannot see it: only the    *)
(* hold keeps it out.                                                      *)
(*                                                                         *)
(* InFlightAtStream: an attempt, a read or a landing in flight acts at the *)
(* stream's repository. HeadsAtStream: once moved, every recorded head of  *)
(* a producer not landed is at the stream's repository. Break names one   *)
(* reversed witness (StreamMove*.cfg, run by ci-tlc.sh): "nopin" moves     *)
(* with work in flight, "noheld" moves an unheld stream, so a read cut     *)
(* between the read and the commit stays at the old repository (each     *)
(* breaks InFlightAtStream), "noreach" moves without the heads             *)
(* (HeadsAtStream fails). StreamMoveNever*.cfg are reach checks: a move,   *)
(* each refusal, and a fenced commit happen. StreamMoveTrace.tla binds the *)
(* code.                                                                   *)
(***************************************************************************)
EXTENDS TLC

CONSTANTS
  Cards,  \* the stream's producers
  Break   \* "none", or the reversed witness (above)

None     == "none"
Repos    == {"old", "new"}
Phases   == {"rest", "working", "reading", "merging", "landed"}
InFlight == {"working", "reading", "merging"}
Saids    == {"none", "ok", "unheld", "pinned", "unreadable", "unreachable", "fenced"}

VARIABLES
  repo,      \* the stream's repository, as the store has it
  phase,     \* each producer's phase (above)
  pin,       \* the repository an attempt, a read or a landing in flight holds; None at rest
  headed,    \* the producer has a recorded head
  at,        \* at[r]: the producers whose head is at repository r
  readable,  \* the new repository reads from this host, with the base on it
  held,      \* the stream is held
  plan,      \* the move's plan between its read and its commit: "ok", or None
  touched,   \* since the plan's read, a write its fence sees (ghost)
  said       \* the last move step's answer; "none" after any other step

vars == <<repo, phase, pin, headed, at, readable, held, plan, touched, said>>

TypeOK ==
  /\ repo \in Repos
  /\ phase \in [Cards -> Phases]
  /\ pin \in [Cards -> Repos \cup {None}]
  /\ headed \in [Cards -> BOOLEAN]
  /\ at \in [Repos -> SUBSET Cards]
  /\ readable \in BOOLEAN
  /\ held \in BOOLEAN
  /\ plan \in {"ok", None}
  /\ touched \in BOOLEAN
  /\ said \in Saids

\* Any resting sprint at the old repository: some producers have recorded
\* heads there, the new repository may already hold some of them.
Init ==
  /\ repo = "old"
  /\ phase = [c \in Cards |-> "rest"]
  /\ pin = [c \in Cards |-> None]
  /\ headed \in [Cards -> BOOLEAN]
  /\ at \in {a \in [Repos -> SUBSET Cards] : \A c \in Cards : headed[c] => c \in a["old"]}
  /\ readable \in BOOLEAN
  /\ held \in BOOLEAN
  /\ plan = None
  /\ touched = FALSE
  /\ said = "none"

\* A step of the sprint around the move: f is whether the plan's fence sees it.
Env(f) ==
  /\ touched' = (touched \/ f)
  /\ said' = "none"
  /\ UNCHANGED plan

\* The deal: a work consumer of c takes it; its receipt names the stream's
\* repository. The producer's gen moves.
Take(c) ==
  /\ ~held
  /\ phase[c] = "rest"
  /\ phase' = [phase EXCEPT ![c] = "working"]
  /\ pin' = [pin EXCEPT ![c] = repo]
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, headed, at, readable, held>>

\* A read of c's head is cut: a new consumer, its producer's gen unmoved.
ReadCut(c) ==
  /\ ~held
  /\ phase[c] = "rest"
  /\ headed[c]
  /\ phase' = [phase EXCEPT ![c] = "reading"]
  /\ pin' = [pin EXCEPT ![c] = repo]
  /\ Env(FALSE)
  /\ UNCHANGED <<repo, headed, at, readable, held>>

\* The read reports: its consumer's gen moves.
ReadDone(c) ==
  /\ phase[c] = "reading"
  /\ phase' = [phase EXCEPT ![c] = "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, headed, at, readable, held>>

\* The attempt pushes its branch at the address it holds.
Push(c) ==
  /\ phase[c] = "working"
  /\ at' = [at EXCEPT ![pin[c]] = @ \cup {c}]
  /\ Env(FALSE)
  /\ UNCHANGED <<repo, phase, pin, headed, readable, held>>

\* Finish is admitted only with the head at the stream's repository.
Finish(c) ==
  /\ phase[c] = "working"
  /\ c \in at[repo]
  /\ phase' = [phase EXCEPT ![c] = "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ headed' = [headed EXCEPT ![c] = TRUE]
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, at, readable, held>>

\* The attempt ends without a head (a hold withdraws it, or it fails).
Withdraw(c) ==
  /\ phase[c] = "working"
  /\ phase' = [phase EXCEPT ![c] = "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, headed, at, readable, held>>

\* The landing takes a producer with a head, at the stream's repository.
Merge(c) ==
  /\ phase[c] = "rest"
  /\ headed[c]
  /\ phase' = [phase EXCEPT ![c] = "merging"]
  /\ pin' = [pin EXCEPT ![c] = repo]
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, headed, at, readable, held>>

\* The landing ends: landed at the repository it holds, or back to rest (a
\* land judgement's fix).
Settle(c, landed) ==
  /\ phase[c] = "merging"
  /\ phase' = [phase EXCEPT ![c] = IF landed THEN "landed" ELSE "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, headed, at, readable, held>>

\* The coordinator pushes c's branch from the old repository to the new.
Mirror(c) ==
  /\ c \in at["old"]
  /\ c \notin at["new"]
  /\ at' = [at EXCEPT !["new"] = @ \cup {c}]
  /\ Env(FALSE)
  /\ UNCHANGED <<repo, phase, pin, headed, readable, held>>

\* The new repository made readable from this host, the base pushed to it.
Ready ==
  /\ ~readable
  /\ readable' = TRUE
  /\ Env(FALSE)
  /\ UNCHANGED <<repo, phase, pin, headed, at, held>>

\* The old repository deleted.
Lose ==
  /\ at["old"] # {}
  /\ at' = [at EXCEPT !["old"] = {}]
  /\ Env(FALSE)
  /\ UNCHANGED <<repo, phase, pin, headed, readable, held>>

\* The coordinator holds or unholds the stream: a stream write.
Hold(h) ==
  /\ held # h
  /\ held' = h
  /\ Env(TRUE)
  /\ UNCHANGED <<repo, phase, pin, headed, at, readable>>

Unheld      == Break # "noheld" /\ ~held
Pinned      == Break # "nopin" /\ \E c \in Cards : phase[c] \in InFlight
Unreachable == Break # "noreach" /\ \E c \in Cards : phase[c] = "rest" /\ headed[c] /\ c \notin at["new"]

\* The move's answer, in the code's order: repoHeld and repoPinned before
\* the admission (admitStream: readable, the base), headsAt after it.
Answer == CASE Unheld      -> "unheld"
            [] Pinned      -> "pinned"
            [] ~readable   -> "unreadable"
            [] Unreachable -> "unreachable"
            [] OTHER       -> "ok"

\* stream set --repo reads and plans; a refusal ends it.
MoveRead ==
  /\ repo = "old"
  /\ plan = None
  /\ said' = Answer
  /\ plan' = IF Answer = "ok" THEN "ok" ELSE None
  /\ touched' = FALSE
  /\ UNCHANGED <<repo, phase, pin, headed, at, readable, held>>

\* Its commit: ok is whether the code moved the stream; a fenced one reads
\* again.
MoveCommit(ok) ==
  /\ plan = "ok"
  /\ ok = ~touched
  /\ repo' = IF ok THEN "new" ELSE repo
  /\ said' = IF ok THEN "ok" ELSE "fenced"
  /\ plan' = None
  /\ touched' = FALSE
  /\ UNCHANGED <<phase, pin, headed, at, readable, held>>

Next ==
  \/ \E c \in Cards : Take(c) \/ ReadCut(c) \/ ReadDone(c) \/ Push(c) \/ Finish(c) \/ Withdraw(c) \/ Merge(c) \/ Mirror(c)
  \/ \E c \in Cards, l \in BOOLEAN : Settle(c, l)
  \/ Ready \/ Lose
  \/ \E h \in BOOLEAN : Hold(h)
  \/ MoveRead
  \/ \E ok \in BOOLEAN : MoveCommit(ok)

Spec == Init /\ [][Next]_vars

InFlightAtStream == \A c \in Cards : phase[c] \in InFlight => pin[c] = repo

HeadsAtStream == repo = "new" => \A c \in Cards : phase[c] # "landed" /\ headed[c] => c \in at["new"]

\* Reach checks: each must be violated.
NeverMoved              == repo = "old"
NeverRefusedUnheld      == said # "unheld"
NeverRefusedPinned      == said # "pinned"
NeverRefusedUnreadable  == said # "unreadable"
NeverRefusedUnreachable == said # "unreachable"
NeverFenced             == said # "fenced"
=============================================================================
