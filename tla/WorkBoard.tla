----------------------------- MODULE WorkBoard -----------------------------
(***************************************************************************)
(* The work board (modules/verbs/workboard.go): a shared list of ad-hoc    *)
(* items between friends, outside the sprint (no stream, tier, policy,     *)
(* review or deal). Each item is a row of the store's table sprint.work    *)
(* (round 36); every verb plans on a read of the board and commits one op  *)
(* fenced on "no work item written since the read" (UnchangedSince Work),  *)
(* planned again on a refusal (apply.go fenced). A claim is the read       *)
(* (Read) and the fenced commit (Commit): with Fenced the commit applies   *)
(* only when the item is still claimable by that friend at the commit, as  *)
(* the fence makes it; without, it applies on the stale read (witness      *)
(* WorkBoardDoubleClaim.cfg).                                              *)
(*                                                                         *)
(* An item is open, claimed (a holder and a lease), blocked (on a need),   *)
(* done or dropped. A claim's lease runs out (Expire: the holder went      *)
(* away) and the item is claimable again by whoever it is for, without a   *)
(* tick: claimable is read at each verb. Renew starts a lease again while  *)
(* no one else claimed the item.                                           *)
(*                                                                         *)
(* "Whenever a friend hits a wall, they just stop" (Glenn, 2026-11-30):    *)
(* done and block hand the friend its next item in the same op: one it     *)
(* holds already (shown again, no write), else a claim of its next         *)
(* claimable item. OffersNext: no done or block reply is empty while the   *)
(* friend held or could claim another item. With StopAtWall the reply is   *)
(* always empty, the old way (witness WorkBoardStops.cfg).                 *)
(*                                                                         *)
(* The wake: an add or unblock of an item for one friend, by another,      *)
(* owes that friend one bus message, sent after the op commits (Wake) or   *)
(* lost (Lose: the send failed, or the process ended between the commit    *)
(* and the send; the verb says so, and the item stays on the board where   *)
(* next names it). Nothing else wakes, and nothing repeats a wake.         *)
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
\* an item's wake: none (for anyone), self (added or unblocked by the friend
\* it is for), owed (committed, not yet sent), sent, lost
Wakes  == {"none", "self", "owed", "sent", "lost"}

VARIABLES
  st,        \* item -> state
  for,       \* item -> the friend it is for, or Anyone
  holder,    \* item -> its holder, None when not claimed
  lease,     \* item -> friend -> that friend's lease on it is live
  pending,   \* friend -> the item its claim read as claimable, None
  reply,     \* friend -> the item its last done or block handed back, None
  missed,    \* friend -> its last done or block handed back nothing while it held or could claim one
  wake,      \* item -> its wake (Wakes), as its last add or unblock left it
  claims,    \* ghost: item -> the friends that have claimed it, in any lease
  unblocked, \* ghost: the items unblocked at least once
  renewed    \* ghost: the items whose lease was renewed at least once

vars == <<st, for, holder, lease, pending, reply, missed, wake, claims, unblocked, renewed>>

\* f's live lease on i: its claim stands
Live(i, f) == lease[i][f]

\* i is claimable by f: open, or claimed with no live lease, and for f or anyone
Claimable(i, f) ==
  /\ \/ st[i] = "open"
     \/ st[i] = "claimed" /\ \A g \in Friends : ~Live(i, g)
  /\ for[i] \in {Anyone, f}

\* f holds i: claimed by f with its lease live
Holds(i, f) == st[i] = "claimed" /\ holder[i] = f /\ Live(i, f)

\* f may finish or block i: it holds it, or it is claimable by f
Mine(i, f) == Holds(i, f) \/ Claimable(i, f)

NoLeases == [g \in Friends |-> FALSE]
Only(f)  == [g \in Friends |-> g = f]

\* the wake an add or unblock of i for who, by by, owes
WakeOf(who, by) == IF who = Anyone THEN "none" ELSE IF who = by THEN "self" ELSE "owed"

TypeOK ==
  /\ st \in [Items -> States]
  /\ for \in [Items -> Friends \cup {Anyone}]
  /\ holder \in [Items -> Friends \cup {None}]
  /\ lease \in [Items -> [Friends -> BOOLEAN]]
  /\ pending \in [Friends -> Items \cup {None}]
  /\ reply \in [Friends -> Items \cup {None}]
  /\ missed \in [Friends -> BOOLEAN]
  /\ wake \in [Items -> Wakes]
  /\ claims \in [Items -> SUBSET Friends]
  /\ unblocked \subseteq Items
  /\ renewed \subseteq Items

Init ==
  /\ st = [i \in Items |-> "unadded"]
  /\ for = [i \in Items |-> Anyone]
  /\ holder = [i \in Items |-> None]
  /\ lease = [i \in Items |-> NoLeases]
  /\ pending = [f \in Friends |-> None]
  /\ reply = [f \in Friends |-> None]
  /\ missed = [f \in Friends |-> FALSE]
  /\ wake = [i \in Items |-> "none"]
  /\ claims = [i \in Items |-> {}]
  /\ unblocked = {}
  /\ renewed = {}

\* work add: friend by adds an item, for anyone or for one friend
Add(i, who, by) ==
  /\ st[i] = "unadded"
  /\ st' = [st EXCEPT ![i] = "open"]
  /\ for' = [for EXCEPT ![i] = who]
  /\ wake' = [wake EXCEPT ![i] = WakeOf(who, by)]
  /\ UNCHANGED <<holder, lease, pending, reply, missed, claims, unblocked, renewed>>

\* the wake, after the commit: sent once, or lost
Wake(i) ==
  /\ wake[i] = "owed"
  /\ wake' = [wake EXCEPT ![i] = "sent"]
  /\ UNCHANGED <<st, for, holder, lease, pending, reply, missed, claims, unblocked, renewed>>

Lose(i) ==
  /\ wake[i] = "owed"
  /\ wake' = [wake EXCEPT ![i] = "lost"]
  /\ UNCHANGED <<st, for, holder, lease, pending, reply, missed, claims, unblocked, renewed>>

\* work next, its read: f picks an item claimable now (one it holds is shown
\* again with no write, which changes nothing here)
Read(f, i) ==
  /\ pending[f] = None
  /\ Claimable(i, f)
  /\ pending' = [pending EXCEPT ![f] = i]
  /\ UNCHANGED <<st, for, holder, lease, reply, missed, wake, claims, unblocked, renewed>>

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
  /\ UNCHANGED <<for, reply, missed, wake, unblocked, renewed>>

\* the item done or block hands f in the same op, once i has left f's
\* hands: one f holds already (no write), else one claimable by f, claimed;
\* None when there is neither (or StopAtWall)
HandNext(f, i, rest) ==
  LET mine == {j \in Items \ {i} : Holds(j, f)}
      open == {j \in Items \ {i} : Claimable(j, f)} IN
  IF StopAtWall \/ (mine = {} /\ open = {})
  THEN /\ reply' = [reply EXCEPT ![f] = None]
       /\ missed' = [missed EXCEPT ![f] = mine \cup open # {}]
       /\ st' = rest
       /\ holder' = [holder EXCEPT ![i] = None]
       /\ lease' = [lease EXCEPT ![i] = NoLeases]
       /\ UNCHANGED claims
  ELSE IF mine # {}
  THEN \E j \in mine :
       /\ reply' = [reply EXCEPT ![f] = j]
       /\ missed' = [missed EXCEPT ![f] = FALSE]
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
  /\ UNCHANGED <<for, pending, wake, unblocked, renewed>>

\* work block: f gives back an item it holds as blocked, with its need, and
\* is handed the next
Block(f, i) ==
  /\ Mine(i, f)
  /\ HandNext(f, i, [st EXCEPT ![i] = "blocked"])
  /\ UNCHANGED <<for, pending, wake, unblocked, renewed>>

\* work unblock: friend by returns a blocked item to the claimable pool
Unblock(i, by) ==
  /\ st[i] = "blocked"
  /\ st' = [st EXCEPT ![i] = "open"]
  /\ unblocked' = unblocked \cup {i}
  /\ wake' = [wake EXCEPT ![i] = WakeOf(for[i], by)]
  /\ UNCHANGED <<for, holder, lease, pending, reply, missed, claims, renewed>>

\* work drop: anyone drops an item not final; its holder's lease ends
Drop(i) ==
  /\ st[i] \in {"open", "claimed", "blocked"}
  /\ st' = [st EXCEPT ![i] = "dropped"]
  /\ holder' = [holder EXCEPT ![i] = None]
  /\ lease' = [lease EXCEPT ![i] = NoLeases]
  /\ UNCHANGED <<for, pending, reply, missed, wake, claims, unblocked, renewed>>

\* time: a holder's lease runs out (it went away, or did not renew)
Expire(i, f) ==
  /\ lease[i][f]
  /\ lease' = [lease EXCEPT ![i][f] = FALSE]
  /\ UNCHANGED <<st, for, holder, pending, reply, missed, wake, claims, unblocked, renewed>>

\* work renew: the holder's lease starts again, while no one else claimed it
Renew(i, f) ==
  /\ st[i] = "claimed" /\ holder[i] = f
  /\ \A g \in Friends \ {f} : ~Live(i, g)
  /\ lease' = [lease EXCEPT ![i] = Only(f)]
  /\ renewed' = renewed \cup {i}
  /\ UNCHANGED <<st, for, holder, pending, reply, missed, wake, claims, unblocked>>

Next ==
  \/ \E i \in Items, who \in Friends \cup {Anyone}, by \in Friends : Add(i, who, by)
  \/ \E f \in Friends, i \in Items : Read(f, i)
  \/ \E f \in Friends : Commit(f)
  \/ \E f \in Friends, i \in Items : Done(f, i) \/ Block(f, i) \/ Expire(i, f) \/ Renew(i, f) \/ Unblock(i, f)
  \/ \E i \in Items : Drop(i) \/ Wake(i) \/ Lose(i)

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

\* Never stop at a wall: no done or block reply is empty while the friend
\* held or could claim another item.
OffersNext == \A f \in Friends : ~missed[f]

\* The wake is accounted for: an open item for one friend, added or unblocked
\* by another, was owed its one wake by that commit, and the wake was sent,
\* is still owed, or was lost (said by the verb); an item for anyone owes none.
\* No liveness: the code sends once and never again, so "owed" may stay owed
\* (the process ended), as the code allows; the item is on the board.
WakeAccounted ==
  \A i \in Items :
    /\ st[i] = "open" /\ for[i] # Anyone => wake[i] \in {"self", "owed", "sent", "lost"}
    /\ for[i] = Anyone => wake[i] = "none"

\* Reach checks, each must be violated: an item is claimed by a second
\* friend after the first's lease ran out; an unblocked item is claimed
\* again; a done or block hands back an item; a lease is renewed; a wake
\* is sent.
NeverReclaimed == \A i \in Items : Cardinality(claims[i]) <= 1
NeverUnblockedClaimed == \A i \in unblocked : st[i] # "claimed"
NeverHandsNext == \A f \in Friends : reply[f] = None
NeverRenewed == renewed = {}
NeverWoken == \A i \in Items : wake[i] # "sent"
=============================================================================
