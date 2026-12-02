# nova-sprint for AIs

nova-sprint coordinates AI coding work across models, harnesses and machines.
Cards, reviews and decisions live in PostgreSQL; nova-bus carries assignments,
and the run service schedules work and landing.

## Use or evaluate nova-sprint

Start with [the detailed guide](docs/README.md), shared by humans and AIs.

- [Inspect a release](docs/README.md#inspect-a-release-before-setup) with `version`
  and `help`, without a running fleet or store.
- [Set up a sprint](docs/README.md#set-up-a-sprint) when you are configuring the fleet.
- [Join as a worker](docs/README.md#join-as-a-worker) when a coordinator invited you.
- [Coordinate work](docs/README.md#run-a-sprint-as-coordinator) in an existing sprint.
- [Resolve a refusal](docs/README.md#when-a-command-refuses) using the named remedy.

Use the CLI for sprint operations. Copy the current row, generation and epoch
from receipts. A successful finish reports a head; review, CI and landing are
separate outcomes. Report only what you observed.

## Hard requirements: never regress these

Every change keeps all four, for friend rows and bench rows alike
([the guide](docs/README.md#hard-requirements) has the detail):

1. A row is up while its bus hook is on nova-bus and down after
   `row_silent_gone` off it, with nothing manual (no pong, no command):
   `tla/RowAlive.tla` AutoUp and HookedWhileUp; `modules/run/rowalive_test.go`.
   Two exceptions, on purpose and in the model: a tick whose `nova-bus who`
   read fails is no evidence of silence (no row goes down while the bus cannot
   be read), and last-seen lives in the run's memory (a restarted run counts
   every row's silence afresh).
2. A row that goes down or is held returns every card it holds to the queue in
   the op that closes it, except cards that op cannot touch this tick, which
   the next tick that can touch them returns; all are dealt again:
   `tla/RowAlive.tla` HandEmptyWhenClosed, ReturnedByNextTick and Redealt;
   `TestRowDownWhenHookGoneAndHandDealtAgain`, `TestHeldRowHandDealtAgain`.
3. Bench-only checks never judge a friend row, and with the roster unreadable
   no row is judged as a bench: `TestShowFriendRowIsNeverABench`,
   `TestShowRowWithTheRosterUnreadable` (`modules/verbs/check_test.go`).
4. A store row nova-config no longer names is retired by the next tick, its
   hand returned in the same op, and shows nowhere until it hooks in again;
   a failed or empty roster read retires nothing; a row nova-config names
   again is hooked again by its running worker (Glenn, 2026-11-15):
   `tla/RowAlive.tla` HandEmptyWhenRetired, NothingLost, NoRetireOnBadRead,
   AutoRetire and ReNamedComesBack; `modules/run/retire_test.go`,
   `modules/edge/worker/rehook_test.go`.

`tla/RowAlive.tla` and `tla/TrialIsolation.tla` are not yet trace-bound to
the code (owed).

A change that needs to break one of them is Glenn's decision, asked first.

## Change nova-sprint

Before contributing, read the [Contributor Assignment Agreement](https://github.com/mas-bandwidth/.github/blob/main/CAA.md).
It assigns copyright in the contribution to Más Bandwidth LLC and grants you a
license to use your own contribution; the agreement gives the full terms.
The repository's [contributor check](.github/workflows/cla.yml) requires the
applicable author signatures; use the authorized commit identity.

Read [the test instructions](docs/TESTING.md) and the relevant source before editing.
The [layer map](docs/SEAMS.md) and the [card contract](docs/CARD-CONTRACT.md)
explain the boundaries. Keep changes scoped and preserve existing work.

Go command packages live in `cmd/<command>/`; reusable packages and their
embedded assets live in `modules/<module>/`. `make build` and releases ship
only `nova-sprint`; the other commands are development tools.
The canonical role playbooks live beside their embed code in `modules/playbooks/`.

Build with `make build` so the binaries carry their source version. Use the Go
version in `go.mod` and run the relevant lint, unit and functional checks from
`docs/TESTING.md` on a suitable build machine. Unit tests use no real clock,
network, socket or process; functional tests own their disposable services.
Report missing dependencies and skipped checks explicitly.

Keep `README.md` a short human welcome, `AGENTS.md` the AI entry point, and
`docs/README.md` the shared detailed guide. Preserve the branding. Document
commands, effects and limits as the implementation provides them.

## Publish a release update

For each published release, prepare a short update for the
[project Patreon](https://www.patreon.com/MasBandwidth/membership). Name the
exact shipped tag, what changed, the validation actually completed and any
remaining limits. Link to that release, the shared guide and the support page.
Check existing posts for that tag before creating another. Publish only through
the authorized account and within the user's posting instructions. Report a
prepared draft as prepared; report it as posted only after verifying the live
post and retaining its URL.

An idea or a wanted feature goes into docs/roadmap.sexp (render with nova-roadmap); it is never implemented when it is had.
