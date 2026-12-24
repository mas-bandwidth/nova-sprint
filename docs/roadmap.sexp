; docs/roadmap.sexp: the data the tables in ROADMAP.md are generated from (nova-roadmap render).
(:schema 1
 :root "goal"
 :page (:roadmaps ("future" "resources" "width-throughput" "width-intelligence" "width-measure" "inside-nexus"))
 :nodes
 ((:id "goal" :type :work-set :children ("future" "resources" "width" "inside-nexus"))
  (:id "future" :type :roadmap :title "Future work"
   :rows (
     ("admission-refuses-functional-done-when" "add refuses a DONE-WHEN that runs functional tests, which cannot run inside the wall")
     ("deal-skips-old-binary-rows" "The dealer never deals to a row whose advertised binary is older than the run's version")
     ("missing-toolchain-refuses" "A missing toolchain inside the wall is a refusal at admission or a fault, never a bounce")
     ("per-row-stream-exclusion" "Exclude a stream from a row (needs a schema change)")
     ("runner-registrations-as-records" "Runner registrations stored as nova-config records")
     ("steps-model-covers-holds-and-limits" "Steps.tla gains the holds/limits/silence/Gone step (the model gap under #702's bug)")
     ("policy-limits-read-by-steps" "The nine validated policy limits read by the steps instead of Engine.* constants")
     ("policy-diff" "policy diff vA vB: a line diff of two policy versions (deleted 2026-11-08; policy show each and diff them)")
     ("provider-balance-reconcile" "cost reconcile: provider balance falls set beside the priced API records, a cost-gap judgement hourly (deleted 2026-11-08 with modules/cost; the sprint.balances table stays)")
     ("land-rate-and-flap-alarms" "Delete the land-rate and flap alarms, the flaps column and SetRowFlaps (decision 6, not done: engine code under PR #714)")
     ("engine-dead-code-pass" "Engine dead code (dropped from the 2026-11-08 pass): card/values.go mirror of store/check.go; replay.go write-applier; WaiveRed and the red column; the Edit event; Rescore and score; Released, single AskRead, SetCardAfter, ImportedReason; the deadcode list (verbs, edge, policy, card, steps, store, worker, dash, run); schema column drops")
     ("faults-limit-hold-witness" "The faults limit, its hold and the Steps limits witness (wip: model the limits step)")
     ("up-simplification" "up simplified: no two-phase handoff, no provider key step, no saved choices or --run-on, no --version adoption, no setup-time backup verify (S6 S3 S10 S14 S21)")
     ("stop-holds-landing-in-flight" "A stop holds a landing or promotion already in flight: it merges nothing until start (PR #741, parked)")
     ("add-adopts-card-branch" "add adopts a card's existing branch as its head, so a continuing card starts from it (PR #726, parked)")
     ("steps-model-covers-rest" "Steps.tla gains the rest after faults: a resting row is offered to policy but not dealt to (the model gap under #740)")
     ("next-json-answers-small" "next --json answers small: the finished cards of the epoch listed in brief, or only the last few (82-214 KB on nine benches on 2026-11-09, past the worker's old 64 KiB cap; the worker now reads 16 MiB and names a truncated answer, so the fix here is the size, not the parse)")
     ("ci-flakes" "Functional flakes fixed: TestFunctionalClearWhileWorkersBeat (clear's seq fence refused: store at seq N+1, expected N, a beat landing between read and clear), TestFunctionalEvaluatorMemoryCap (failed once on main), a postgres start failure in a functional run; and the trace job near the 2-minute runner limit (55-130 s, cancelled on 7 of the 2026-11-09 landing runs)")
     ("coordinator-seat-model" "A model of the coordinator's seat: one coordinator; hook, unhook and up --take-over, the take-over moving the seat whether the old coordinator is on the bus or gone, with a reversed witness (two coordinators at once); no module covers it (Setup.tla has the walk's steps, Store.tla the PutRow write)")
     ("auto-down-after-missed-takes" "A row that misses N takes in a row is unhooked by the sprint (its hand returned) with a DOWN line to the coordinator; a take or a re-hook resets the count (new mechanism: needs the owner's agreement)")
     ("no-progress-line" "NO-PROGRESS: a row whose taken cards show no progress within the bound gets one line to the coordinator naming the row, the cards and the minutes since its last progress; last progress shown in show <row> and on the dashboard; detect and tell only (new mechanism: needs the owner's agreement)")
     ("taken-over-notice-survives-restart" "TAKEN OVER survives a failed send and a restart: a durable pending-notice marker for the coordinator a take-over unhooked (LAYER-6-RUN, Taking the seat: a restart before it is sent does not send it)")
     ("coordinator-verbs-fenced-on-the-seat" "Every coordinator verb checks at commit that the caller still holds the seat: judge, land, hold, drop, policy, add, clear and unhook <row> check it only on the read, so after a take-over the old coordinator's op in flight commits; stream add, stop, start and identity are fenced (UnchangedSince Hooks)")
     ("base-repair-lands-on-its-own-gates" "A card that repairs a red base lands on its own gates: when main is red, a card whose stream exists to make it green is gated on its own DONE-WHENs and its CI checks that were green at the base or that it names, never refused because the base is red")
     ("bench-verdict-from-the-pushed-head" "A bench run's verdict comes from the pushed head and the DONE-WHENs the worker runs, as in v1, never from a result.json the model must write; bench ok% near 100% on a real board is the release bar")
     ("invalid-op-ends-only-itself" "A tick op the store's check refuses as invalid ends only itself: the tick's later ops still apply, as after a refusal, and the run still says so")
     ("no-verdict-is-never-red" "A card's no verdict (a timed-out or stopped check) stays run again after the bounded re-runs, never turned into a red bounce: a timeout is never a failure")
     ("dealt-untaken-stays-ready" "A card dealt but not taken stays ready, offered to its holder row; it is working only once the holder's take is recorded")
     ("unauthenticated-key-proxy" "The worker's loopback key proxy refuses callers without the worker's per-process token: it forwarded any local login's request with the real provider key (closed by PR #879)")
     ("job-root-private" "The worker's job root and every directory holding a job's files are 0700, so no other login reads a log or env output carrying the key-proxy token")
     ("proxy-key-per-job" "Each run's proxy key is its own (an HMAC of the consumer, epoch, gen and attempt under the worker's secret): a job cannot spend as another job or another run, or record or clear their provider status")
     )
   :columns (("done" "done"))
   :cells (
     ("admission-refuses-functional-done-when" "done" "t-admission-refuses-functional-done-when")
     ("deal-skips-old-binary-rows" "done" "t-deal-skips-old-binary-rows")
     ("missing-toolchain-refuses" "done" "t-missing-toolchain-refuses")
     ("per-row-stream-exclusion" "done" "t-per-row-stream-exclusion")
     ("runner-registrations-as-records" "done" "t-runner-registrations-as-records")
     ("steps-model-covers-holds-and-limits" "done" "t-steps-model-covers-holds-and-limits")
     ("policy-limits-read-by-steps" "done" "t-policy-limits-read-by-steps")
     ("policy-diff" "done" "t-policy-diff")
     ("provider-balance-reconcile" "done" "t-provider-balance-reconcile")
     ("land-rate-and-flap-alarms" "done" "t-land-rate-and-flap-alarms")
     ("engine-dead-code-pass" "done" "t-engine-dead-code-pass")
     ("faults-limit-hold-witness" "done" "t-faults-limit-hold-witness")
     ("up-simplification" "done" "t-up-simplification")
     ("stop-holds-landing-in-flight" "done" "t-stop-holds-landing-in-flight")
     ("add-adopts-card-branch" "done" "t-add-adopts-card-branch")
     ("steps-model-covers-rest" "done" "t-steps-model-covers-rest")
     ("next-json-answers-small" "done" "t-next-json-answers-small")
     ("ci-flakes" "done" "t-ci-flakes")
     ("coordinator-seat-model" "done" "t-coordinator-seat-model")
     ("auto-down-after-missed-takes" "done" "t-auto-down-after-missed-takes")
     ("no-progress-line" "done" "t-no-progress-line")
     ("taken-over-notice-survives-restart" "done" "t-taken-over-notice-survives-restart")
     ("coordinator-verbs-fenced-on-the-seat" "done" "t-coordinator-verbs-fenced-on-the-seat")
     ("base-repair-lands-on-its-own-gates" "done" "t-base-repair-lands-on-its-own-gates")
     ("bench-verdict-from-the-pushed-head" "done" "t-bench-verdict-from-the-pushed-head")
     ("invalid-op-ends-only-itself" "done" "t-invalid-op-ends-only-itself")
     ("no-verdict-is-never-red" "done" "t-no-verdict-is-never-red")
     ("dealt-untaken-stays-ready" "done" "t-dealt-untaken-stays-ready")
     ("unauthenticated-key-proxy" "done" "t-unauthenticated-key-proxy")
     ("job-root-private" "done" "t-job-root-private")
     ("proxy-key-per-job" "done" "t-proxy-key-per-job")
     ))
  (:id "resources" :type :roadmap :title "Resources"
   :rows (
     ("resources-defined-across-the-fleet" "The user defines resources across the fleet: CPUs, memory, GPUs, or anything else")
     ("cards-acquire-and-release-resources" "A card acquires the resources it needs to do its work, and releases them when it is done")
     ("resource-tags-on-cards-and-runners" "Cards and GitHub runners carry resource tags that say what resources they need to run")
     ("resource-amounts" "A resource can have a number, and a card or a runner says how much of it it needs to run: RAM in GB, a GPU amount, or cores in a unit that allows for cores of different power")
     ("resource-kinds" "Some resources are just things, which a machine has or does not have; others, like CPU and memory, are amounts that can be split up and shared")
     ("v3-resources-spec" "The v3.0.0 resources specification (docs/SPEC-V3.md) reviewed and settled: tags and whole-number resources replace a bench's width, cards hold resources through nova-reserve, CI jobs win (draft in closed PR #834, branch idea/cards-require-resources)")
     )
   :columns (("done" "done"))
   :cells (
     ("resources-defined-across-the-fleet" "done" "t-resources-defined-across-the-fleet")
     ("cards-acquire-and-release-resources" "done" "t-cards-acquire-and-release-resources")
     ("resource-tags-on-cards-and-runners" "done" "t-resource-tags-on-cards-and-runners")
     ("resource-amounts" "done" "t-resource-amounts")
     ("resource-kinds" "done" "t-resource-kinds")
     ("v3-resources-spec" "done" "t-v3-resources-spec")
     ))
  (:id "t-admission-refuses-functional-done-when" :type :task :title "add refuses a DONE-WHEN that runs functional tests, which cannot run inside the wall" :state :todo)
  (:id "t-deal-skips-old-binary-rows" :type :task :title "The dealer never deals to a row whose advertised binary is older than the run's version" :state :todo)
  (:id "t-missing-toolchain-refuses" :type :task :title "A missing toolchain inside the wall is a refusal at admission or a fault, never a bounce" :state :todo)
  (:id "t-per-row-stream-exclusion" :type :task :title "Exclude a stream from a row (needs a schema change)" :state :todo)
  (:id "t-runner-registrations-as-records" :type :task :title "Runner registrations stored as nova-config records" :state :todo)
  (:id "t-steps-model-covers-holds-and-limits" :type :task :title "Steps.tla gains the holds/limits/silence/Gone step (the model gap under #702's bug)" :state :todo)
  (:id "t-policy-limits-read-by-steps" :type :task :title "The nine validated policy limits read by the steps instead of Engine.* constants" :state :todo :note "escalate_after frontier_after flap_limit idle_floor land_target faults same_finding reports_per_tick route_rest_window")
  (:id "t-policy-diff" :type :task :title "policy diff vA vB: a line diff of two policy versions (deleted 2026-11-08; policy show each and diff them)" :state :todo :note "was modules/policy/diff.go, a linear-space LCS refused above 10,000 lines")
  (:id "t-provider-balance-reconcile" :type :task :title "cost reconcile: provider balance falls set beside the priced API records, a cost-gap judgement hourly (deleted 2026-11-08 with modules/cost; the sprint.balances table stays)" :state :todo)
  (:id "t-land-rate-and-flap-alarms" :type :task :title "Delete the land-rate and flap alarms, the flaps column and SetRowFlaps (decision 6, not done: engine code under PR #714)" :state :todo)
  (:id "t-engine-dead-code-pass" :type :task :title "Engine dead code (dropped from the 2026-11-08 pass): card/values.go mirror of store/check.go; replay.go write-applier; WaiveRed and the red column; the Edit event; Rescore and score; Released, single AskRead, SetCardAfter, ImportedReason; the deadcode list (verbs, edge, policy, card, steps, store, worker, dash, run); schema column drops" :state :todo :note "subtraction report S11 S12 S20 S22 S24 S25 S26 S29; no branch")
  (:id "t-faults-limit-hold-witness" :type :task :title "The faults limit, its hold and the Steps limits witness (wip: model the limits step)" :state :todo :note "branch fix/engine-pr1-limits-rows (pushed 2026-11-08)")
  (:id "t-up-simplification" :type :task :title "up simplified: no two-phase handoff, no provider key step, no saved choices or --run-on, no --version adoption, no setup-time backup verify (S6 S3 S10 S14 S21)" :state :todo :note "pushed branch parked/up-simplification")
  (:id "t-stop-holds-landing-in-flight" :type :task :title "A stop holds a landing or promotion already in flight: it merges nothing until start (PR #741, parked)" :state :todo :note "branch rowan/ns-fix-stop-landing. Open: (1) the code reads the stop as of the run's last fold, up to about one tick old, so a stop inside that window still merges; Run.tla guards DeliverEdge on the store's stop, so the model should guard on the observed stop with the fold lag as its own action; (2) NoEdgeWhileStopped restates the DeliverEdge guard, no trace reaches the land goroutine, and resume-after-start has no fairness or liveness property: the model is not bound to the code; (3) what a held landing does across a clear: after stop, clear, start it may resume and merge a request from the old epoch (unverified)")
  (:id "t-add-adopts-card-branch" :type :task :title "add adopts a card's existing branch as its head, so a continuing card starts from it (PR #726, parked)" :state :todo :note "branch fix/adopt-card-branch. Open: (1) the adopted head can go stale before the first deal: the worker's push lease is the branch tip at staging (leaseFrom_internal), so commits pushed after add are overwritten; (2) any sprint/<stream>/<id> left by a dropped card or a reused id is adopted silently; (3) whether adoption is opt-in (the brief asks for it) rather than automatic, and whether a PR on a branch with another name is covered")
  (:id "t-steps-model-covers-rest" :type :task :title "Steps.tla gains the rest after faults: a resting row is offered to policy but not dealt to (the model gap under #740)" :state :todo :note "ServingOpen and Eligible have no rest term; the steps trace walk never reaches a rest (RouteRestAfter 100 in trace_test.go), so the deal's rest filter, the held unserved judgement and the no-miss answer are covered by unit tests only")
  (:id "t-next-json-answers-small" :type :task :title "next --json answers small: the finished cards of the epoch listed in brief, or only the last few (82-214 KB on nine benches on 2026-11-09, past the worker's old 64 KiB cap; the worker now reads 16 MiB and names a truncated answer, so the fix here is the size, not the parse)" :state :todo :note "modules/verbs/next.go fillInventory: Final is every done or failed consumer the row holds; the worker reads Final too (recover.go holders_internal: a finished card on disk is gone, a failed one is cancelled), so a shorter list must still name every finished card with a job on the bench")
  (:id "t-ci-flakes" :type :task :title "Functional flakes fixed: TestFunctionalClearWhileWorkersBeat (clear's seq fence refused: store at seq N+1, expected N, a beat landing between read and clear), TestFunctionalEvaluatorMemoryCap (failed once on main), a postgres start failure in a functional run; and the trace job near the 2-minute runner limit (55-130 s, cancelled on 7 of the 2026-11-09 landing runs)" :state :todo :note "each re-run only on evidence: same test, same symptom, green on main; a flake is fixed (a fence that tolerates row-only writes, a cap measured under load, a postgres start retried or its cause named), never muted")
  (:id "t-coordinator-seat-model" :type :task :title "A model of the coordinator's seat: one coordinator; hook, unhook and up --take-over, the take-over moving the seat whether the old coordinator is on the bus or gone, with a reversed witness (two coordinators at once); no module covers it (Setup.tla has the walk's steps, Store.tla the PutRow write)" :state :todo :note "added 2026-11-10 with up --take-over (asked: Add takeover to up); the take-over is unit-tested in modules/verbs/takeover_test.go; the model would own rows' sess and role and OneCoordinator")
  (:id "t-auto-down-after-missed-takes" :type :task :title "A row that misses N takes in a row is unhooked by the sprint (its hand returned) with a DOWN line to the coordinator; a take or a re-hook resets the count (new mechanism: needs the owner's agreement)" :state :todo :note "asked 2026-11-10 after aurora sat for hours re-dealt with 'in aurora's hand 180 s, not taken; back to the queue'. Proposed: N = the faults limit (3, 'consecutive faults, reset by a success'), so about 9 minutes at ready_take 180 s; a fold count of a row's consumers withdrawn with ', not taken; ', reset by a cursor take, a done report or a re-hook; the close is the existing unhook plus the hand return of PR #769; the coordinator's own row is never unhooked by it. Model first in Steps.tla: a miss count, Take/Untaken env moves, the close at the limit, an invariant that no row is dealt to past N misses, a reversed witness without the close; bound by the trace walk, which today never takes (ready_take a day), so the walk needs takes for the binding to mean anything")
  (:id "t-no-progress-line" :type :task :title "NO-PROGRESS: a row whose taken cards show no progress within the bound gets one line to the coordinator naming the row, the cards and the minutes since its last progress; last progress shown in show <row> and on the dashboard; detect and tell only (new mechanism: needs the owner's agreement)" :state :todo :note "asked 2026-11-10 (holding cards and answering bus challenges is not work); never a release or an unhook for lack of progress. Proposed bound: the card's tier deadline, ready_take + the consumer time of its tier (flash 900 s, pro 2700, heavy 5400, frontier 7200). The store keeps no push or head history, so progress is a report or a finish unless head moves are recorded; say so in the line. A per-row last progress folded from events, published to the dashboard feed beside landings; model with a reversed witness (a silent row never told)")
  (:id "t-taken-over-notice-survives-restart" :type :task :title "TAKEN OVER survives a failed send and a restart: a durable pending-notice marker for the coordinator a take-over unhooked (LAYER-6-RUN, Taking the seat: a restart before it is sent does not send it)" :state :todo :note "found 2026-11-10 on PR #778: CatchUp's replay floor (modules/run/push.go) is the lowest cursor of the rows hooked in, so once they are pushed past the take-over its event is never replayed for the unhooked row. Weighed: the floor at every push cursor (5 lines, but a long-gone row's cursor drags every restart back without bound, and a coordinator with no cursor is still missed); a marker the take-over op writes (new durable state shared by verbs and run); holding other cursors below an unsent take-over notice (a cursor protocol change, outside Run.tla's fixed recipients)")
  (:id "t-coordinator-verbs-fenced-on-the-seat" :type :task :title "Every coordinator verb checks at commit that the caller still holds the seat: judge, land, hold, drop, policy, add, clear and unhook <row> check it only on the read, so after a take-over the old coordinator's op in flight commits; stream add, stop, start and identity are fenced (UnchangedSince Hooks)" :state :todo :note "found 2026-11-10 on PR #778 (a take-over needs nothing from the old coordinator, so it can be mid-verb); the record fences on the cards and judgements still hold, only the authority is stale; also unhold, priority, relink, replace and stream set (moves.go commits steps.Verb's op, which checks the coordinator on the snapshot, steps/request.go); TestCoordinatorVerbsFencedOnTheirHook states the intent for the fenced three")
  (:id "t-base-repair-lands-on-its-own-gates" :type :task :title "A card that repairs a red base lands on its own gates: when main is red, a card whose stream exists to make it green is gated on its own DONE-WHENs and its CI checks that were green at the base or that it names, never refused because the base is red" :state :todo :note "found 2026-11-10: schema main red on 116 checks; the 35 schema-main cards written to fix them each landed ci_red 'the base itself is red' and waited for a hand landing (land.<card> answered land), a deadlock the coordinator breaks one card at a time. Proposed: a stream marked as base repair (or every stream when the base is red) gates a landing on the checks red at the head and green at the base, plus the card's own named checks")
  (:id "t-invalid-op-ends-only-itself" :type :task :title "A tick op the store's check refuses as invalid ends only itself: the tick's later ops still apply, as after a refusal, and the run still says so" :state :todo :note "found 2026-11-16: one judgement op that wrote a judgement twice was invalid at the store's check, apply (modules/run/tick.go) returned at once, and for about 25,000 ticks no later op of any tick was applied: nothing was dealt, landed or judged behind it. The planner defect is fixed and the run now opens an engine judgement about the tick (tickInvalid), but the rule itself stands: an invalid op is a planner defect, so the tick stops. A refused op already ends only itself (it is kept for the next plan). Changing it changes the tick Run.tla models (ApplyOp) and its trace binding, and what a later op may assume of an earlier one in the same tick (the hold and judge ops of a group ride together; ops of other groups are fenced on their own records): model it first, with a reversed witness of today's rule (one invalid op starves every later op for ever), then change apply. The owner's to rule on")
  (:id "t-bench-verdict-from-the-pushed-head" :type :task :title "A bench run's verdict comes from the pushed head and the DONE-WHENs the worker runs, as in v1, never from a result.json the model must write; bench ok% near 100% on a real board is the release bar" :state :todo :note "found 2026-11-10: epoch 3 benches 2 ok of 54 (friends 100%); nearly every failure is 'the harness exited 1 without writing result.json' (modules/edge/worker/harness.go, ClassifyJob and classifyExitAndTail_internal) with the model mid-work in the tail. Restore v1's bench path from the history before the v2 rewrite; record opencode's own exit cause so a provider or context failure is a fault; the hetzner2 worker log stopped writing at 02:57Z, look at why")
  (:id "t-no-verdict-is-never-red" :type :task :title "A card's no verdict (a timed-out or stopped check) stays run again after the bounded re-runs, never turned into a red bounce: a timeout is never a failure" :state :todo :note "found 2026-12-10 in the cold read of PR #873: after maxReruns, a single-card shared-red no-verdict gets OwnRed=true (modules/run/edges.go, the len(r.Heads) == 1 branch), and redFix moves the card to card.Red with 'timed out or stopped repeatedly' (modules/steps/land.go). A leg the runners keep dropping (no runner, a not-verified -everywhere check) so ends as a red bounce against the card. The rule is that a timeout or a stop is never a failure: the card's answer stays no verdict, run again (or held for the owner after the bound), never red. Pre-existing; not fixed in #873")
  (:id "t-dealt-untaken-stays-ready" :type :task :title "A card dealt but not taken stays ready, offered to its holder row; it is working only once the holder's take is recorded" :state :todo
   :said ("Glenn, live, 2026-12-11 about 03:19Z: It's acting as if somebody is working on things (cards are in working state). Silly." "Glenn, live, 2026-12-11 about 03:22Z, correcting a proposed dealt state: That's what 'ready' means man")
   :note "FACTS (epoch 9, 2026-12-11): the run dealt 24 cards to two friend rows; the person had stopped one row's AI and nexus was holding its wakes, the other was busy reviewing. None of the 24 was ever taken (gen 0, empty head, empty branch, empty author), yet show and queue reported all 24 as state=working. When the sprint was stopped and the rows held, the 24 consumers ended as fail. WHY: by design the deal is the take (defect 52, intent rule 33, 2026-11-07): modules/card/move.go:385 (mover.cut) writes the consumer working at the deal, and move.go:408 (mover.start) writes the producer working in the same op; AskRead cuts reads through the same cut. take (modules/verbs/take.go:76 runTake) moves no card: it only writes the acknowledgement cursor steps.AckCursor (take.go:133); take.go:113 refuses a ready consumer as dealt before the deal became the take, and modules/steps/holds.go:36-37 withdraws any ready consumer in a hand. Nexus takes a deal on the AI's behalf at the wake that delivers it (nexus src/server/bus_sprint.cpp), so an AI whose wakes are held never takes, while the store says working. DECISION (Glenn's correction: no new state): a dealt, untaken card stays ready, producer and consumer alike; the holder named on the consumer is only the row it is offered to, and the deal time is the deal op's time (steps tick.dealtAt). take becomes the card move that records it: consumer ready to working and producer ready to working, fenced on gen, the holder only; a repeat take of a working card by its holder prints the same receipt and writes nothing (the ack cursor is retired). The attempt number and the cleared author stay at the deal (the consumer is named .w<attempt> there); the consumer deadline runs from the take; ready_nag and ready_take key on ready with a holder, not on working and unacknowledged. A ready producer with a live offered consumer is not dealt again (mover.noLive already refuses a second Start); a row's width counts its offered and its working consumers together, so the dealer never offers past width. holds.go:36-37 and the take.go:113 refusal go; a nexus take at wake is the holder's take. COUNTS: queue lines keep state=ready and add the offer (holders=<row>, dealt=<time>); queue, show and nexus's summaries (nexus tools/sprint/shape.go queueSummary and snapshotSummary, which count by the state field) count ready-offered apart from ready-unoffered and working. CANNOT TAKE: an offered card whose holder cannot take it says so on its line: the row is held, down or not hooked in (holds.go closed), each returned by the next tick under hard requirement 2; and the case the sprint cannot see, an AI the person stopped whose wakes nexus holds: decided that nexus holds that AI's sprint row with reason stopped by the person while it holds its wakes, so the sprint returns its hand and offers the cards elsewhere (a nexus counterpart, owed on nexus's roadmap); until then an offered card past ready_nag on a nexus row reads offered N s, not taken. Also owed: ready_take (180 s by default) should have returned the 24 long before the stop; the fix finds why it did not, the first suspect being steps View.Acked (modules/steps/view.go:107-109), which counts a consumer with an empty model as acknowledged, so it is never nudged or withdrawn. FAIL ON STOP OR HOLD, answered: the stop itself withdraws nothing (modules/verbs/operate.go writes only SetStopped); the held rows' hands were returned by steps holds.go:35 with reason released: returned from row <row> (held); dealt again, branch and head kept (card.ReturnedPrefix, modules/card/card.go:391-395), and the withdraw writes state fail (move.go:1266) because a consumer's only final states are done and fail; its result stays empty, so no OK% counts it, and the producer goes back to ready. So the outcome is right (back to the queue, no blame) and the word is wrong. Decided: a consumer whose reason starts released: shows as returned (ReturnedPrefix) or withdrawn (any other release) in show, queue, next and nexus's summaries and is never counted as fail; the store keeps fail as the final state with the reason (no new consumer state, no schema change, as card.Held derives held from waiting and its reason); one returned before any take says never taken. MODELS: the state lives in tla/CardMachine.tla (Start and AskRead cut working; CStates; DealIsTake at line 1128; witness CardCutReady) and tla/Steps.tla (There is no Take at line 979; DealIsTake at line 1186; the nudge and ready_take not modelled, line 124). Both are extended: a Take action, DealIsTake replaced by an invariant that no consumer is working without its holder's take, a reversed witness (working without a take), and Steps gains the take and the ready_take withdraw. Docs rewritten with it: docs/ENFORCED.md rows L2-M19 and L3-G10, docs/LAYER-2-CARD-MACHINE.md Deal is take, docs/LAYER-3-STEPS.md In hand, docs/SEAMS.md:197. Hard requirements 1 to 4 are unchanged; requirement 2 returns offered cards as it returns working ones.")
  (:id "t-unauthenticated-key-proxy" :type :task :title "The worker's loopback key proxy refuses callers without the worker's per-process token: it forwarded any local login's request with the real provider key (closed by PR #879)" :state :done
   :evidence ("modules/edge/worker/proxy_auth_test.go: TestKeyProxyRefusesRequestsWithoutTheProcessToken, TestKeyProxyForwardsTheProcessTokenAndRecordsTheJob, TestProxyKeyCarriesA128BitToken" "PR #879")
   :note "found 2026-12-12: KeyProxy (modules/edge/worker/proxy.go) on 127.0.0.1 (e.g. 127.0.0.1:61180 on mini-m5, run as the person's login) swapped in the real key for any request, and the harness's key was the fixed placeholder nova-proxy-placeholder-<consumer>, so another login on the host (a CI runner login) could spend the DeepSeek and Inception keys. Fixed: ProxyKey carries a 128-bit crypto/rand token made at worker start; ServeHTTP checks it in constant time (Bearer or x-api-key) before routing and answers 401 otherwise")
  (:id "t-job-root-private" :type :task :title "The worker's job root and every directory holding a job's files are 0700, so no other login reads a log or env output carrying the key-proxy token" :state :done
   :evidence ("modules/edge/worker/jobroot_private_test.go: TestTakenJobsDirectoriesArePrivate, TestProbeDirectoriesArePrivate, TestServeRowMakesAnOlderWorkersJobRootPrivate, TestServeRowRefusesAJobRootThatIsNotADirectory")
   :note "follow-up (b) of PR #879's cold read, 2026-12-12: live job dirs were 0755 (runner.go initJob, worker.go writeKept), so a harness log or env output could put the proxy token in a world-readable file while the worker runs. Fixed: PrivateDirs (jobs, probes, quarantine, records, retired, remotes) made or tightened to 0700 by ServeRow before the bus hook; job, probe and kept-record directories made 0700")
  (:id "t-proxy-key-per-job" :type :task :title "Each run's proxy key is its own (an HMAC of the consumer, epoch, gen and attempt under the worker's secret): a job cannot spend as another job or another run, or record or clear their provider status" :state :done
   :evidence ("modules/edge/worker/proxy_jobkey_test.go: TestKeyProxyRefusesAJobsKeyRenamedToAnotherJob, TestProxyKeysDifferPerJob, TestKeyProxyARenamedKeyCannotClearAnotherJobsStatus, TestAProxyKeyIsPerRun")
   :note "follow-up (a) of PR #879's cold read, 2026-12-12: every job of a worker shared the token and the job name was just the text after it, so one job could record or clear provider statuses under another job's name (bench integrity, not key spend). Fixed: a run's key is nova-proxy-placeholder-<mac>-<consumer>@e<epoch>.g<gen>.a<attempt>, <mac> the first 128 bits of HMAC-SHA256 over that name under a 256-bit per-process secret no job holds; ServeHTTP checks the MAC against the name, in constant time, and the runner reads and records the run's status under the same name (a consumer id is reused across gens, attempts and epochs; the cold read of PR #881)")
  (:id "t-resources-defined-across-the-fleet" :type :task :title "The user defines resources across the fleet: CPUs, memory, GPUs, or anything else" :state :todo :note "the owner, 2026-11-15: 'Here the user will define resources, it might be, CPUs, it might be, memory, GPU ... whatever, across the fleet.' An idea, not designed: what a resource is, where it is declared and how much of it each machine has are the owner's to settle")
  (:id "t-cards-acquire-and-release-resources" :type :task :title "A card acquires the resources it needs to do its work, and releases them when it is done" :state :todo :note "the owner, 2026-11-15: 'cards will need to acquire and release resources to do their work.' Today a bench's nova-reserve slots are the only limit on work in flight")
  (:id "t-resource-tags-on-cards-and-runners" :type :task :title "Cards and GitHub runners carry resource tags that say what resources they need to run" :state :todo :note "the owner, 2026-11-15: 'cards and github runners will have resource tags, and these resource tags will say what resources they need to run.' His example: 'a machine might have a ps5 toolchain and a ps5 attached to run. ok, that's a ps5 tag. etc.' So a tag can name a thing a machine has (a toolchain and a device), not only a quantity")
  (:id "t-resource-amounts" :type :task :title "A resource can have a number, and a card or a runner says how much of it it needs to run: RAM in GB, a GPU amount, or cores in a unit that allows for cores of different power" :state :todo :note "the owner, 2026-11-15: 'a resource can also have a number', 'and cards/runners can specify how much of something they need to run', 'eg. ram in gb', 'or cores (in some unit that makes sense, given different cores have different power)'. The unit for cores is not chosen")
  (:id "t-resource-kinds" :type :task :title "Some resources are just things, which a machine has or does not have; others, like CPU and memory, are amounts that can be split up and shared" :state :todo :note "the owner, 2026-11-15: 'or GPU amount', 'my point is some resources are just things.', 'you have it or you don't, but some resources like CPU, memory can be split up and shared.'")
  (:id "t-v3-resources-spec" :type :task :title "The v3.0.0 resources specification reviewed and settled" :state :todo
   :note "Draft in closed PR #834, branch idea/cards-require-resources (kept): one file, docs/SPEC-V3.md, no code. A bench's width becomes tags and whole-number resources; a consumer card holds what its work needs through an upgraded nova-reserve; CI jobs hold resources too and win (cards yield and pause; a machine is never counted over what it has); the board's Fleet section becomes Resources. Each rule is marked [G] (the owner's decision) or [R] (Rowan's choice, open to being overruled); its section 11 lists the open questions. v2 stays the version in use.")
  ; Width (Glenn, 2026-11-29): more accepted cards per hour from the same machine, by throughput across cards and intelligence on one card, measured by one benchmark and one scorecard.
  (:id "width" :type :work-set :children ("width-throughput" "width-intelligence" "width-measure"))
  (:id "width-throughput" :type :roadmap :title "Width: throughput across cards"
   :rows (
     ("width-ready-queue" "A ready queue of independent cards, so a free lane always has a card to take")
     ("width-handoff-at-waits" "Hand-off at real waits (CI): a card waiting on CI gives up its lane, and takes one again when the result comes")
     ("width-reserve-to-finish" "Capacity reserved to finish: cards near landing are never starved by new starts")
     ("width-flash-pro-budgets" "Separate flash and pro budgets, with a bounded pro diagnosis of a stalled flash card")
     ("width-tuning" "Width tuned against the whole machine, with inky's counters")
     )
   :columns (("done" "done"))
   :cells (
     ("width-ready-queue" "done" "t-width-ready-queue")
     ("width-handoff-at-waits" "done" "t-width-handoff-at-waits")
     ("width-reserve-to-finish" "done" "t-width-reserve-to-finish")
     ("width-flash-pro-budgets" "done" "t-width-flash-pro-budgets")
     ("width-tuning" "done" "t-width-tuning")
     ))
  (:id "width-intelligence" :type :roadmap :title "Width: intelligence on one card"
   :rows (
     ("width-best-of-n" "Best-of-N judged by tests, with a judge lane where the tests are thin")
     ("width-writer-reviewer" "Writer plus reviewer lanes")
     ("width-planner-critic" "Planner plus critic")
     ("width-verification-lane" "A verification lane")
     ("width-parallel-reading" "Parallel reading lanes feeding a lead")
     ("width-voting" "Voting on decisions")
     ("width-explore-prune" "Exploration with pruning")
     ("width-inky-first" "Inky first, escalating to a paid model")
     )
   :columns (("done" "done"))
   :cells (
     ("width-best-of-n" "done" "t-width-best-of-n")
     ("width-writer-reviewer" "done" "t-width-writer-reviewer")
     ("width-planner-critic" "done" "t-width-planner-critic")
     ("width-verification-lane" "done" "t-width-verification-lane")
     ("width-parallel-reading" "done" "t-width-parallel-reading")
     ("width-voting" "done" "t-width-voting")
     ("width-explore-prune" "done" "t-width-explore-prune")
     ("width-inky-first" "done" "t-width-inky-first")
     ))
  (:id "width-measure" :type :roadmap :title "Width: the benchmark and the scorecard"
   :rows (
     ("width-benchmark" "The benchmark: a repeated schema port to a new language, no cross-talk between runs; contenders DeepSeek, inky variants and strategies")
     ("width-living-bench" "A living sprint-bench: every card that lands with tests is harvested as a candidate bench card, with its family and split fixed at harvest")
     ("width-descriptive-prompt" "Trial a descriptive sprint prompt for one frontier seat: describe the state and let the AI choose how to work, against the prescriptive NUDGE and deal workflow")
     ("width-prompt-by-tier" "The prescriptive workflow text goes to cheaper child models only, chosen by model tier")
     ("width-prompt-tokens" "Measure the sprint and bus prompt text each seat receives, in tokens")
     ("width-first-patch" "Try a short first patch on Flash cards and carry failed public checks into the repair turn")
     ("width-scorecard" "The scorecard: unique accepted cards merged per wall hour, the conformance curve, cost and the difficulty ceiling")
     )
   :columns (("done" "done"))
   :cells (
     ("width-benchmark" "done" "t-width-benchmark")
     ("width-first-patch" "done" "t-width-first-patch")
     ("width-scorecard" "done" "t-width-scorecard")
     ("width-living-bench" "done" "t-width-living-bench")
     ("width-descriptive-prompt" "done" "t-width-descriptive-prompt")
     ("width-prompt-by-tier" "done" "t-width-prompt-by-tier")
     ("width-prompt-tokens" "done" "t-width-prompt-tokens")
     ))
  (:id "t-width-ready-queue" :type :task :title "A ready queue of independent cards" :state :todo
   :note "Stella's six, 1. Why: lanes sit idle when the next card depends on one in flight. Measure: lane idle time with cards still unfinished, and unique accepted cards per wall hour on the benchmark, before and after.")
  (:id "t-width-handoff-at-waits" :type :task :title "Hand-off at real waits (CI), freeing lanes" :state :todo
   :note "Stella's six, 2. Why: a card waiting minutes on CI holds a lane that could be working. Needs the lane-ready and stage events from Nexus (nexus roadmap, Meta-harness 5). Measure: share of lane time spent waiting on CI, and accepted cards per wall hour, before and after.")
  (:id "t-width-reserve-to-finish" :type :task :title "Reserve capacity to finish" :state :todo
   :note "Stella's six, 3. Why: wide starts can starve the cards closest to landing, so nothing lands. Measure: time from a card's last green to its merge, and cards abandoned unfinished at the end of a run.")
  (:id "t-width-flash-pro-budgets" :type :task :title "Separate flash and pro budgets, with bounded pro diagnosis of stalled flash cards" :state :todo
   :note "Stella's six, 4 and 5. Why: one shared budget lets pro work crowd out cheap flash width, and a stalled flash card burns its lane for nothing. A pro lane diagnoses a stalled flash card within a fixed bound (tokens and minutes) and hands it back. Measure: flash and pro cards merged per hour scored separately, pro spend per rescued flash card.")
  (:id "t-width-tuning" :type :task :title "Width tuning against the whole machine (with inky counters)" :state :todo
   :note "Stella's six, 6. Why: the right number of lanes depends on the whole M5 Max (GPU, memory, CI, the harnesses), not on inky alone. Use inky's counters (prefill and decode share, memory per lane, queueing) to find the knee. Measure: the scorecard at each width, the chosen width at its peak.")
  (:id "t-width-best-of-n" :type :task :title "Best-of-N judged by tests" :state :todo
   :note "Why: N cheap attempts with tests as the judge can beat one expensive attempt. Where the tests are thin a judge lane picks. Measure: accepted cards per wall hour and the difficulty ceiling against a single attempt, at equal cost.")
  (:id "t-width-writer-reviewer" :type :task :title "Writer plus reviewer lanes" :state :todo
   :note "Why: a reviewer lane catches what the writer misses before CI and the coordinator do. Measure: reverts and bounced cards per merged card, and accepted cards per hour, against a writer alone.")
  (:id "t-width-planner-critic" :type :task :title "Planner plus critic" :state :todo
   :note "Why: a bad plan wastes a whole card; a critic is cheap next to that. Measure: cards merged on the first plan, and the difficulty ceiling, against planning alone.")
  (:id "t-width-verification-lane" :type :task :title "Verification lane" :state :todo
   :note "Why: a lane that only runs and checks (tests, conformance) frees the writer and finds false greens. Measure: cards reverted after merge, and the conformance curve's slope.")
  (:id "t-width-parallel-reading" :type :task :title "Parallel reading lanes feeding a lead" :state :todo
   :note "Why: reading a large codebase is the slow part of a card, and it splits; readers summarize for one lead that writes. Measure: wall time to the first useful commit, and accepted cards per hour.")
  (:id "t-width-voting" :type :task :title "Voting on decisions" :state :todo
   :note "Why: a choice several lanes agree on is more often right than one lane's. Measure: decisions later reverted, and cost per decision, against a single lane.")
  (:id "t-width-explore-prune" :type :task :title "Exploration with pruning" :state :todo
   :note "Why: on hard cards several approaches in parallel, with the losers cut early, reach answers a single line misses. Measure: the difficulty ceiling, and cost per accepted card, against no exploration.")
  (:id "t-width-inky-first" :type :task :title "Inky-first escalation to a paid model" :state :todo
   :note "Why: local lanes are nearly free; a paid model only where inky fails keeps cost down without lowering the ceiling. Measure: cost per accepted card and the share escalated, with the difficulty ceiling held.")
  (:id "t-width-benchmark" :type :task :title "The benchmark: a repeated schema port to a new language" :state :todo
   :note "Why: one fixed, repeatable task makes contenders comparable: the schema ported to a language it is not yet in, run again from scratch with no cross-talk between runs (no shared memory, branches or notes). Contenders: DeepSeek, inky variants (modes, widths) and the strategies above. It is also the parity proof for running inside Nexus (Runs inside Nexus, below).")
  (:id "t-width-living-bench" :type :task :title "A living sprint-bench, harvested as we work" :state :todo
   :note "Glenn, 2026-12-03: \"Moving forward we should maintain our own sprint bench and update it as we work.\" Why: sprint-bench is what makes every speed, inference and training claim measurable, and it should grow from our real work, not in occasional mining drives. Design: when a card lands with tests, the coordinator records a harvest candidate (repo, base, head, brief, DONE-WHEN, reader findings and the fixes they led to); its family (the fix, its ports, backports and translations) and its split (train only for allowlisted public repos, otherwise dev or sealed eval) are fixed at harvest and never moved; the standalone treatment (pin, scrub hints and names, red at base and green at fix without the fix's own tests, an independent referee) runs as background work on the fleet; qualified cards join the corpus with a manifest. Excluded repos are never harvested. Measure: harvested, qualified and rejected counts per week, and the corpus size by tier and split.")
  (:id "t-width-descriptive-prompt" :type :task :title "Trial a descriptive sprint prompt for one frontier seat" :state :todo
   :note "Paper arXiv 2612.02442 (2026-12-01): presets are a crutch for weaker models (about 6 points lost when removed) and a cage for frontier ones (Claude family, +13.7 difference-in-differences); restoring Codex's prompt cut its score 3.8 points and raised cost 68 percent. Describe the state (cards, who holds what, deadlines, budget) and let the AI choose how to work. Measure: cost and cards landed per wall hour against the current NUDGE and deal workflow, on the same cards.")
  (:id "t-width-prompt-by-tier" :type :task :title "Prescriptive workflow text for cheaper child models only, chosen by model tier" :state :todo
   :note "Paper arXiv 2612.02442 (2026-12-01): the same prompt helps a weaker model and hobbles a stronger one. Depends on the descriptive-prompt trial. Measure: cards landed per tier with each prompt.")
  (:id "t-width-prompt-tokens" :type :task :title "Measure the sprint and bus prompt text each seat receives, in tokens" :state :todo
   :note "Paper arXiv 2612.02442 (2026-12-01): a fixed prefix of 0.35K tokens (Freehand) beat 8.5K (Claude Code) and 15.1K (Codex) at lower cost. Count the sprint and bus text each seat gets, per seat and per tier. Measure: tokens per seat, before and after any trim.")
  (:id "t-width-first-patch" :type :task :title "Short first patch and repair from public diagnostics" :state :todo
   :note "Give the worker the brief and permitted source, ask for an immediate candidate, then run the public checks. On failure, pass the candidate and diagnostics to the usual repair loop. The independent referee grades the final submission and its private checks stay hidden throughout. Alternate with the current workflow on the same Flash cards, engine, effort and hardware. Count each solved card once over the full elapsed time, including failed attempts, checks and repairs. Record solve count, first-patch passes and repair cost.")
  (:id "t-width-scorecard" :type :task :title "The scorecard" :state :todo
   :note "The measure for every width row. Unique accepted cards merged per wall hour: each card counted once, flash and pro scored separately, runs alternated on the same M5 Max, reverts tracked and subtracted. Beside it: the conformance curve (share of the conformance suite passing over wall time), cost (tokens and money), and the difficulty ceiling (the hardest card a contender lands).")
  ; The end state (Glenn, 2026-11-29): nova-sprint runs inside Nexus, then is frozen and archived.
  (:id "inside-nexus" :type :roadmap :title "End state: nova-sprint runs inside Nexus"
   :rows (
     ("nexus-workers-as-sessions" "1. Sprint workers become Nexus sessions: the meta-harness gives stop, status, delivery and health ([nexus Meta-harness 4](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness))")
     ("nexus-coordinator-subsystem" "2. The coordinator (`nova-sprint run` and sprint-landwatch, already nexus-server service-children) becomes a Nexus server subsystem ([nexus Meta-harness 6](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness))")
     ("nexus-board-tab" "3. The sprint board stays a client tab (sprint_board) fed by server state ([nexus Meta-harness 7](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness))")
     ("nexus-store-state" "4. Card, lane and stage state live in the server's store under its formats rule ([nexus Meta-harness 8](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness))")
     ("nexus-sprint-verb" "5. The nova-sprint CLI becomes `nexus sprint ...` ([nexus Meta-harness 9](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness))")
     ("nexus-freeze-archive" "6. Once the schema benchmark runs entirely inside Nexus at parity, nova-sprint is frozen and archived: no further maintenance, a README pointing to Nexus, the repository read-only ([nexus Meta-harness 12](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness))")
     )
   :columns (("done" "done"))
   :cells (
     ("nexus-workers-as-sessions" "done" "t-nexus-workers-as-sessions")
     ("nexus-coordinator-subsystem" "done" "t-nexus-coordinator-subsystem")
     ("nexus-board-tab" "done" "t-nexus-board-tab")
     ("nexus-store-state" "done" "t-nexus-store-state")
     ("nexus-sprint-verb" "done" "t-nexus-sprint-verb")
     ("nexus-freeze-archive" "done" "t-nexus-freeze-archive")
     ))
  (:id "t-nexus-workers-as-sessions" :type :task :title "Sprint workers become Nexus sessions" :state :todo
   :note "Usable on its own. Glenn, 2026-11-29: \"I think we should also port nova sprint so it runs inside nexus.\" Tracked in Nexus as t-mh-sprint-workers. Measure: the scorecard no lower than with standalone workers.")
  (:id "t-nexus-coordinator-subsystem" :type :task :title "The coordinator becomes a Nexus server subsystem" :state :todo
   :note "Usable on its own. Tracked in Nexus as t-mh-sprint-coordinator. Measure: no separate sprint process; a server restart or takeover keeps every card's state.")
  (:id "t-nexus-board-tab" :type :task :title "The sprint board as a client tab fed by server state" :state :todo
   :note "Usable on its own. Tracked in Nexus as t-mh-sprint-board.")
  (:id "t-nexus-store-state" :type :task :title "Card, lane and stage state in the Nexus server's store" :state :todo
   :note "Usable on its own. Tracked in Nexus as t-mh-sprint-store. Replaces the sprint's own database.")
  (:id "t-nexus-sprint-verb" :type :task :title "The nova-sprint CLI becomes nexus sprint" :state :todo
   :note "Usable on its own. Tracked in Nexus as t-mh-sprint-verb.")
  (:id "t-nexus-freeze-archive" :type :task :title "nova-sprint frozen and archived once parity is proven inside Nexus" :state :todo
   :note "Glenn, 2026-11-29: \"I don't want to maintain nova-sprint or nova-tools after we complete the merge into nexus. I think nexus is the only way I want to work now.\" Parity: the width benchmark run entirely inside Nexus scores no worse than standalone. Then no further maintenance, the README points to Nexus, the repository read-only. Archiving is Glenn's org-level action, his step. Tracked in Nexus as t-mh-freeze-nova.")))
