# nova-sprint roadmap

Ideas and future work for nova-sprint. Nothing here is scheduled; the owner decides when scope widens. Entries are data; the tables are rendered by nova-roadmap.

<!-- nova-work:future:start -->

| feature | done |
|---|:---:|
| add refuses a DONE-WHEN that runs functional tests, which cannot run inside the wall | ❌ |
| The dealer never deals to a row whose advertised binary is older than the run's version | ❌ |
| A missing toolchain inside the wall is a refusal at admission or a fault, never a bounce | ❌ |
| Exclude a stream from a row (needs a schema change) | ❌ |
| Runner registrations stored as nova-config records | ❌ |
| Steps.tla gains the holds/limits/silence/Gone step (the model gap under #702's bug) | ❌ |
| The nine validated policy limits read by the steps instead of Engine.* constants | ❌ |
| policy diff vA vB: a line diff of two policy versions (deleted 2026-11-08; policy show each and diff them) | ❌ |
| cost reconcile: provider balance falls set beside the priced API records, a cost-gap judgement hourly (deleted 2026-11-08 with modules/cost; the sprint.balances table stays) | ❌ |
| Delete the land-rate and flap alarms, the flaps column and SetRowFlaps (decision 6, not done: engine code under PR #714) | ❌ |
| Engine dead code (dropped from the 2026-11-08 pass): card/values.go mirror of store/check.go; replay.go write-applier; WaiveRed and the red column; the Edit event; Rescore and score; Released, single AskRead, SetCardAfter, ImportedReason; the deadcode list (verbs, edge, policy, card, steps, store, worker, dash, run); schema column drops | ❌ |
| The faults limit, its hold and the Steps limits witness (wip: model the limits step) | ❌ |
| up simplified: no two-phase handoff, no provider key step, no saved choices or --run-on, no --version adoption, no setup-time backup verify (S6 S3 S10 S14 S21) | ❌ |
| A stop holds a landing or promotion already in flight: it merges nothing until start (PR #741, parked) | ❌ |
| add adopts a card's existing branch as its head, so a continuing card starts from it (PR #726, parked) | ❌ |
| Steps.tla gains the rest after faults: a resting row is offered to policy but not dealt to (the model gap under #740) | ❌ |
| next --json answers small: the finished cards of the epoch listed in brief, or only the last few (82-214 KB on nine benches on 2026-11-09, past the worker's old 64 KiB cap; the worker now reads 16 MiB and names a truncated answer, so the fix here is the size, not the parse) | ❌ |
| Functional flakes fixed: TestFunctionalClearWhileWorkersBeat (clear's seq fence refused: store at seq N+1, expected N, a beat landing between read and clear), TestFunctionalEvaluatorMemoryCap (failed once on main), a postgres start failure in a functional run; and the trace job near the 2-minute runner limit (55-130 s, cancelled on 7 of the 2026-11-09 landing runs) | ❌ |
| A model of the coordinator's seat: one coordinator; hook, unhook and up --take-over, the take-over moving the seat whether the old coordinator is on the bus or gone, with a reversed witness (two coordinators at once); no module covers it (Setup.tla has the walk's steps, Store.tla the PutRow write) | ❌ |
| A row that misses N takes in a row is unhooked by the sprint (its hand returned) with a DOWN line to the coordinator; a take or a re-hook resets the count (new mechanism: needs the owner's agreement) | ❌ |
| NO-PROGRESS: a row whose taken cards show no progress within the bound gets one line to the coordinator naming the row, the cards and the minutes since its last progress; last progress shown in show <row> and on the dashboard; detect and tell only (new mechanism: needs the owner's agreement) | ❌ |
| TAKEN OVER survives a failed send and a restart: a durable pending-notice marker for the coordinator a take-over unhooked (LAYER-6-RUN, Taking the seat: a restart before it is sent does not send it) | ❌ |
| Every coordinator verb checks at commit that the caller still holds the seat: judge, land, hold, drop, policy, add, clear and unhook <row> check it only on the read, so after a take-over the old coordinator's op in flight commits; stream add, stop, start and identity are fenced (UnchangedSince Hooks) | ❌ |
| A card that repairs a red base lands on its own gates: when main is red, a card whose stream exists to make it green is gated on its own DONE-WHENs and its CI checks that were green at the base or that it names, never refused because the base is red | ❌ |
| A bench run's verdict comes from the pushed head and the DONE-WHENs the worker runs, as in v1, never from a result.json the model must write; bench ok% near 100% on a real board is the release bar | ❌ |
| A tick op the store's check refuses as invalid ends only itself: the tick's later ops still apply, as after a refusal, and the run still says so | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:future:end -->

## Resources

<!-- nova-work:resources:start -->

| feature | done |
|---|:---:|
| The user defines resources across the fleet: CPUs, memory, GPUs, or anything else | ❌ |
| A card acquires the resources it needs to do its work, and releases them when it is done | ❌ |
| Cards and GitHub runners carry resource tags that say what resources they need to run | ❌ |
| A resource can have a number, and a card or a runner says how much of it it needs to run: RAM in GB, a GPU amount, or cores in a unit that allows for cores of different power | ❌ |
| Some resources are just things, which a machine has or does not have; others, like CPU and memory, are amounts that can be split up and shared | ❌ |
| The v3.0.0 resources specification (docs/SPEC-V3.md) reviewed and settled: tags and whole-number resources replace a bench's width, cards hold resources through nova-reserve, CI jobs win (draft in closed PR #834, branch idea/cards-require-resources) | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:resources:end -->

## Card contract

A brief is written by a program and checked by one before it is dealt: `nova-sprint card` (docs/CARD-KIT.md), and next, add calling it in process.

<!-- nova-work:card-contract:start -->

| feature | done |
|---|:---:|
| nova-sprint card render, lint and verify: a brief rendered from a card spec with every fact pulled from BASE (PATHS by glob, declarations and § sections quoted verbatim with file:line, cited files by sha256), linted, and verified red at BASE (docs/CARD-KIT.md) | ✅ |
| add refuses a brief that cites a repository path or a § heading absent at its stream's base: card lint run in process as the card contract | ❌ |
| add refuses a brief whose identifiers shown as code are neither at its base nor declared by the brief (class A and C of docs/CARD-KIT.md) | ❌ |
| A card is proved red at base inside PATHS before it is dealt: the gate at base fails, the red names a PATHS file or a stub, and no error line points at a shared file, another slot's file or the environment (card verify through a bench's nova-reserve and wall) | ❌ |
| The board shows the brief-defect rate by class (A to J of docs/CARD-KIT.md) per stream: each brief-defect hold carries its class, and the rate is holds per card dealt | ❌ |
| brief-defect holds are counted per card dealt and shown in show <card>, stats and the board (a card that comes back brief-defect twice is named to the coordinator) | ❌ |
| complete | 16% |

[Source data](roadmap.sexp)

<!-- nova-work:card-contract:end -->

## Width

More accepted cards per wall hour from the same machine: throughput across cards (Stella's six) and intelligence on one card, scored on one benchmark. Each row's note in [roadmap.sexp](roadmap.sexp) gives the why and the measure.

### Throughput across cards

<!-- nova-work:width-throughput:start -->

| feature | done |
|---|:---:|
| A ready queue of independent cards, so a free lane always has a card to take | ❌ |
| Hand-off at real waits (CI): a card waiting on CI gives up its lane, and takes one again when the result comes | ❌ |
| Capacity reserved to finish: cards near landing are never starved by new starts | ❌ |
| Separate flash and pro budgets, with a bounded pro diagnosis of a stalled flash card | ❌ |
| Width tuned against the whole machine, with inky's counters | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:width-throughput:end -->

### Intelligence on one card

<!-- nova-work:width-intelligence:start -->

| feature | done |
|---|:---:|
| Best-of-N judged by tests, with a judge lane where the tests are thin | ❌ |
| Writer plus reviewer lanes | ❌ |
| Planner plus critic | ❌ |
| A verification lane | ❌ |
| Parallel reading lanes feeding a lead | ❌ |
| Voting on decisions | ❌ |
| Exploration with pruning | ❌ |
| Inky first, escalating to a paid model | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:width-intelligence:end -->

### The benchmark and the scorecard

<!-- nova-work:width-measure:start -->

| feature | done |
|---|:---:|
| The benchmark: a repeated schema port to a new language, no cross-talk between runs; contenders DeepSeek, inky variants and strategies | ❌ |
| The scorecard: unique accepted cards merged per wall hour, the conformance curve, cost and the difficulty ceiling | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:width-measure:end -->

## End state: runs inside Nexus

nova-sprint's end state is to run inside [Nexus](https://github.com/robotgamedevelopers/nexus), in steps each usable on its own, tracked in Nexus's [meta-harness track](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness). Once parity is proven there, nova-sprint is frozen and archived.

<!-- nova-work:inside-nexus:start -->

| feature | done |
|---|:---:|
| 1. Sprint workers become Nexus sessions: the meta-harness gives stop, status, delivery and health ([nexus Meta-harness 4](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 2. The coordinator (`nova-sprint run` and sprint-landwatch, already nexus-server service-children) becomes a Nexus server subsystem ([nexus Meta-harness 6](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 3. The sprint board stays a client tab (sprint_board) fed by server state ([nexus Meta-harness 7](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 4. Card, lane and stage state live in the server's store under its formats rule ([nexus Meta-harness 8](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 5. The nova-sprint CLI becomes `nexus sprint ...` ([nexus Meta-harness 9](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 6. Once the schema benchmark runs entirely inside Nexus at parity, nova-sprint is frozen and archived: no further maintenance, a README pointing to Nexus, the repository read-only ([nexus Meta-harness 12](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:inside-nexus:end -->
