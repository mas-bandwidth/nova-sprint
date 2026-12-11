----------------------------- MODULE StreamMove -----------------------------
(***************************************************************************)
(* A stream moved to another repository: `nova-sprint stream set <s>       *)
(* --repo <r>` (modules/verbs/stream.go runStreamSet, repoPinned,          *)
(* headsAt), and the work of its cards around it.                          *)
(*                                                                         *)
(* The stream's repository is old until a move makes it new; there is one  *)
(* move (a move back is another move, the same rule). A producer rests     *)
(* (waiting, ready or review: nothing in flight), is working (a consumer   *)
(* of it took the card), is merging (the landing has it) or is landed. An  *)
(* attempt holds the address its take receipt named (pin), which the       *)
(* worker pushes and fetches at and never changes (edge/worker runner.go   *)
(* jobRemote_internal); a landing holds the repository it cloned for its   *)
(* request on every pass (run/edges.go land). A head a producer records    *)
(* is at a repository when its branch's tip is there, or the head is on    *)
(* that tip or on the base there (at). Finish reads the head at the        *)
(* stream's repository as the store has it then (verbs/head.go headReady). *)
(*                                                                         *)
(* The coordinator copies a card's branch to the new repository (Mirror),  *)
(* makes it readable with the base on it (Ready), and the old repository   *)
(* may be deleted at any time (Lose: the case that made the move needed).  *)
(* A move is refused, in the code's order, while work is in flight         *)
(* (pinned: a producer working or merging), when the new repository        *)
(* cannot be read or has no base (unreadable), and while a resting         *)
(* producer's recorded head is not there (unreachable); otherwise it       *)
(* moves (ok). A refused move changes nothing.                             *)
(*                                                                         *)
(* InFlightAtStream: an attempt or a landing in flight acts at the         *)
(* stream's repository. HeadsAtStream: once moved, every recorded head of  *)
(* a producer not landed is at the stream's repository. Break names one   *)
(* reversed witness (StreamMove*.cfg, run by ci-tlc.sh): "nopin" moves     *)
(* with work in flight (InFlightAtStream fails), "noreach" without the     *)
(* heads (HeadsAtStream fails). StreamMoveNever*.cfg are reach checks: a   *)
(* move, and each refusal, happen. StreamMoveTrace.tla binds the code.     *)
(***************************************************************************)
EXTENDS TLC

CONSTANTS
  Cards,  \* the stream's producers
  Break   \* "none", or the reversed witness (above)

None   == "none"
Repos  == {"old", "new"}
Phases == {"rest", "working", "merging", "landed"}
Saids  == {"none", "ok", "pinned", "unreadable", "unreachable"}

VARIABLES
  repo,      \* the stream's repository, as the store has it
  phase,     \* each producer's phase (above)
  pin,       \* the repository an attempt or a landing in flight holds; None at rest
  headed,    \* the producer has a recorded head
  at,        \* at[r]: the producers whose head is at repository r
  readable,  \* the new repository reads from this host, with the base on it
  said       \* the last move's answer; "none" after any other step

vars == <<repo, phase, pin, headed, at, readable, said>>

TypeOK ==
  /\ repo \in Repos
  /\ phase \in [Cards -> Phases]
  /\ pin \in [Cards -> Repos \cup {None}]
  /\ headed \in [Cards -> BOOLEAN]
  /\ at \in [Repos -> SUBSET Cards]
  /\ readable \in BOOLEAN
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
  /\ said = "none"

\* A consumer of c takes it: its receipt names the stream's repository.
Take(c) ==
  /\ phase[c] = "rest"
  /\ phase' = [phase EXCEPT ![c] = "working"]
  /\ pin' = [pin EXCEPT ![c] = repo]
  /\ said' = "none"
  /\ UNCHANGED <<repo, headed, at, readable>>

\* The attempt pushes its branch at the address it holds.
Push(c) ==
  /\ phase[c] = "working"
  /\ at' = [at EXCEPT ![pin[c]] = @ \cup {c}]
  /\ said' = "none"
  /\ UNCHANGED <<repo, phase, pin, headed, readable>>

\* Finish is admitted only with the head at the stream's repository.
Finish(c) ==
  /\ phase[c] = "working"
  /\ c \in at[repo]
  /\ phase' = [phase EXCEPT ![c] = "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ headed' = [headed EXCEPT ![c] = TRUE]
  /\ said' = "none"
  /\ UNCHANGED <<repo, at, readable>>

\* The attempt ends without a head (a hold withdraws it, or it fails).
Withdraw(c) ==
  /\ phase[c] = "working"
  /\ phase' = [phase EXCEPT ![c] = "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ said' = "none"
  /\ UNCHANGED <<repo, headed, at, readable>>

\* The landing takes a producer with a head, at the stream's repository.
Merge(c) ==
  /\ phase[c] = "rest"
  /\ headed[c]
  /\ phase' = [phase EXCEPT ![c] = "merging"]
  /\ pin' = [pin EXCEPT ![c] = repo]
  /\ said' = "none"
  /\ UNCHANGED <<repo, headed, at, readable>>

\* The landing ends: landed at the repository it holds, or back to rest (a
\* land judgement's fix).
Settle(c, landed) ==
  /\ phase[c] = "merging"
  /\ phase' = [phase EXCEPT ![c] = IF landed THEN "landed" ELSE "rest"]
  /\ pin' = [pin EXCEPT ![c] = None]
  /\ said' = "none"
  /\ UNCHANGED <<repo, headed, at, readable>>

\* The coordinator pushes c's branch from the old repository to the new.
Mirror(c) ==
  /\ c \in at["old"]
  /\ c \notin at["new"]
  /\ at' = [at EXCEPT !["new"] = @ \cup {c}]
  /\ said' = "none"
  /\ UNCHANGED <<repo, phase, pin, headed, readable>>

\* The new repository made readable from this host, the base pushed to it.
Ready ==
  /\ ~readable
  /\ readable' = TRUE
  /\ said' = "none"
  /\ UNCHANGED <<repo, phase, pin, headed, at>>

\* The old repository deleted.
Lose ==
  /\ at["old"] # {}
  /\ at' = [at EXCEPT !["old"] = {}]
  /\ said' = "none"
  /\ UNCHANGED <<repo, phase, pin, headed, readable>>

Pinned      == Break # "nopin" /\ \E c \in Cards : phase[c] \in {"working", "merging"}
Unreachable == Break # "noreach" /\ \E c \in Cards : phase[c] = "rest" /\ headed[c] /\ c \notin at["new"]

\* The move's answer, in the code's order: repoPinned before the admission
\* (admitStream: readable, the base), headsAt after it.
Answer == CASE Pinned      -> "pinned"
            [] ~readable   -> "unreadable"
            [] Unreachable -> "unreachable"
            [] OTHER       -> "ok"

\* stream set --repo: ok is whether the code moved the stream.
Move(ok) ==
  /\ repo = "old"
  /\ ok = (Answer = "ok")
  /\ said' = Answer
  /\ repo' = IF ok THEN "new" ELSE repo
  /\ UNCHANGED <<phase, pin, headed, at, readable>>

Next ==
  \/ \E c \in Cards : Take(c) \/ Push(c) \/ Finish(c) \/ Withdraw(c) \/ Merge(c) \/ Mirror(c)
  \/ \E c \in Cards, l \in BOOLEAN : Settle(c, l)
  \/ Ready \/ Lose
  \/ \E ok \in BOOLEAN : Move(ok)

Spec == Init /\ [][Next]_vars

InFlightAtStream == \A c \in Cards : phase[c] \in {"working", "merging"} => pin[c] = repo

HeadsAtStream == repo = "new" => \A c \in Cards : phase[c] \in {"rest", "merging"} /\ headed[c] => c \in at["new"]

\* Reach checks: each must be violated.
NeverMoved             == repo = "old"
NeverRefusedPinned     == said # "pinned"
NeverRefusedUnreadable == said # "unreadable"
NeverRefusedUnreachable == said # "unreachable"
=============================================================================
