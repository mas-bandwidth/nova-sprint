----------------------------- MODULE WorkBoard -----------------------------
(***************************************************************************)
(* The work board (modules/verbs/workboard.go): a shared list of ad-hoc    *)
(* items between friends, outside the sprint (no stream, tier, policy,     *)
(* review or deal). Each item is a data version work:<id> in the store;    *)
(* every verb plans on a read of the board and commits one op fenced on    *)
(* "no policy or data version written since the read" (UnchangedSince      *)
(* Policies), planned again on a refusal (apply.go fenced). A claim is the *)
(* read (Read) and the fenced commit (Commit): with Fenced the commit      *)
(* applies only when the item is still claimable by that friend at the     *)
(* commit, as the fence makes it; without, it applies on the stale read    *)
(* (witness WorkBoardDoubleClaim.cfg).                                     *)
(*                                                                         *)
(* An item is open, claimed (a holder and a lease), blocked (on a need),   *)
(* done or dropped. A claim's lease runs out (Expire: the holder went      *)
(* away) and the item is claimable again by anyone it is for, without a    *)
(* tick: claimable is read at each verb. An item for one friend is         *)
(* claimable only by that friend.                                          *)
(*                                                                         *)
(* "Whenever a friend hits a wall, they just stop" (Glenn, 2026-11-30):    *)
(* done and block each claim the friend's next claimable item in the same  *)
(* op and print it, so a friend at a wall blocks the item with its need    *)
(* and is handed the next one. OffersNext: no done or block reply is       *)
(* empty while an item was claimable by that friend. With StopAtWall the   *)
(* reply is always empty, the old way (witness WorkBoardStops.cfg).        *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
  Friends,     \* the friends using the board
  Items,       \* item ids (each added at most once)
  Fenced,      \* a claim's commit re-checks the item (the store's fence)
  StopAtWall   \* done and block hand back nothing (the old way)

None   == "none"
Anyone == "anyone"
States == {"unadded", "open", "claimed", "blocked", "done", "dropped"}

VARIABLES
  st,       \* item -> state
  for,      \* item -> the friend it is for, or Anyone
  holder,   \* item -> its holder, None when not claimed
  lease,    \* item -> friend -> that friend's lease on it is live
  pending,  \* friend -> the item its claim read as claimable, None
  reply,    \* friend -> the item its last done or block handed back, None
  missed,   \* friend -> its last done or block handed back nothing while an item was claimable
  claims,   \* ghost: item -> the friends that have claimed it, in any lease
  unblocked, \* ghost: the items unblocked at least once
  woken      \* the items whose friend was sent the one wake: added or unblocked for one friend

vars == <<st, for, holder, lease, pending, reply, missed, claims, unblocked, woken>>

\* f's live lease on i: its claim stands
Live(i, f) == lease[i][f]

\* i is claimable by f: open, or claimed with no live lease, and for f or anyone
Claimable(i, f) ==
  /\ \/ st[i] = "open"
     \/ st[i] = "claimed" /\ \A g \in Friends : ~Live(i, g)
  /\ for[i] \in {Anyone, f}

\* f may finish or block i: it holds it with a live lease, or it is claimable by f
Mine(i, f) == (st[i] = "claimed" /\ holder[i] = f /\ Live(i, f)) \/ Claimable(i, f)

NoLeases == [g \in Friends |-> FALSE]
Only(f)  == [g \in Friends |-> g = f]

TypeOK ==
  /\ st \in [Items -> States]
  /\ for \in [Items -> Friends \cup {Anyone}]
  /\ holder \in [Items -> Friends \cup {None}]
  /\ lease \in [Items -> [Friends -> BOOLEAN]]
  /\ pending \in [Friends -> Items \cup {None}]
  /\ reply \in [Friends -> Items \cup {None}]
  /\ missed \in [Friends -> BOOLEAN]
  /\ claims \in [Items -> SUBSET Friends]
  /\ unblocked \subseteq Items
  /\ woken \subseteq Items

Init ==
  /\ st = [i \in Items |-> "unadded"]
  /\ for = [i \in Items |-> Anyone]
  /\ holder = [i \in Items |-> None]
  /\ lease = [i \in Items |-> NoLeases]
  /\ pending = [f \in Friends |-> None]
  /\ reply = [f \in Friends |-> None]
  /\ missed = [f \in Friends |-> FALSE]
  /\ claims = [i \in Items |-> {}]
  /\ unblocked = {}
  /\ woken = {}

\* work add: any friend adds an item, for anyone or for one friend
Add(i, who) ==
  /\ st[i] = "unadded"
  /\ st' = [st EXCEPT ![i] = "open"]
  /\ for' = [for EXCEPT ![i] = who]
  /\ woken' = IF who # Anyone THEN woken \cup {i} ELSE woken
  /\ UNCHANGED <<holder, lease, pending, reply, missed, claims, unblocked>>

\* work next, its read: f picks an item claimable now
Read(f, i) ==
  /\ pending[f] = None
  /\ Claimable(i, f)
  /\ pending' = [pending EXCEPT ![f] = i]
  /\ UNCHANGED <<st, for, holder, lease, reply, missed, claims, unblocked, woken>>

\* f's claim of i takes i: holder f, f's lease the only live one
Take(i, f) ==
  /\ st' = [st EXCEPT ![i] = "claimed"]
  /\ holder' = [holder EXCEPT ![i] = f]
  /\ lease' = [lease EXCEPT ![i] = IF Fenced THEN Only(f) ELSE [lease[i] EXCEPT ![f] = TRUE]]
  /\ claims' = [claims EXCEPT ![i] = @ \cup {f}]

\* work next, its commit: fenced, it applies only while i is still
\* claimable by f (a write between refuses it, and the replan reads again);
\* unfenced, on the stale read
Commit(f) ==
  /\ pending[f] # None
  /\ LET i == pending[f] IN
       IF Fenced /\ ~Claimable(i, f)
       THEN UNCHANGED <<st, holder, lease, claims>>
       ELSE Take(i, f)
  /\ pending' = [pending EXCEPT ![f] = None]
  /\ UNCHANGED <<for, reply, missed, unblocked, woken>>

\* the next item done or block hands f in the same op: one claimable by f
\* once i has left f's hands, or None when there is none (or StopAtWall)
HandNext(f, i, rest) ==
  LET open == {j \in Items \ {i} : Claimable(j, f)} IN
  IF StopAtWall \/ open = {}
  THEN /\ reply' = [reply EXCEPT ![f] = None]
       /\ missed' = [missed EXCEPT ![f] = open # {}]
       /\ st' = rest
       /\ holder' = [holder EXCEPT ![i] = None]
       /\ lease' = [lease EXCEPT ![i] = NoLeases]
       /\ UNCHANGED claims
  ELSE \E j \in open :
       /\ reply' = [reply EXCEPT ![f] = j]
       /\ missed' = [missed EXCEPT ![f] = FALSE]
       /\ st' = [rest EXCEPT ![j] = "claimed"]
       /\ holder' = [holder EXCEPT ![i] = None, ![j] = f]
       /\ lease' = [lease EXCEPT ![i] = NoLeases, ![j] = Only(f)]
       /\ claims' = [claims EXCEPT ![j] = @ \cup {f}]

\* work done: f finishes an item it holds (or may claim), and is handed the next
Done(f, i) ==
  /\ Mine(i, f)
  /\ HandNext(f, i, [st EXCEPT ![i] = "done"])
  /\ UNCHANGED <<for, pending, unblocked, woken>>

\* work block: f releases an item it holds as blocked, with its need, and is
\* handed the next
Block(f, i) ==
  /\ Mine(i, f)
  /\ HandNext(f, i, [st EXCEPT ![i] = "blocked"])
  /\ UNCHANGED <<for, pending, unblocked, woken>>

\* work unblock: anyone returns a blocked item to the claimable pool
Unblock(i) ==
  /\ st[i] = "blocked"
  /\ st' = [st EXCEPT ![i] = "open"]
  /\ unblocked' = unblocked \cup {i}
  /\ woken' = IF for[i] # Anyone THEN woken \cup {i} ELSE woken
  /\ UNCHANGED <<for, holder, lease, pending, reply, missed, claims>>

\* work drop: anyone drops an item not final; its holder's lease ends
Drop(i) ==
  /\ st[i] \in {"open", "claimed", "blocked"}
  /\ st' = [st EXCEPT ![i] = "dropped"]
  /\ holder' = [holder EXCEPT ![i] = None]
  /\ lease' = [lease EXCEPT ![i] = NoLeases]
  /\ UNCHANGED <<for, pending, reply, missed, claims, unblocked, woken>>

\* time: a holder's lease runs out (it went away, or did not renew)
Expire(i, f) ==
  /\ lease[i][f]
  /\ lease' = [lease EXCEPT ![i][f] = FALSE]
  /\ UNCHANGED <<st, for, holder, pending, reply, missed, claims, unblocked, woken>>

\* work renew: the holder's lease starts again, while no one else claimed it
Renew(i, f) ==
  /\ st[i] = "claimed" /\ holder[i] = f /\ ~lease[i][f]
  /\ \A g \in Friends : ~Live(i, g)
  /\ lease' = [lease EXCEPT ![i] = Only(f)]
  /\ UNCHANGED <<st, for, holder, pending, reply, missed, claims, unblocked, woken>>

Next ==
  \/ \E i \in Items, who \in Friends \cup {Anyone} : Add(i, who)
  \/ \E f \in Friends, i \in Items : Read(f, i)
  \/ \E f \in Friends : Commit(f)
  \/ \E f \in Friends, i \in Items : Done(f, i) \/ Block(f, i) \/ Expire(i, f) \/ Renew(i, f)
  \/ \E i \in Items : Unblock(i) \/ Drop(i)

Spec == Init /\ [][Next]_vars

---------------------------------------------------------------------------
\* No item has two live claims: never two friends working one item.
OneLiveClaim == \A i \in Items : Cardinality({f \in Friends : Live(i, f)}) <= 1

\* A live lease is the holder's, on a claimed item.
LeaseIsHolders == \A i \in Items, f \in Friends : Live(i, f) => st[i] = "claimed" /\ holder[i] = f

\* An item for one friend is only ever claimed by that friend.
ForRespected == \A i \in Items : for[i] # Anyone => claims[i] \subseteq {for[i]}

\* A blocked, done or dropped item has no holder and no live lease.
FinalUnheld == \A i \in Items : st[i] \in {"blocked", "done", "dropped"} => holder[i] = None /\ \A f \in Friends : ~Live(i, f)

\* Wake: an item open for one friend was announced to that friend, once, by
\* the add or unblock that made it so (work add --for, work unblock); an
\* item for anyone wakes no one, and a lease running out wakes no one (no
\* tick reads it).
AddressedWoken == \A i \in Items : st[i] = "open" /\ for[i] # Anyone => i \in woken

\* Never stop at a wall: no done or block reply is empty while something was claimable.
OffersNext == \A f \in Friends : ~missed[f]

\* Reach checks, each must be violated: an item is claimed by a second
\* friend after the first's lease ran out; an unblocked item is claimed
\* again; a done or block hands back an item.
NeverReclaimed == \A i \in Items : Cardinality(claims[i]) <= 1
NeverUnblockedClaimed == \A i \in unblocked : st[i] # "claimed"
NeverHandsNext == \A f \in Friends : reply[f] = None
=============================================================================
