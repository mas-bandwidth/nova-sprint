----------------------------- MODULE WorkerForge -----------------------------
(***************************************************************************)
(* Which rows may work a card, by its stream's forge and the worker's      *)
(* credential (2026-12-11: GH_GATE_TOKEN was taken off the bench seats,    *)
(* and every worker refused to start).                                     *)
(*                                                                         *)
(* A stream's forge is github or none (forgejo is none here: its clone URL *)
(* carries the bench's own access, and its API work is the run's). A       *)
(* worker needs GH_GATE_TOKEN in its environment to work a github card     *)
(* (store.WorkerCredential); it starts without it all the same and works   *)
(* the rest (worker serve.go Config.Check, Config.Forges). Its heartbeat   *)
(* advertises the forges it can work (beat --forges; store Row.Forges),    *)
(* which a new session clears (PutRow) until its first beat.               *)
(*                                                                         *)
(* Three guards keep a github card from a worker without the token:        *)
(*   the deal (steps tick.go candidates, worksForge: Eligible) gives a     *)
(*     card only to a friend row or a worker that advertised its forge;    *)
(*   the take verb (verbs take.go heldBy: TakeGuard) refuses a worker row  *)
(*     whose advertisement lacks the card's forge, before acknowledging;   *)
(*   the worker's pass (worker pass.go planPass_internal, prepare_internal,*)
(*     giveBack_internal) gives back, untaken, a card whose forge (next's, *)
(*     then the take receipt's) it cannot work.                            *)
(* A stream's forge may change at any time (stream set --forge, allowed    *)
(* with work in flight), so the forge the pass read may not be the one the *)
(* take sees: Read and Take are separate steps.                            *)
(*                                                                         *)
(* A card (one producer of its own stream) is free, dealt to a row (held,  *)
(* not taken), read by its worker's pass (reading: the pass will take it), *)
(* or taken (acknowledged). Release gives it back to the dealer. A         *)
(* worker's Restart is its unhook (its hand given back), a new environment *)
(* (the token granted or taken) and a hook with no advertisement.          *)
(*                                                                         *)
(* TakenOnlyWithToken: a worker without the token never takes a card whose *)
(* forge, at the take, is github. DealtOnlyEligible: no deal goes to a row *)
(* that cannot work the card's forge as it is at the deal. GivenBack: a    *)
(* card dealt to a worker that cannot work it does not stay in its hand.   *)
(* Break names one reversed witness (WorkerForge*.cfg, run by ci-tlc.sh):  *)
(* "notake" drops the take verb's guard, so a forge set to github between  *)
(* the pass's read and its take is taken by a worker without the token     *)
(* (TakenOnlyWithToken fails: the reversed witness the change was asked    *)
(* for); "nodeal" deals to any row (DealtOnlyEligible fails); "nopass"     *)
(* drops the pass's checks, so the take is refused forever and the card    *)
(* stays in the hand (GivenBack fails); "oldstart" is the code before:     *)
(* a worker without the token does not start, so no tokenless worker ever  *)
(* works (WorkerForgeOldStart: NeverTokenlessTakes holds there and is      *)
(* violated in the model). WorkerForgeNever*.cfg are reach checks.         *)
(* WorkerForgeTrace.tla binds the code (verbs workerforge_trace_test.go).  *)
(***************************************************************************)
EXTENDS TLC

CONSTANTS
  Workers,  \* bench rows (nova-config machines): they beat
  Friends,  \* friend rows: their own credentials, never a beat
  Cards,    \* producers, each on a stream of its own
  Break     \* "none", or a reversed witness (above)

None   == "none"
Rows   == Workers \cup Friends
Forges == {"github", "none"}
Phases == {"free", "dealt", "reading", "taken"}
Saids  == {"none", "dealt", "given back", "refused", "taken"}

VARIABLES
  token,     \* token[w]: GH_GATE_TOKEN is in worker w's environment
  adv,       \* adv[w]: the forges w's row advertised in this session ({} none yet)
  up,        \* up[w]: w's worker runs (it started)
  forge,     \* forge[c]: c's stream's forge
  holder,    \* holder[c]: the row c is dealt to; None when free
  phase,     \* phase[c]
  seen,      \* seen[c]: the forge c's pass read (next), while reading
  takenAt,   \* takenAt[c]: the forge c had when it was taken; None otherwise
  badDeal,   \* a deal went to a row that could not work the card (ghost)
  said       \* the last step's outcome; "none" after any step that says nothing

vars == <<token, adv, up, forge, holder, phase, seen, takenAt, badDeal, said>>

TypeOK ==
  /\ token \in [Workers -> BOOLEAN]
  /\ adv \in [Workers -> SUBSET Forges]
  /\ up \in [Workers -> BOOLEAN]
  /\ forge \in [Cards -> Forges]
  /\ holder \in [Cards -> Rows \cup {None}]
  /\ phase \in [Cards -> Phases]
  /\ seen \in [Cards -> Forges \cup {None}]
  /\ takenAt \in [Cards -> Forges \cup {None}]
  /\ badDeal \in BOOLEAN
  /\ said \in Saids

\* store.WorkerCredential: only github needs one.
Needs(f) == f = "github"

\* store.WorkerForges: what a worker with or without the token advertises.
WorkerForges(t) == IF t THEN Forges ELSE Forges \ {"github"}

\* store.Workable: the worker's own view, from its environment.
Workable(w, f) == ~Needs(f) \/ token[w]

\* steps worksForge, verbs heldBy: the store's view, from the advertisement.
Eligible(r, f) == IF r \in Friends THEN TRUE ELSE ~Needs(f) \/ f \in adv[r]

\* A worker runs only if it starts: the code before refused without the token.
CanStart(t) == Break # "oldstart" \/ t

Init ==
  /\ token \in [Workers -> BOOLEAN]
  /\ adv = [w \in Workers |-> {}]
  /\ up = [w \in Workers |-> CanStart(token[w])]
  /\ forge \in [Cards -> Forges]
  /\ holder = [c \in Cards |-> None]
  /\ phase = [c \in Cards |-> "free"]
  /\ seen = [c \in Cards |-> None]
  /\ takenAt = [c \in Cards |-> None]
  /\ badDeal = FALSE
  /\ said = "none"

Live(r) == IF r \in Friends THEN TRUE ELSE up[r]

\* The worker's heartbeat: the forges its environment can work.
Beat(w) ==
  /\ up[w]
  /\ adv[w] # WorkerForges(token[w])
  /\ adv' = [adv EXCEPT ![w] = WorkerForges(token[w])]
  /\ said' = "none"
  /\ UNCHANGED <<token, up, forge, holder, phase, seen, takenAt, badDeal>>

\* stream set --forge on c's stream, with or without work in flight.
SetForge(c, f) ==
  /\ forge[c] # f
  /\ forge' = [forge EXCEPT ![c] = f]
  /\ said' = "none"
  /\ UNCHANGED <<token, adv, up, holder, phase, seen, takenAt, badDeal>>

\* The worker restarts with the token granted (t) or not: its unhook gives
\* its hand back, its new session has advertised nothing yet.
Restart(w, t) ==
  /\ token' = [token EXCEPT ![w] = t]
  /\ up' = [up EXCEPT ![w] = CanStart(t)]
  /\ adv' = [adv EXCEPT ![w] = {}]
  /\ holder' = [c \in Cards |-> IF holder[c] = w THEN None ELSE holder[c]]
  /\ phase' = [c \in Cards |-> IF holder[c] = w THEN "free" ELSE phase[c]]
  /\ seen' = [c \in Cards |-> IF holder[c] = w THEN None ELSE seen[c]]
  /\ takenAt' = [c \in Cards |-> IF holder[c] = w THEN None ELSE takenAt[c]]
  /\ said' = "none"
  /\ UNCHANGED <<forge, badDeal>>

\* The tick deals c to row r.
Deal(c, r) ==
  /\ phase[c] = "free"
  /\ Live(r)
  /\ Break = "nodeal" \/ Eligible(r, forge[c])
  /\ holder' = [holder EXCEPT ![c] = r]
  /\ phase' = [phase EXCEPT ![c] = "dealt"]
  /\ badDeal' = (badDeal \/ ~Eligible(r, forge[c]))
  /\ said' = "dealt"
  /\ UNCHANGED <<token, adv, up, forge, seen, takenAt>>

\* A friend takes its card with its own credentials (the take verb's guard
\* does not ask a friend row).
FriendTake(c) ==
  /\ phase[c] = "dealt"
  /\ holder[c] \in Friends
  /\ phase' = [phase EXCEPT ![c] = "taken"]
  /\ takenAt' = [takenAt EXCEPT ![c] = forge[c]]
  /\ said' = "taken"
  /\ UNCHANGED <<token, adv, up, forge, holder, seen, badDeal>>

GiveBack(c) ==
  /\ holder' = [holder EXCEPT ![c] = None]
  /\ phase' = [phase EXCEPT ![c] = "free"]
  /\ seen' = [seen EXCEPT ![c] = None]
  /\ takenAt' = [takenAt EXCEPT ![c] = None]
  /\ said' = "given back"
  /\ UNCHANGED <<token, adv, up, forge, badDeal>>

PassChecks == Break # "nopass"

\* The worker's pass reads its hand (next --json, with each card's forge):
\* a card whose forge it cannot work is given back, untaken; another is
\* read for its take.
Read(c) ==
  LET w == holder[c] IN
  /\ phase[c] = "dealt"
  /\ w \in Workers
  /\ up[w]
  /\ IF PassChecks /\ ~Workable(w, forge[c])
       THEN GiveBack(c)
       ELSE /\ phase' = [phase EXCEPT ![c] = "reading"]
            /\ seen' = [seen EXCEPT ![c] = forge[c]]
            /\ said' = "none"
            /\ UNCHANGED <<token, adv, up, forge, holder, takenAt, badDeal>>

TakeGuard(w, c) == Break = "notake" \/ Eligible(w, forge[c])

\* The take verb, then the worker's check of the receipt's forge: refused
\* (the card stays read, the next pass tries again), taken, or taken and
\* given back at once when the receipt names a forge the worker cannot work.
Take(c) ==
  LET w == holder[c] IN
  /\ phase[c] = "reading"
  /\ IF ~TakeGuard(w, c)
       THEN /\ phase' = [phase EXCEPT ![c] = "dealt"]
            /\ seen' = [seen EXCEPT ![c] = None]
            /\ said' = "refused"
            /\ UNCHANGED <<token, adv, up, forge, holder, takenAt, badDeal>>
       ELSE /\ phase' = [phase EXCEPT ![c] = "taken"]
            /\ takenAt' = [takenAt EXCEPT ![c] = forge[c]]
            /\ seen' = [seen EXCEPT ![c] = None]
            /\ said' = "taken"
            /\ UNCHANGED <<token, adv, up, forge, holder, badDeal>>

\* The receipt named a forge the worker cannot work (set since next): it
\* gives the card back before staging anything.
ReceiptBack(c) ==
  LET w == holder[c] IN
  /\ phase[c] = "taken"
  /\ w \in Workers
  /\ PassChecks
  /\ ~Workable(w, takenAt[c])
  /\ GiveBack(c)

\* The card ends (finished, failed or withdrawn): free for another deal.
End(c) ==
  /\ phase[c] = "taken"
  /\ holder' = [holder EXCEPT ![c] = None]
  /\ phase' = [phase EXCEPT ![c] = "free"]
  /\ takenAt' = [takenAt EXCEPT ![c] = None]
  /\ said' = "none"
  /\ UNCHANGED <<token, adv, up, forge, seen, badDeal>>

Next ==
  \/ \E w \in Workers : Beat(w) \/ \E t \in BOOLEAN : Restart(w, t)
  \/ \E c \in Cards, f \in Forges : SetForge(c, f)
  \/ \E c \in Cards, r \in Rows : Deal(c, r)
  \/ \E c \in Cards : FriendTake(c) \/ Read(c) \/ Take(c) \/ ReceiptBack(c) \/ End(c)

Spec == Init /\ [][Next]_vars

\* The worker's own steps are fair: a pass reads and takes what it holds,
\* and gives back what it cannot work.
Fairness == \A c \in Cards : WF_vars(Read(c)) /\ WF_vars(Take(c)) /\ WF_vars(ReceiptBack(c))

FairSpec == Spec /\ Fairness

\* The safety the change keeps: no worker without the token takes a github card.
TakenOnlyWithToken ==
  \A c \in Cards : (phase[c] = "taken" /\ holder[c] \in Workers /\ takenAt[c] = "github") => token[holder[c]]

DealtOnlyEligible == ~badDeal

\* A card in the hand of a worker that cannot work it leaves that hand (the
\* forge and the worker's environment held still: a change of either is a
\* new case).
Stuck(c, w) == holder[c] = w /\ phase[c] \in {"dealt", "reading"} /\ ~Workable(w, forge[c])
GivenBack == \A c \in Cards, w \in Workers : Stuck(c, w) ~> ~Stuck(c, w)

\* Reach checks: each must be violated.
NeverTokenlessTakes == \A c \in Cards : ~(phase[c] = "taken" /\ holder[c] \in Workers /\ ~token[holder[c]])
NeverGitHubTaken    == \A c \in Cards : ~(phase[c] = "taken" /\ holder[c] \in Workers /\ takenAt[c] = "github")
NeverGivenBack      == said # "given back"
NeverRefused        == said # "refused"
=============================================================================
