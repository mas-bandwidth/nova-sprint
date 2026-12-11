#!/usr/bin/env bash
# Run the walks on the fixed seed set and write their traces under
# tla/traces/ (tla/README.md, "Trace validation"):
#   bash tla/make-traces.sh          write the traces
#   bash tla/make-traces.sh check    write them, then check every trace under
#                                    tla/traces/ with check-trace.sh, all in
#                                    parallel; exit 1 if any is not as expected
#   bash tla/make-traces.sh check <group>   the same for one group only:
#                                    store, card, policy, edge, hook, verbs, base-red, answered-quiet, steps,
#                                    or one part of steps: steps-pre, steps-deal,
#                                    steps-land, steps-burst, steps-fixtures
#
# The walks and their seeds (the seeds are in the tests):
#   store-fake-<seed>   modules/store/trace_test.go TestTraceWalk, the Fake, with transport faults
#   store-pg-<seed>     TestFunctionalTraceWalk, PostgreSQL (needs initdb; skipped,
#                       and said so, when it is missing, unless NOVA_TRACE_PG=1,
#                       which makes a missing initdb a failure)
#   card-walk-<seed>    modules/card/trace_test.go TestTraceColdWalk, the card walk on the Fake
#   card-repeat         TestTraceRepeatHeld: two fails with the same first line, held, unheld,
#                       failed again (a committed fixture, rewritten here; must match whole)
#   policy-walk-<seed>  modules/policy/trace_test.go TestTraceWalk, the policy walk on the Fake
#   verbfence-walk-<seed>  modules/verbs/fence_trace_test.go TestVerbFenceTraceWalk, replace on the
#                       Fake with other writers between its reads and its commits (VerbFence.tla)
#   steps-walk-<scenario>-<seed>  modules/steps/trace_test.go TestTraceFixtures, the steps walk of a
#                       Steps.tla scenario on the Fake; steps-ok-*, steps-bad-* are the
#                       model's own fixtures (make-steps-traces.py), checked too
#   hook-walk-<seed>    modules/verbs/hook_trace_test.go TestHookTraceWalk, the verbs' hook walk on the Fake
#   streammove-walk-<seed>  modules/verbs/streammove_trace_test.go TestStreamMoveTraceWalk, stream set
#                       --repo on the Fake and the fake origin, with the sprint's work around it (group verbs)
#   workerforge-walk-<seed>  modules/verbs/workerforge_trace_test.go TestWorkerForgeTraceWalk, the run's
#                       deal, the worker's passes, beats and restarts and stream set --forge on the Fake;
#                       workerforge-breaker is its committed fixture (group verbs)
#   basered-walk-<n>    modules/run/basered_trace_test.go TestBaseRedTraceRefinementWalk, the run's
#                       Ticker and BaseWatch on the Fake and a fake forge (group base-red)
#   answeredquiet-walk-<n>  modules/run/answeredquiet_trace_test.go TestAnsweredQuietTraceRefinementWalk,
#                       the run's Ticker on the Fake with an admission cause (group answered-quiet)
#   mergenag-walk-<n>   modules/steps/nagtrace_test.go TestMergeNagTraceWalk, the merge-queue nag
#                       on a View the walk moves (group steps-fixtures); its breaker
#                       mergenag-breaker-per-card (a line per card) is a committed fixture
#   judgementid-walk-<kind>-<n>  modules/steps/episodes_trace_test.go TestJudgementIdTraceWalk, the
#                       steps' Tick on the Fake from stores of any episode numbers: one row's flap
#                       judgements (count) and one stream's admission judgements (episode), each
#                       with its own cfg (group steps-fixtures); its breaker judgementid-breaker
#                       (the tick an invalid op threw away) is a committed fixture

#   store-breaker, card-breaker, policy-breaker, hook-breaker, verbfence-breaker, basered-breaker,
#   answeredquiet-breaker, streammove-breaker   the divergence breakers (committed fixtures,
#                       rewritten here; each must be refused at its last record)
#   runner-walk-<seed>  modules/edge/worker/trace_test.go TestRunnerTraceRefinementWalk
#   runner-restart      TestRunnerTraceRefusesAResume: a crash while a harness runs; the
#                       start kills it, its unhook is refused three times and the worker
#                       ends; the next start is refused once, then gives the hand back
#   runner-breaker-refused  the same test: a refused unhook ignored, the hook in over the
#                       kept hand, refused at that record
#   runner-breaker      the same test: a restart that kept its hand to resume it, refused
#                       at its Restart record (all three written here, not committed)
#   runner-walk-gate-not-run-<cause>  TestRunnerTraceRefinementWalk: a done-when not run,
#                       at an unfinished prior head, a fault (GateNotRun); network: no
#                       network for it; checkout: the tree not reset to the head for it
#   runner-breaker-gate-fails-<cause>  the same walk with the old code's fail that bounces there,
#                       refused at that record (both written here, not committed)
#   forgejoland-walk-<seed>  modules/edge/git/forgejo_trace_test.go TestForgejoLandTraceWalk: two
#                       streams landing onto one Forgejo base through forgejo.Client.MergeOnto and
#                       forgejotest (a stored behind-count only a recheck updates; group edge); its
#                       breaker forgejoland-breaker (a lock forged past a base that moved under
#                       Forgejo's stale count) is a committed fixture, refused at its last record
#   landedge-breaker-<old behaviour>   modules/edge/git/trace_test.go
#                       TestLandEdgeTraceRefusesOldBehaviours: the old landing's judgements, its
#                       gate rebuilt in flight, its whole-group conflict (committed fixtures, refused at their last record)
# Run it on a bench host (hetzner2 for the TLC half), never on the working machine.
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(dirname "$HERE")"
OUT="$HERE/traces"
cd "$ROOT" || exit 1
# The second argument names one group; without it every group runs. CI runs
# one job per group, on its own runner. The steps traces are split five ways
# (one per Steps.tla walk scenario, and the model's own fixtures), since
# together they took 101-132 s on one runner; steps names all five.
NAMES="store card policy steps steps-pre steps-deal steps-land steps-burst steps-fixtures edge hook verbs base-red answered-quiet"
GROUP="${2:-all}"
case " all $NAMES " in *" $GROUP "*) ;; *) echo "make-traces: no group $GROUP ($NAMES)" >&2; exit 2 ;; esac
on() {
    [ "$GROUP" = all ] || [ "$GROUP" = "$1" ] ||
        { [ "$GROUP" = steps ] && [ "${1#steps-}" != "$1" ]; } ||
        { [ "$1" = steps ] && [ "${GROUP#steps-}" != "$GROUP" ]; }
}

find "$OUT" -mindepth 1 -maxdepth 1 -type d \( -name 'store-fake-*' -o -name 'store-pg-*' -o -name 'card-walk-*' -o -name 'policy-walk-*' -o -name 'steps-walk-*' -o -name 'landedge-walk-*' -o -name 'runner-walk-*' -o -name 'runner-breaker' -o -name 'runner-breaker-*' -o -name 'runner-restart' -o -name 'hook-walk-*' -o -name 'streammove-walk-*' -o -name 'workerforge-walk-*' -o -name 'forgejoland-walk-*' -o -name 'verbfence-walk-*' -o -name 'basered-walk-*' -o -name 'answeredquiet-walk-*' -o -name 'mergenag-walk-*' -o -name 'judgementid-walk-*' \) -exec rm -rf {} +
export NOVA_TRACE_DIR="$OUT"
# The walks write disjoint trace dirs, so they run in parallel; each one's
# exit code is kept and any failure fails the script after all have ended.
pids=()
if on store; then go test -count=1 -run 'TestTraceWalk$|TestTraceRefusesDivergence|TestTraceCursorZero' ./modules/store/ & pids+=($!); fi
if on card; then go test -count=1 -run 'TestTraceColdWalk$|TestTraceRefusesDivergence|TestTraceRepeatHeld' ./modules/card/ & pids+=($!); fi
if on policy; then go test -count=1 -run 'TestTraceWalk$|TestTraceRefusesDivergence' ./modules/policy/ & pids+=($!); fi
if on steps; then go test -count=1 -run 'TestTraceFixtures$' ./modules/steps/ & pids+=($!); fi
if on steps-fixtures; then go test -count=1 -run 'TestMergeNagTraceWalk$|TestJudgementIdTraceWalk$|TestJudgementIdTraceRefusesDivergence$' ./modules/steps/ & pids+=($!); fi
if on edge; then go test -count=1 -run 'TestLandEdgeTraceRefinementWalk$|TestLandEdgeTraceRefusesOldBehaviours$|TestForgejoLandTraceWalk$|TestForgejoLandTraceRefusesDivergence$' ./modules/edge/git & pids+=($!); fi
if on edge; then go test -count=1 -run 'TestRunnerTraceRefinementWalk$|TestRunnerTraceRefusesAResume$' ./modules/edge/worker & pids+=($!); fi
if on hook; then go test -count=1 -run 'TestHookTraceWalk$|TestHookTraceRefusesDivergence$' ./modules/verbs/ & pids+=($!); fi
if on verbs; then go test -count=1 -run 'TestVerbFenceTraceWalk$|TestStreamMoveTraceWalk$|TestStreamMoveTraceRefusesDivergence$|TestWorkerForgeTraceWalk$|TestWorkerForgeTraceRefusesDivergence$' ./modules/verbs/ & pids+=($!); fi
if on base-red; then go test -count=1 -run 'TestBaseRedTraceRefinementWalk$|TestBaseRedTraceRefusesDivergence' ./modules/run/ & pids+=($!); fi
if on answered-quiet; then go test -count=1 -run 'TestAnsweredQuietTraceRefinementWalk$|TestAnsweredQuietTraceRefusesDivergence' ./modules/run/ & pids+=($!); fi
if ! on store; then
    :
elif command -v initdb >/dev/null || ls /usr/lib/postgresql/*/bin/initdb >/dev/null 2>&1 || ls /opt/homebrew/opt/postgresql@18/bin/initdb >/dev/null 2>&1; then
    go test -count=1 -run 'TestFunctionalTraceWalk$' ./modules/store/ & pids+=($!)
elif [ "${NOVA_TRACE_PG:-0}" = 1 ]; then
    echo "make-traces: NOVA_TRACE_PG=1 and no initdb: the PostgreSQL walk cannot run" >&2
    exit 1
else
    echo "make-traces: no initdb, the PostgreSQL walk (store-pg-*) is not run"
fi
walks=0
for p in "${pids[@]}"; do wait "$p" || walks=1; done
[ "$walks" = 0 ] || { echo "make-traces: a walk failed (its go test output is above)" >&2; exit 1; }
ls "$OUT"
[ "${1:-}" = check ] || exit 0

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
for d in "$OUT"/*/; do
    name="$(basename "$d")"
    case "$name" in store-*) model=Store g=store ;; card-*) model=CardMachine g=card ;; policy-*) model=Policy g=policy ;; steps-walk-pre-*) model=Steps g=steps-pre ;; steps-walk-deal-*) model=Steps g=steps-deal ;;
        steps-walk-land-*|steps-walk-landbase-*) model=Steps g=steps-land ;; steps-walk-burst-*) model=Steps g=steps-burst ;; steps-*) model=Steps g=steps-fixtures ;;
        landedge-*) model=LandEdge g=edge ;; forgejoland-*) model=ForgejoLand g=edge ;; runner-*) model=Runner g=edge ;; hook-*) model=Hook g=hook ;; streammove-*) model=StreamMove g=verbs ;; workerforge-*) model=WorkerForge g=verbs ;; verbfence-*) model=VerbFence g=verbs ;; basered-*) model=BaseRed g=base-red ;; answeredquiet-*) model=AnsweredQuiet g=answered-quiet ;; mergenag-*) model=MergeNag g=steps-fixtures ;; judgementid-*) model=JudgementId g=steps-fixtures ;; *) continue ;; esac

    on "$g" || continue
    ( bash "$HERE/check-trace.sh" "$model" "$d" > "$WORK/$name.out" 2>&1; echo $? > "$WORK/$name.code" ) &
done
wait
status=0
for f in "$WORK"/*.code; do
    name="$(basename "$f" .code)"
    if [ "$(cat "$f")" = 0 ]; then
        echo "ok   $name: $(head -n 1 "$WORK/$name.out")"
    else
        status=1
        echo "FAIL $name:"
        cat "$WORK/$name.out"
    fi
done
exit $status
