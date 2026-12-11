# Landing: merging wide, never bottlenecked

Approved by Glenn 2026-11-06 ("landing seems fine"), after: "a consistent
failure in the previous system was doing lots of work, then failing in the
merge. bottlenecking there. you need to think seriously about this now in this
redesign." And: "merging was a thing that was done wide. Merging per-work
stream where possible, not one card at a time."

The cause in v1: every cost was paid at the end. Cards were written against a
base that had moved, read late, CI'd one at a time against current main, and
conflicts showed only at merge, where nothing was left but rework. v2 moves
each cost to the earliest point it can be paid, so landing is a fast-forward
in a batch.

## The ladder, as built (intent rules 16 and 32, 2026-11-07)

The first ladder (four rungs, bisection of red groups, a base-red judgement,
CI required on `sprint/**`, the sprint's own token) was found by the dogfood
of 2026-11-07 to be ignored in the first implementation and too much
machine for what landing needs. Rule 32 replaced it: **the automatic path
is green-and-merge only; anything else is the coordinator's judgement.**
Three rungs, each stream on one at a time; the group rung is kept.

1. **Rung 1: one head waiting.** The stream has fewer merging producers
   than policy's `landing(stream).backed_up` (default 2: more than one head
   waiting backs it up). Layer 3 asks a land request for the first one in
   score order (after-ordered). Layer 4's `LandPass` opens (or finds) the
   PR from the card's own branch (`sprint/<stream>/<card>`) against the
   stream's base, provided the head already contains base's tip; it reads
   the checks at that exact head, and a green one merges by the
   repository's allowed method (merge commit, then squash, then rebase)
   with `gh pr merge --match-head-commit <head>`, only while base is still
   the tip the head was gated on. The card is recorded `landed` with the
   merge sha (`card.Landed{Head, Merge}`; its reason `landed at <merge>`).
2. **Rung 2: more than one head waiting** (or one head behind base). Every
   eligible merging producer of the stream is one request. `LandPass`
   rebuilds the stream's group branch `sprint-group/<stream>` from base's
   tip with every head merged in, in order (a deterministic merge dated at
   base's commit, so a pass that runs again pushes nothing new and CI is
   not restarted), pushes it with a lease on its old tip, and opens (or
   finds) one PR from it against base. Green at the gated sha merges as
   one, the same way as rung 1, and every card of the request is landed at
   the merge sha in one op group. Red is a coordinator judgement for each
   card: no bisection and no blame.
3. **Rung 3: anything else is the coordinator's.** Red CI; no check at all
   within `ci_wait` seconds (policy, default 600, a guess); a conflict (git's
   merge or GitHub's mergeable state); a merge GitHub refused; a PR that
   could not be opened or read; a group branch that could not be pushed; a
   card branch missing or moved from its read head; a stream landed by
   hand (mode hand, or no forge); or a fault of git or the forge itself:
   each is one `land` judgement per card on the coordinator's row, opened
   in the tick that reads the result (a group's merge conflict that names
   its card: that card alone, "One card's conflict" below). Nothing moves and nothing is blamed.
   Its question carries the facts: the card, stream, base and base tip,
   branch, head, the outcome, the rung, the group tip, the gated sha, the
   PR, the failing checks with the first one's URL and its first failing
   lines, the conflicting files, the pass's own reason, and the cards that
   were landing together. Its command is the next step:
   `nova-sprint judge land.<card>.<n> <land|fix|retry> --reason <why>`.
   - **land**: the coordinator looked; the head is merged by hand (below).
   - **fix**: the producer goes back to work (`ready`, red, review one up)
     with the reason as its finding (intent rule 30).
   - **retry**: the judgement closes; the next tick asks a new landing.
   A land judgement has no deadline: it waits for the coordinator.

Pending CI and a base that moved after the gate are not judgements: run
asks the pass again every `LandPoll` (30 s), the first as long as CI runs,
the second at once on the new tip (rung 2 then, since the head no longer
contains base's tip). A CI that stays pending for ever is met by the stall
judgement (layer 3), not by the landing. A PR or checks read that GitHub
rate-limited (`forge_rested`) is asked again the same way, said once in the
run log as an edge fault; the identity rests meanwhile, so those passes make
no call.

### A group in flight (2026-11-11)

Every pass used to rebuild the gate from the base tip as it was then: each
base move while CI ran pushed the group branch again, its CI started over
on the new sha (and a workflow that cancels superseded runs cancelled the
old one), and on a busy base groups never reached a verdict. Now the run keeps the gate a pass pushed
(`LandRequest.Gate`, from `LandResult.Kept`) for the next pass of the
same request, and a kept gate is read as it is, on the base it was built
on, while its CI has no verdict (pending, unfinished, absent, stopped jobs
run again, a rested forge). It is never rebuilt or pushed again meanwhile.
It is let go only when:

- it is green and the base moved since it was built: `base_moved`, and
  the next pass builds on the new tip (green merges only while base is
  still the tip it was gated on, as before);
- GitHub says its PR conflicts with a base that moved: it is built again
  in the same pass, and a merge that fails is the conflict (below);
- its branch is no longer at it on origin: built again in the same pass;
- the base moved since it was built and no runner has taken its CI yet
  (2026-11-15). That means the gate's sha has runs and every one is still
  queued, read in one call with the forge's `RunsAt`. No runs yet, a run
  in progress or finished, and a read that fails all keep the gate. The gate is rebuilt on the new
  tip and pushed in the same pass, and the replaced head's runs are
  cancelled. A gate whose CI a runner has taken is still read to its
  verdict, so a base that moves faster than one CI run never restarts it
  for ever. A run list that cannot be read keeps the gate.
  (`keeps_internal`, `queuedOnly_internal`; `tla/LandEdge.tla`
  `MovedQueued`, liveness `MovedQueuedLetsGo` on `LandEdgeQueuedLive.cfg`,
  with CI that may never start; reversed witness `LandEdgeKeptOnMovedBase`.)


A red or a no verdict is judged on the gate as built, with its base tip
named. One group is in flight per stream: layer 3 asks a stream's next
landing only once the one in flight has a result, so cards that become
ready meanwhile wait for the next group, and the run never supersedes the
group in flight. A run restarted mid-landing loses the kept gate (it is
in memory), and its first pass builds on the tip as it is: at most one
supersede per restart.

Latency: a group whose CI is still running is no longer restarted, so it
reaches a verdict in one CI run; the price is that a green gate on a base
that moved costs one more CI run, on the new tip, before it can merge.

### One card's conflict (2026-11-11)

The group's merge takes its heads in landing order; the first whose merge
fails is named (`LandResult.ConflictHead`, the inbox item's `Head`). That
card alone gets the `conflict` judgement, with the files, and the
question says which cards are landing again without it; the group's other
cards are not judged, and the next tick asks them again as a new landing
with no answer needed. The named card may conflict with the base or with a
card before it in the group; the judgement says so. A conflict that names
no head (GitHub's mergeable state on the group's PR) is still one
judgement per card.

With `land_on_shared_red` on (policy `landing(stream)`, the default since
2026-11-15) the named card is not judged: the tick sends it back to its
producer as `fix`, with the reason "conflict: head <sha> of branch <b>
does not merge onto <base> at <tip>: <the files>; merge <base> into the
branch, resolve, and finish again". A conflict that names no head is
still a judgement. Off, it is the judgement above.

### A verdict only from completed checks (2026-11-11)

The sprint of 2026-11-10 judged landings red while their CI still ran: the
rollup is red as soon as one check fails, and one killed job read as the
card's fault. A land verdict is now taken only from completed checks:

- **Checks still running.** A gated sha with a failed check while others
  still run (`CheckRollup.Waiting`) is `ci_unfinished`: no log is read and
  the pass is asked again. When `ci_wait` passes with checks still running
  it is one `ci_no_verdict` judgement: "no verdict after <wait>: <n> checks
  still pending; failed so far: <names>", a different cause from red.
- **Stopped is not failed.** Once the checks complete, each failing one is
  read (`forge.Failures`: its conclusion and its failure annotations, one
  GraphQL call per 100 checks). A check is stopped when its conclusion is
  cancelled or timed out, or when its one failure annotation is a stop
  line ("exit code 137", "exit code 143", "exceeded the maximum execution
  time", "has timed out after", "the operation was canceled"). Any step can
  write such a line, so a check with any other failure annotation failed:
  a test that fails and then hangs until it is killed is red, never
  "killed". Stopped checks are named apart in the judgement as "stopped,
  not failed (no verdict): <name> <how>". The words are GitHub's own, never
  a fleet's. Exit 137 is ambiguous: a runner's time limit, the
  out-of-memory killer and a hand kill all read "killed (exit code 137)",
  and a run cancelled by a newer one reads as cancelled. They cannot be
  told apart from here.
- **Every failing check stopped.** That is no verdict about the code and
  the coordinator's `ci_no_verdict` judgement at once, with the first
  stopped check's failing lines. The sprint never runs CI again
  (LESSONS-PRIORITY-AND-MERGE W19; the owner ruled on 2026-11-11 that the
  fix is that jobs are not killed).
- **The base is red only from its own failures.** "The base itself is red
  on" names only the base tip's checks that failed on their own, by the
  same rule (one more `forge.Failures` read of the base tip). Its stopped
  checks are named apart in the reason, and a base whose failing checks
  were all stopped is not called red.
- **Red is a check that failed on its own**, after every check completed:
  `ci_red`, with those checks, the first one's URL and its first failing
  lines (read once, from that completed run).

### A red base

A red gated sha is one `ci_red` judgement at once, with the failing checks
and the first failing lines of the first one. The pass also reads the base
tip's own checks (`forge.Checks` on the base tip). When the base itself is
red, the judgement leads with both sides, plainly:

> card c1 (stream s1 onto main at a007c1800b2e, branch sprint/s1/c1, head
> 5e1f00000000) did not land: ci_red: the base itself is red at its tip
> a007c1800b2e on: corpus; the card's head is red on: corpus, unit; rung 1;
> ... land: you looked, merge it by hand; fix: back to its producer with
> your finding as the reason; retry: a new landing

"The base itself is red" is said only from the base tip's completed checks.
While they still run the reason says "base CI still running at its tip
<sha>: <n> red so far (<names>)", and no comparison is made; the head's
red is itself taken only from completed checks (above).

With `land_on_shared_red` off, a red base is a merge question for the
whole picture: the landing does not classify which of the head's failures
are "the base's" and gives no advice; the coordinator decides with all
three choices (land, fix, retry). A base tip whose checks cannot be read
is said in the reason. Red never lands by itself (`BaseNeverRed`).

### Landing on the base's own reds (2026-11-15)

On 2026-11-15 about 130 cards sat in `merging` on one repository while its
main was red: 92 of 120 land judgements said only that the base itself was
red. A card whose every red is the base's own adds nothing red to it, the
way a heavy suite red on main is fine for a merge into it: a hierarchical
merge. With `land_on_shared_red` on (the default) such a card lands with
no judgement, as a green gate does (`LandResult.SharedRed`,
`SharedProof`), and the landing's record says why: "on the base's own reds
(<checks>) at base <sha>: <proof>; gated <sha>". Every other red stays the
card's own and is the `ci_red` judgement above, with the reason it did
not land on the base's reds.

Each failing check of the gated head (failed on its own; any stopped
check on the head means no automatic landing) is weighed against the base
tip it was gated on, whose checks must all have completed:

- **The base tip's own run read it red:** shared.
- **The base tip's own run completed it, green or stopped:** the card's
  own red.
- **The base tip's own run never ran it** (a check that runs only on pull
  requests: lint-fast, go-test-touched): shared only by proof from the PR
  that merged the base tip (`forge.BasePR`: GitHub's associated pull
  request of the tip commit, merged, whose head commit has the tip's very
  tree). That PR's checks must all have completed, and it must have
  failed that check on its own. The PR ran the base's exact code, so its
  red is the base's red. Anything else is the card's own red: no such PR,
  a head with another tree (a merge commit that combined it with a moved
  base), a PR whose checks did not complete, or one that did not fail
  that check.
- **A check with no name, or a base whose checks were read only in part:**
  the card's own red.

A read GitHub rate-limited is `forge_rested` and asked again, never taken
as a fact either way. A merge that conflicts is not clean and never lands
this way: it goes back to its card (above). The switch off is the landing
as it was before: every red a judgement. Modelled in `tla/LandEdge.tla`:
`SharedRedOnly`, `SharedRedNeverJudged`, `SharedRedLands` (below).

### The merge-queue nag (2026-11-15)

While any card has been merging longer than `timeouts.merging_nag`
(default 300 s), the run pushes the coordinator one line every
`timeouts.merging_nag_every` (default 1 s): the count, the oldest card and
its age, and the exact command that clears it (the open land judgement's
command, or `nova-sprint land <card> --head <sha> --reason "<why>"`). It
is one line for the whole queue, never one per card. It stops when the
queue clears, and goes only to a coordinator hooked on the bus, and never
to one whose hook shows as `nexus/<name>`: Nexus never starts a turn on it
(`modules/steps/nag.go`, `tla/MergeNag.tla`). `nova-sprint check` prints
CHECK RED with the same facts while any card is merging past
`merging_nag`. `landing_stall` now defaults to 300.

The landing does nothing else on a red base, but the coordinator is told
once for the base itself (2026-11-10): the run reads each watched base tip's
checks (one read per repository and base and tip, only while its streams
have live cards; a tip on the landing's cadence inside `CIWait`, then every
`CIWait`, its checks done or not) and a tip that
completed red (or showed a failure and waited `CIWait`) is one `base-red`
judgement pushed as NEEDS YOU, naming the
streams and cards behind it and saying to fix the base before anything
else. A tip that read green and later failed (a nightly, a re-run) is read
again within `CIWait`, and at once when a land pass reads its base tip red. It
clears when a later tip completes green (LAYER-3-STEPS
"Judgements"; `tla/BaseRed.tla`).

### Cards land as they arrive (2026-11-15)

Glenn, 2026-11-15: "We are supposed to merge cards as they arrive." The
sprint had backed up 100+ cards in merging: one group held them all, and
its PR's CI sat queued behind about 1800 runs of those same cards' PRs.
Four rules now keep the merge queue moving.

**What gates a landing.** Only the gated sha's checks, as
`readChecks_internal` reads them through `forge.Checks`. Every landing
the tick asks is `Fresh`, so even one card gates on the group branch
`sprint-group/<stream>`, at a fresh `--no-ff` merge onto the base tip. No
card PR's own CI gates anything once the card is merging. A hand landing
(`nova-sprint land`) still uses rung 1 when its head contains the base tip.

**Groups are small.** `landing(stream).group_max` defaults to 4. A group
is at most the first four merging cards in landing order. A group of four
lands within one CI run; one red in it costs at most one solo pass for
each card ahead of the red. The other merging cards wait, and their
branches are the request's `Quiet` ones.

**One card's red never holds the others.** With `land_on_shared_red` on
(the default), a group red on checks the base does not share, or a
conflict that names no card, opens no judgement. In the same tick its
first card is asked alone, and the rest regroup after it. A card asked
alone whose red is *proven* its own (`OwnRed`: a failing check completed
on the base tip, read complete, and was not red there) goes straight back
to fix, with the failing checks as its finding. A red that is not proven
the card's own (the base's CI still running or unread, a PR-only check
with no proof) stays the coordinator's judgement, so nothing is sent to
fix for what may be the base's own red.

**The landing's CI comes first.** A pass that pushes a new gate cancels,
through the forge (`Runs`, `CancelRun`), the queued and in-progress runs
that gate no landing:

- the runs of the request's cards' branches and of the quiet branches;
- a replaced group head.

It never cancels:

- the gate's own run (its branch at the gated sha);
- base's runs;
- another stream's runs;
- a card still being worked.

A kept gate cancels nothing. At most `git.CancelMax` (300) runs are
cancelled in one pass, and a rate limit stops the cancelling until the
next gate. A read or a cancel that fails is an edge fault and never stops
the pass.

Cancelling was chosen over drafts or labels. Draft PRs and label gates
need workflow edits in every repository the sprint serves, and workers
open the card PRs; the cancel needs neither. `nova-sprint check` says
"landing PR <n> has <q> runs queued behind <m> runs on other PRs". The
line is red once the landing's oldest queued run has waited longer than
`merging_nag`. Any card merging past that already starts the 1 s nag.
`tla/MergeFlow.tla` models it: `MergingDrains` holds, and the reversed
witnesses `MergeFlowUncapped`, `MergeFlowNoPeel` and `MergeFlowNoCancel`
reproduce the starvation.

### land: the hand merge


`nova-sprint land <card> --reason <why> [--head <sha>]` is the coordinator's
merge with no check gate. It lands a merging producer's own read-ok head
(`--head`, when given, must be that head): on a stream with a forge, the
card branch's PR against base (opened when there is none) is merged by the
allowed method, refused if the PR's head is not the card's head; on a
stream with no forge, the head is merged onto base's tip and pushed,
fast-forward only, and a conflict is a refusal that says to merge it by
hand and land again. A head already on base records at once at base's tip.
The card is recorded `landed` with the merge sha and the reason
`landed at <merge>: by hand: <why>`, and an open land judgement on it is
answered `land` in the same op. Answering a land judgement `land` runs the
same path.

### What a stream needs

- **finish needs only a head on origin.** `finish` checks a full sha, not
  the base nor a prior head an earlier attempt finished, at the tip of the
  card's branch at origin.
  It asks for no PR, no forge, no token and no up-to-date-ness with any
  other branch: the landing does the forge work.
- **The run lands as the host's gh identity.** The forge runs `gh` with the
  host's own login (the coordinator's host, the one identity that can act on
  every stream repository): gh, and git's github.com credential helper
  (`env -u ... gh auth git-credential`), run with every GitHub credential of
  the process removed (`GH_TOKEN`, `GITHUB_TOKEN`, the enterprise tokens,
  `GH_CONFIG_DIR`), so one in the environment never makes the landing
  someone else (directive 59). `GH_GATE_TOKEN`, when set in run's
  environment, is passed to gh as `GH_TOKEN` instead. A bench worker
  works a github stream's cards only with `GH_GATE_TOKEN` in its
  environment; without it, it starts and works the streams on forge none
  and forgejo, advertises that in its heartbeat (`beat --forges`), and is
  dealt and may take no github card (`store.WorksForge`;
  `tla/WorkerForge.tla`). Messages name the choice ("this host's gh login", or
  `GH_GATE_TOKEN`), never a login the sprint expects. No CI trigger on `sprint/**` is required: rung 1's PR is
  from the card branch and rung 2's from the group branch, and the
  repository's own `pull_request` workflow runs on both.
- **The group branch** `sprint-group/<stream>` (beside `sprint/`, never in
  it, so neither a base named `sprint/<stream>` nor a card branch
  `sprint/<stream>/<card>` can collide with it; defect 46) is created at
  `stream add` from the base tip for a stream with a forge, and by the
  first rung-2 pass if it is absent. `stream add` refuses, naming the fix,
  a stream name git cannot use in a branch, a branch at origin that keeps
  the group branch from being created (`sprint-group` itself, or a branch
  under `sprint-group/<stream>/`), branches it cannot list, and a creation
  that fails (push access for this host's gh identity).

### A stream's base changed (2026-11-11)

A stream lands into a branch that does not move: a stream branch
that nothing else merges into, promoted into main by the sprint.
`nova-sprint stream set <s> --base <branch>` moves a live stream onto
one. The branch is admitted as `stream add` admits a base: it must be at
origin, and must not be `sprint` or `sprint/<s>`. The command is refused
while cards merged onto the old base wait for their promotion to main,
because a promotion looks for their merges on the stream's base. Otherwise
it is one write, and the receipt names the old base and what happens to
the cards:

- **Cards merging.** The landing reads the stream's base before each pass
  (`Edges.Streams`, run's folded streams). A gate built on the old base
  is let go, and the group is built on the new base at the next pass.
  Nothing built on the old base lands: a merge also needs the base tip
  it was gated on.
- **Cards working.** Each finishes its attempt on the old base (its job
  record names the base it was taken on, and its rebase step fetches that
  branch). Its head then lands onto the new base, merged by the landing.
- **Cards ready, and every retry,** start from the new base.

In `LandEdge.tla` this is `Switch(s)`. The base's tip becomes a tree no
gate was built on, and a gate in flight is let go. `NothingLandsUnpassed`
covers it, and `GateReachesVerdict` allows a gate that was let go by a
switch. The reach check `NeverSwitchInFlight` shows a switch under a
gate. The card machine has no base, so a switch changes no card state.

### A stream's repository changed

`nova-sprint stream set <s> --repo <r>` moves a stream to another
repository, for example after the old one moved to another server. Give
`<r>` as `<org>/<repo>` with forge github, as a clone URL with `--forge
forgejo --api https://<host>/api/v1` (a Forgejo instance: next section), or
as a clone URL or path with `--forge none` (a stream on another server has no PR or CI and lands by
hand: a tree that carries CI configuration is never pushed onto by
`nova-sprint land`, so merge the card's branch onto the base yourself once
you have seen it green, push, and `nova-sprint land <card>` records the
head already there). The stream must be held: the deal and a read cut
start no consumer in a held stream, and a read cut moves no gen the move
could fence on. The new repository is admitted as `stream add` admits
one: it reads from this host and has the base. Then:

- **Cards working, or merging: refused.** An attempt pushes and fetches at
  the address its take receipt named and never changes it, and a landing
  keeps the repository it cloned for every pass. Either would act on the
  old repository. Hold the working cards (their attempts are withdrawn,
  branches and heads kept) and let the landing settle the merging ones,
  then move.
- **Recorded heads: carried.** Every producer that is not landed or failed
  and has a recorded head needs it at the new repository: the tip of its
  branch there, or on that tip or on the base. Otherwise the move is
  refused, naming each card; push the branches there, or replace a card
  whose work is lost. A clone that cannot be fetched to look is exit 2.
- **Everything else** keeps its state, branches and heads. From the move
  on, every take, finish, read and landing uses the new repository, and
  `hook` refuses a process that cannot read it.

The move is one write, the `stream-set` op with the note `repo <old> ->
<new>`, fenced on the stream (an unhold) and on every live card of it (a
report or a head written meanwhile): either makes it read again.
`tla/StreamMove.tla` models it as a read and a commit
(`InFlightAtStream`, `HeadsAtStream`; the witness `StreamMoveNoHeld` is a
read cut raced past an unheld move), bound to the code by
`streammove-walk-<seed>` traces.

### A stream on Forgejo (2026-12-11)

A repository on a Forgejo instance (robotgamedevelopers' private
repositories on robothub, mas-bandwidth's on mashub) lands as a github
stream does: the same ladder, the same `LandPass`, through the forge
interface (`forge.Forge`) implemented over Forgejo's REST API
(`modules/edge/forgejo`). Forgejo Actions runs the repository's own
`.github/workflows/`, so the workflows stay; with `--forge none` a tree
that carries them is never pushed onto by `land`.

```sh
nova-sprint stream add <s> --repo https://<host>/<org>/<repo>.git --forge forgejo --api https://<host>/api/v1
nova-sprint stream set <s> --repo <clone URL> --forge forgejo --api https://<host>/api/v1   # a held stream moved onto it
```

- **The repository is its clone URL; the API is its own flag.** git clones
  the URL as given (https, or `ssh://git@<host>/...` with this host's ssh
  key: the sprint adds no git credential for a Forgejo host); the API's
  `<owner>/<repo>` is the URL's path. `--api` is required with forgejo,
  refused with github or none, kept while the forge stays forgejo,
  changed alone by `stream set --api`, and dropped when the stream leaves
  forgejo. It is not derived from the URL, because the clone host may be
  an ssh alias or another name than the web host (git-robot's web and API
  are robothub). The store keeps it as `streams.forge_api` (round 37).
- **The seat's token.** Every call is made as this process's seat, with
  its Forgejo access token from the environment variable
  `FORGEJO_TOKEN_<HOST>`: the API's host (and port) upper-cased, every
  other character `_` (`FORGEJO_TOKEN_ROBOTHUB_ROBOTGAMEDEVELOPERS_AI`,
  `FORGEJO_TOKEN_MASHUB_MAS_BANDWIDTH_COM`), one per instance. Keep it as
  the seat's secret of that name and hand it to nova-sprint with
  `nova-secrets exec`; the run's service lists it among sprint-run's keys
  (setup accepts any `FORGEJO_TOKEN_*` there). The token goes only in the
  `Authorization` header, and no redirect is followed (a 3xx is a failure),
  so it reaches the API's own address only. It is held in memory only and
  is redacted from any message that echoes it, decode failures included. A missing
  token is a refusal naming the variable and how to supply it; in the run,
  a land request of that stream ends `fault`, naming it.
- **Admission is the gate's proof.** `stream add`, `stream set` and `check`
  refuse a forgejo stream unless the seat can write the repository and
  the base's protection rule requires at least one status check and blocks
  the merge of an outdated branch. The rule is chosen as Forgejo chooses
  it: a plain rule name equal to the branch in any case first, then the
  glob rules (gobwas globs with `/` as the separator: `*` within a
  segment, `**` across them) by the instance's priority, else in the order
  it lists them. A stream that lands on main from another base (`--land
  main`, the default) is promoted onto the repository's default branch, so
  that branch's rule must gate it too; `--land base` needs only the base's.
  Switching a forgejo stream to `--land main` is admitted again. Forgejo
  shows protections to repository admins only, so the seat must be one.
  Forgejo names an Actions check `<workflow> / <job> (<event>)` (`ci /
  test (pull_request)`), so the rule's list is written fresh in those
  names, not copied from GitHub. Rules that refuse every merge the landing
  makes are warned of (a `WARN` line), never refused: required approvals,
  signed commits, blocking on rejected reviews, protected files.
- **The land gate is Forgejo's required status checks.** The landing reads
  a head's commit statuses (the newest of each context, every page) as it
  reads a GitHub rollup: `success` green; `skipped` green with nothing run
  (all skipped is no verdict); `pending` pending; `failure` red, except a
  job Actions cancelled ("Has been cancelled": stopped, no verdict);
  `error` and `warning` no verdict. Every list is read page by page until an
  empty page or the `X-Total-Count` the instance gives, never stopping at a
  short page (an instance whose `MAX_RESPONSE_ITEMS` is below the page size
  answers every page short). It merges a green head with `head_commit_id`,
  as a merge commit (else a squash): a repository that allows only
  rebasing is refused, since a rebase's result has no first parent to
  check. Forgejo applies the base's protection itself: required checks
  `success` on the head as it is now, the head not behind, and the head
  still the one gated. The sprint never sends `force_merge`, so an admin
  seat is bound too.
- **Serial landing with no merge queue: the landing's own lock, not
  Forgejo's outdated block.** Forgejo's block-on-outdated-branch reads a
  behind-count it stores per pull request, computed when the pull is
  opened and updated by a background task after pushes
  (`MergeBlockedByOutdatedBranch`: `pr.CommitsBehind > 0`), not at the
  merge. Right after one landing merges, another gated on the same tip
  still reads as not behind, and Forgejo would merge it onto a base its CI
  never saw. So the landing does not rely on that check:
  `forgejo.Client.MergeOnto` (`forge.BaseMerger`) takes a lock per
  instance, repository and base in this process, reads the base's tip live
  (`GET branches/<base>`), and refuses before any merge call unless it is
  the tip the head was gated on (`base_moved`: gated again on the new
  tip). Then it merges, and checks the merge commit's first parent is that
  tip. Only a merge from outside this process (a person, another process
  or another sprint) can land between the live read and the merge; then
  the card is landed (it is on the base) and the incident is recorded:
  `forge.OffBaseError` names the merge, the base, the merge's first parent
  and the gated tip, its line (`INCIDENT merge <sha> landed on <base> onto
  <parent>, not the gated tip <tip>: ...`) is appended to the landed
  card's reason in the store, so `show` and the board carry it, and the
  run's log has it as an edge fault too. The lock is
  in-process, keyed on the instance and the repository's `<owner>/<repo>`
  in lower case, so a stream's https and ssh URLs share it: two processes
  landing onto one base are not serial.
- **A hand landing** (`nova-sprint land`, a judgement answered land) runs in
  its own process, so it is not serial with the run. On Forgejo it
  refuses a head that does not contain the base tip it read (merge the base
  in first), then merges through the same `MergeOnto`: the base read live
  just before the merge call (a base that moved is a refusal), and the
  merge's first parent checked. A run's merge that lands between the live
  read and the hand merge makes the card landed, and the same `INCIDENT`
  line is recorded in the card's reason (after the coordinator's reason),
  in the land op's note, and in the verb's output. "Please try
  again later" is a refusal to land it again in a minute. The live read
  keeps a base's slashes (`branches/sprint/<ws>`, never `%2F`).
- **Forgejo's answers.** Forgejo's own outdated refusal ("The head branch is
  behind the base branch") is `forge.ErrBehind`. The landing reads the base
  again: if it moved, the outcome is `base_moved`; if it did not (the
  stored count is stale the other way, for a head rebuilt on the tip and
  not yet rechecked), it is asked again until the request's CI wait, then
  answered as a `fault`, never waited on without bound. "Please try again
  later" (still checking the pull) is asked three times in the call, then
  is `pending` (`forge.ErrNotYet`), never a refusal. A merge refused for
  its checks or a moved head is `merge_refused` ("the forge refused"), the
  coordinator's. A hand landing (`land`) on a moved base says to merge the
  base in.
- **What the API cannot do.** Forgejo's API has no way to cancel or rerun an
  Actions run or to read a job's log. So the landing lists no runs to
  cancel (`Runs` is none, and a kept gate is read to its verdict), a
  rerun of a stopped check is a fault that names its page, and a red
  check's lines name the page instead of quoting it.

`tla/ForgejoLand.tla` models it, with Forgejo's behind-count stored per
pull and updated only by a recheck, the landing's lock and live read,
Forgejo's answer in its own order, the first-parent check, and merges from
outside this process. `NeverMergedRed`, `NeverMergedUngated` and
`NeverMergedOutdated` (serial landing: what CI passed is what lands) hold
for two and three landers with no outside merges; `NeverUnreported` (a
merge off the gated tip is reported) holds with them. Each reversed
witness breaks one: `ForgejoLandNoLock` is the code before this fix, with
Forgejo's stored count as the only outdated check, and breaks
`NeverMergedOutdated`; `ForgejoLandNoVerify` breaks `NeverUnreported`;
`ForgejoLandNoHead` breaks `NeverMergedUngated`; and
`ForgejoLandLaxNoCheck` breaks `NeverMergedRed`; `ForgejoLandHandPlain` (the
hand landing before: a plain merge, no tip, live or parent check) breaks
`NeverUnreported`, which `ForgejoLandHand` (a hand landing beside two of
the run's) holds. `ForgejoLandLax` (a
landing that gates a pending head, the checks still required) passes, so
the forge holds the check gate alone. The code is bound by
`forgejoland-walk-<seed>` traces (`modules/edge/git/forgejo_trace_test.go`:
`LandPass` for two streams through `forgejo.Client.MergeOnto` and
`forgejotest`, whose stored count only a recheck updates, over the git
fake). The walk has two windows: before the lock (pushes, checks,
rechecks, an outside merge, the other stream's whole landing) and before
Forgejo's answer (the same, but no landing of this process). The breaker
`forgejoland-breaker` forges a lock past a base that moved under
Forgejo's stale count, and it is refused.

### Requests rebuilt, nothing unexplained

Land requests are rebuilt from the store's state every tick (and so at run
start): a stream with no request in flight and merging producers not under
a land judgement gets one. A request's id hashes the epoch, stream, base
tip, cards, heads and reviews, so a restart reissues the same request. A
merging producer that a tick leaves with no request in flight or planned
for its stream, no land judgement, and no `after` target holding it is
reported as an `engine` judgement ("merging with no land request and no
land judgement: answer retry"); by construction there is none, and the
report is the check that there is none.

### A release is not a failure

`release` withdraws a consumer with the reason `released: <why>` and no
result: neither ok nor fail. The re-deal is a new attempt of the same
review, and nothing is counted against the card or the row.

## Landed means on main (2026-11-08)

The owner, 2026-11-08: "to me landed means on main". Until then a card was
recorded `landed` when it merged into its stream's base, and a base is often
a workstream branch (`sprint/<workstream>`) that nothing merged into main:
319 cards read landed while their work was off main. Workstream bases stay
(many cards move `sprint/<workstream>` forward while main moves fast); the
landing now also carries each base to main.

- **main** is the repository's default branch, read at origin
  (`git ls-remote --symref origin HEAD`), never a name in the sprint.
- **A card is `landed` only when its work is on main**: its merge sha (the
  commit its landing made, or found, on its base) is reachable from main's
  tip, checked with `git merge-base --is-ancestor` after a fetch, as the
  landing checks everything else. It is never recorded landed earlier.
- **On a stream whose base is main nothing changes**: rung 1 or 2 merges
  onto main and the card is `landed` at the merge.
- **On any other base, the merge onto base is an intermediate step, not a
  state.** The card stays `merging`, and the move `OnBase{Head, Merge}`
  records the base merge in its reason: `on base <merge>: merged onto
  <base>; landed when that merge is on main`. A merging producer with that
  record is *on base*: it is never asked to land onto its base again, and
  nothing else about it changes (a coordinator's `fix` sends it back as
  before, and the reason that move writes clears the record).
- **Promotion.** Per stream with producers on base, not under a land
  judgement, and no promotion in flight, the tick asks one *promote*
  request (edge request kind `promote`): the stream, its on-base cards,
  their heads and their recorded merges. Layer 4's `PromotePass`:
  1. reads main's name and tip; every recorded merge already reachable
     from main is landed at main's tip (this comes first, so a base
     deleted, or another stream's promotion that already carried it, is
     no fault);
  2. reads base's tip; a recorded merge that is not on base (the base was
     force-pushed or reset) is the coordinator's judgement;
  3. a base that does not contain main's tip (behind main: it needs main
     merged in) is the coordinator's judgement (`base_behind`), never a
     merge the sprint makes;
  4. otherwise it finds or opens the one PR base -> main and gates it at
     base's tip exactly as rung 1 gates a card's branch (`gateAndMerge`):
     green at that sha while main is still the gated tip merges by the
     repository's allowed method; pending CI, a PR head not yet at the
     gated sha and a main that moved are asked again; red, no CI, a
     conflict, a refused merge and a PR that cannot be opened are the
     coordinator's judgement.
  A landed promotion lands every card of the request whose merge is on
  the gated base tip, at the merge commit main then has. Its results come
  back as land results; anything not landed opens the same `land`
  judgement per card, with the same choices: **land** (the hand landing
  below), **fix**, **retry**.
- **Hand landings follow the same rule**: `nova-sprint land` (and a `land`
  answer) merges a card not yet on base onto its base as before, then reads
  whether that merge is on main (`Lander.OnMain`): on main it is `landed`,
  else it is recorded on base and promoted. A card already on base is not
  merged again: it is `landed` when its recorded merge (its head when none
  is recorded) is on main, and otherwise refused, naming the fix (merge
  the base into main, then land again).
- **Two streams on one base** each ask their own promotion; the passes run
  under the one clone lock of their repository, so the second reads main
  after the first merged and finds its merges already there.
- **Counts follow the state**: the board's landed count, `check` and the
  land-rate count `landed` producers, so they count landed-on-main only.
  `check`'s landing line says how many of a stream's merging producers are
  on base. The board's merging column counts them, as before.
- **Store.** `Migrate` moves every producer of the current epoch recorded
  landed before this change (reason `landed at <merge>`; the v1 import's
  excluded) back to `merging`, on base at that merge (no merge in the
  reason: on base with none, and the promotion checks the head instead),
  the reason noting `recorded landed before landed meant on main`. The
  next ticks promote them: those already on main land at once. New
  landings read `landed on main at <merge>`, so the migration is a no-op
  the second time. The ETA's landing times skip the re-landing of a
  migrated card, so no card is counted twice. Earlier epochs, which no
  rebuild reads, are left as they are.

Known gaps of this step: the check is reachability, so a promotion merged
by squash or rebase leaves the merges unreachable (the cards stay on base
and the next promotion is a `base_behind` judgement: prefer merge commits
for base -> main); a base merge later reverted on base is still reachable
and lands; a base that moves faster than its CI restarts the promotion's
gate each time.

## A stream that lands on its base (2026-11-30)

Emma, 2026-11-30: a stream on a trial branch (`--base port/c2`, `port/go2`,
...) that never merges into main had its cards merged onto `port/<lang>` and
then held `merging`, on base, waiting for a promotion `port/<lang>` -> main
that never comes, so no card finished; the workaround was `--mode hand
--forge none` and `nova-sprint land` card by card. Landed means on main is
the rule for a workstream base that main does take; for a base that main
never takes there was no way to say so.

- **`--land main|base`** (`stream add`, `stream set`; store
  `Stream.Land`, `SetStreamLand`, column `sprint.streams.land`, round 34):
  `main`, the default (stored as `''`), is the rule above, unchanged.
  `base`: a card is **landed when its merge is on the stream's base**.
- **On a stream that lands on its base** a land result that is not on main
  is `Landed{Head, Merge, Base}`, never `OnBase`; the reason reads `landed on
  base <base> at <merge>` (`store.LandedOnBaseReason`; Migrate leaves it
  landed, and the base watch counts the merge as the sprint's own). No
  promote request is ever asked for it.
- **A hand landing** on such a stream merges onto the base as before and
  records the card landed there at once. A card already on base (recorded
  before the switch) is not merged again: its recorded merge is checked on
  the base the stream has now, through the git edge (`Lander.OnBase`),
  never trusted from the record, and refused when it is not there.
- **One spelling for main**: a merge that is on main (a stream that lands
  on its base whose base is the default branch) is recorded `landed on main
  at <merge>`, by the landing and by hand alike.
- **Switching an existing stream to `--land base`** is refused while a
  promotion of its base to main is in flight or due: any merging card of
  the stream on base with no open land judgement (`steps.PromotionDue`).
  The coordinator sets it again once that settles (the promotion lands the
  cards on main, or a land judgement stops it). The edge also reads the
  stream's land before every pass of a promotion and abandons one whose
  stream now lands on its base (`abandoned`, a land judgement on each
  card), so a promotion never merges a trial base into main after the
  switch.
- **After the switch** the stream's cards on base no longer wait for main:
  the next tick asks each a land request as for any merging card. Each is
  recorded landed on the base at **its own recorded merge**, not the base's
  tip, so the base watch still tells the sprint's merges from foreign
  pushes. A request whose cards are all on base already merges nothing and
  pushes no new gate (`LandPass` finds every head on the base); one that
  also carries cards not yet on base builds and gates the group as any
  landing does, CI included, and the switched cards ride in it unchanged.
- **Changing the base** of a stream with cards recorded on base is refused
  whatever its land (`stream set --base`): they would otherwise be landed
  on a base they were never merged onto. Land them first.
- **Switching back to `--land main`**: cards landed on the base stay
  landed, under the rule in force when they landed; their reason keeps
  `landed on base <base> at <merge>`, and nothing promotes them. Only cards
  still merging follow the main rule from then on: one recorded on base
  waits for a promotion again.
- **Modelled** in `tla/Steps.tla`: the store's `w.bl` (the streams that
  land on their base) and `w.lb` (the producers landed on their base), the
  coordinator's `SetLand` in the `landbase` scenario (`StepsLandBase.cfg`)
  with the verb's refusal (`SetLandOK`), and the edge's abandoned
  promotion. `LandedOnMain` admits a producer landed on its base;
  `BaseLandsNeverWait` (a tick check: no tick records a producer of a
  stream its view says lands on its base on base) and
  `NeverPromotedOffItsLand` (no promotion merges into main for a stream
  that lands on its base). Reversed witnesses: `StepsBaseLandWaitsForMain`
  (the stream's land ignored), `StepsPromoteAfterSetLand` (the switch taken
  while a promotion is in flight and the edge not reading the land again:
  the review of 2026-11-30); reach checks `StepsNeverLandedOnItsBase` and
  `StepsNeverLandSwitched`. With the verb's refusal in place no promotion
  is in flight at a switch, so the edge's abandon is a second line the
  model does not reach on its own. The steps trace walk plays `landbase`
  (`steps-walk-landbase-<seed>`, group steps-land), driving `stream set
  --land` and `land` through the verbs layer itself. Not modelled: the
  merges themselves (a card's own merge, the base's tip) and a base
  change.

## Kept from the first design

- **Conflicts are stitched, not prevented.** Every card declares its paths
  (admission and the worker's confinement), but two cards that edit one
  file both start: only a NEEDS orders starts (2026-11-08). Their heads meet
  on the group rung; a conflict there is a rung-3 judgement, and the
  coordinator stitches it in the holistic merge.
- **In-order landing.** Producers land in score order; the soft `after`
  orders landings across streams only among cards both queued to land, and
  an `after` whose target is not merging never holds a landing (LESSONS
  2.15).
- **Base is never red from a landing.** Only the exact sha CI passed green
  is merged, and only while base is still the tip it was gated on.
- **Landing runs on its own.** The landing runs in the run loop whether or
  not the coordinator is hooked; a hold never touches it.

## What is modelled

`tla/LandEdge.tla` (layers 3 and 4): the three rungs from a tick's land
request to the base, with outside commits to base and the coordinator's
answers. Automatic moves: green to landed; with `SharedRed` (policy's
`land_on_shared_red`) a red gate whose every red is `Known` red on the
base it was gated on to landed too, and a conflict that names its card to
fix; anything else to a judgement. Checks have names: `test` runs on base
pushes and PRs, `lint` only on PRs; a tree is red on `Reds` (test with
c1 and c3, lint with c2, and what an outside commit broke). `Known(i)` is
base i's own reds on the checks that run on base, and on PR-only checks
the `proof` of the PR that merged it when that PR's head is its very tree
(an automatic landing's gate; a hand landing of a card onto the first
commit). Invariants: `SharedRedOnly` (every tree the landing put on base
is the tree CI gated and red on nothing the base it landed on was not),
`SharedRedNeverJudged` (no red judgement is all the base's own reds),
`ConflictNeverJudged` (no card judged for a conflict); on
`SharedLiveSpec` (`LandEdgeSharedLive.cfg`, faults off) `SharedRedLands`
(a merging card whose gate completed red on the base's own reds lands
with no human step, unless base moved under it first). Reversed
witnesses: `LandEdgeOwnRedLands` (any red lands), `LandEdgeNotRunIsShared`
(a PR-only check taken as red on the base with no proof),
`LandEdgeSharedRedJudged` and the live `LandEdgeSharedRedWaits` (the
v2.0.43 rule: a shared red waits for a human), `LandEdgeConflictJudged`
(a conflict waits for a human); reach checks show a landing on shared
reds, one on a PR-only red by proof, and a conflict sent to fix.
`LandEdgeHeld.cfg` runs the switch off, where
`BaseNeverRed` (every tree the landing put on base was green) holds,
reversed witness `LandEdgeHeldRedLands`. Further invariants:
`NothingLandsUnpassed` (a card enters base only in the exact tree CI gated,
or by the coordinator's hand; an outside commit brings none; a landed card
is on base), `MergingCovered` (after a tick, every merging card is under a
land judgement or its stream has a request in flight, or had one when the
tick began). Reversed witnesses, one each: `LandEdgeRedLands` (the merge
does not read the gate, so a red tree merges, breaking `SharedRedOnly`), `LandEdgeStaleGate` (base

moves under the gate and the pass merges anyway: the heads on the new tip
land, not the tree CI passed), `LandEdgeJudgementHoldsStream` (a judgement
on one card holds its whole stream, so the stream's other merging cards
are left with neither a request nor a judgement). CI takes time in the
model (`CIStep`: a gate's checks run, may fail while others run, and
complete green, red or stopped; `Late`: the wait passes), with three more
invariants: `VerdictOnlyCompleted` (red only from completed checks),
`RedIsReal` (red only on a tree that is red; a stopped gate is never red,
and is no verdict at once). Their reversed witnesses:
`LandEdgeRedWhileRunning` (a failure while checks run is judged red) and
`LandEdgeStoppedIsRed` (stopped jobs read as failed). The gate
is kept (`Kept`, `LetGo`): `GateKept` (an action property: a gate whose
CI runs is never replaced while its request is in flight) and, on
`LiveSpec` (CI that runs completes; `LandEdgeLive.cfg`),
`GateReachesVerdict` (a gate in flight reaches its verdict, or its
request an outcome, the same gate); reversed witness
`LandEdgeRebuildsInFlight` (the 2.0.36 rule: rebuilt when base moved).
A conflict names its card (`odd`) and the tick judges that card alone:
`ConflictJudgesItsCard` (a card judged for a conflict conflicts with
something), reversed witness `LandEdgeConflictJudgesGroup` (the 2.0.37
rule: the whole group judged). Reach checks show rung 2, a judgement, a
hand landing, a red gate, a no verdict, a wait that passed, a
gate kept while base moved, a group's conflict naming one card, and a
base switched under a gate in flight. The
trace walk plays CI per gate and keeps the gate as the run does, and
committed breakers are refused at their last record:
`tla/traces/landedge-breaker-red-while-running` and
`landedge-breaker-stopped-is-red` (the 2.0.36 judgements),
`landedge-breaker-rebuilds-in-flight` (the 2.0.36 run, no gate kept) and
`landedge-breaker-conflict-judges-group` (the 2.0.37 tick). `tla/Steps.tla` carries the land
judgement and the `Answer` action (land, fix, retry) on layer 3's side, with
`MergingCovered` (judgements as the tick's snapshot saw them) and the
reversed witness `StepsLandAfterHoldsUntilLanded` (the after hold kept until the earlier card lands, so a card after one sent to fix sits with no request).
Landed means on main is modelled there too: `w.ob` (the merging producers
on base), `onmain` (the producers whose work is on main, set only by a
promotion, a landing onto a main base or a hand landing on main), stream
`s2`'s base not main in the land and burst configurations, the promote
request (`PromReq`) and its results, and the invariant `LandedOnMain`
(every landed producer is in `onmain`), with `MergingCovered` counting a
promotion in flight. Its reversed witness `StepsLandedBeforeMain` records
a merge onto a base that is not main as landed and breaks `LandedOnMain`;
reach checks show a promote request, a card on base and a landing off a
main base reaching main. The
code is bound to `LandEdge.tla` by `modules/edge/git/trace_test.go`
(`TestLandEdgeTraceRefinementWalk`: `LandPass` on the git fake and a
truthful forge, with the tick, outside commits and the answers played by
the walk), checked by `tla/check-trace.sh LandEdge`.

## Known gaps

- **A stale land request.** A land request is planned from the tick's view
  and carries no fence against a coordinator's answer made after it: an
  answer (fix) that races a tick can leave a request in flight for a head
  that was just sent to fix, and a green one would merge it. Layer 3 then
  records nothing (the card is no longer merging at that head), but the
  head is on base. `Steps.tla`'s `EdgeAfterAccepted` states the race rather
  than forbidding it.
- **`flowing` is validated and not used.** Rung 2 is taken whenever
  `backed_up` or more heads wait; there is no hysteresis back to rung 1.
- **Pending CI has no bound of its own.** A check that never leaves pending,
  with none failed, is met by the stall judgement, not by `ci_wait`; one
  failed while others run is bounded by `ci_wait` (`ci_no_verdict`).
- **Why a job was killed is not known here.** Exit 137 is the same for a
  runner's time limit, the out-of-memory killer and a hand kill. A kill
  that writes a second failure annotation (a fleet's "CI rule" line, or
  "Process completed with exit code 1.") reads as red, with its failing
  lines: by design, a real red is never read as no verdict.
- **Stream mode `group`** is accepted and behaves as `auto`.
- **A base that moves faster than CI.** A green gate merges only while the
  base is still the tip it was gated on; if the base always moves within
  one CI run, a group is green, let go, built again, and never merges. The
  coordinator sees no judgement for it (each pass is asked again). Not
  seen live yet; the fix would be a policy choice (merge a green gate whose
  base moved by a fast-forward-safe rule, or hold other landings).
- **A forgejo stream's red base opens no base-red judgement.** The base
  watch (`run/basewatch.go`) reads github streams only; a forgejo
  stream's landing still reads the base tip's checks on a red pass
  (shared red), but nothing watches the base between landings.
- **Forgejo's mergeable is read as UNKNOWN when false.** Forgejo says
  neither "checking" nor "conflicting" apart from false; a gated head
  contains the base tip, so it cannot conflict while that tip stands, and
  the landing waits (pending) rather than judging a conflict.
- **The kept gate is in memory.** A restart mid-landing builds on the tip
  as it is, once.

## Where it lives

- Layer 3 (`modules/steps/land.go`): land requests (rung choice, order, the id),
  results (landed as one group; anything else a land judgement), the
  unlanded report; `modules/steps/judge.go`: the land judgement's choices and no
  deadline.
- Layer 2 (`modules/card`): `OnBase{Head, Merge, Base}`, the on-base
  record; `modules/store/landings.go`: the reasons (`landed on main`, `on
  base`), `BaseMerge`; `modules/store/pg.go` `migrateLanded`: the store's
  migration.
- Layer 4 (`modules/edge/git/land.go` `LandPass` and `PromotePass`; `Git.Main`; `modules/edge/forge` (and `modules/edge/forgejo` for a forgejo stream) PR, Checks, Merge,
  FailedLines): one pass of either automatic rung, a red one with the base
  tip's own red beside it; `modules/edge/git/git.go`: the
  group branch's name and its blockers.
- Layer 6 (`modules/run/edges.go`): passes asked again on pending CI and a moved
  base, `ci_wait` for absent CI, the facts, whether a landing is on main
  (`InboxItem.Main`); `modules/verbs/land.go`: `land`, the
  group branch at `stream add`; `modules/verbs/judge.go`: the answers;
  `cmd/nova-sprint/lander.go`: the hand merge as the host's gh identity, and
  `OnMain`; `modules/verbs/check_landing.go`: the on-base count.
