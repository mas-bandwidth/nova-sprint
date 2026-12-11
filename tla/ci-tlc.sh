#!/usr/bin/env bash
# CI run of the store model (layer 1), the card machine (layer 2), the steps
# (layer 3), the policy model (layer 5) and layer 6 (run, setup, install):
# bash tla/ci-tlc.sh
#
# Runs TLC once per module, all in parallel, each in its own invocation:
#   Store.tla with Store.cfg and with StoreRecords.cfg (the two scenarios)
#                                      must pass            (TLC exit 0)
#   CardMachine.tla with CardMachine.cfg, CardDeps.cfg, CardPreempt.cfg, CardReads.cfg,
#   CardMerge.cfg, CardMergePre.cfg, CardMergeDeps.cfg, CardRepeat.cfg
#     (its eight scenarios)            must pass            (TLC exit 0)
#   Steps.tla with StepsPre.cfg, StepsPrePack1.cfg, StepsDeal.cfg, StepsLand.cfg,
#     StepsLandBase.cfg, StepsBurst.cfg (its scenarios, invariants and the liveness property)
#                                      must pass            (TLC exit 0)
#   Policy.tla with Policy.cfg         must pass            (TLC exit 0)
#   BaseRed.tla with BaseRed.cfg (the base-red judgement) must pass;
#     its witnesses BaseRedNoPush, BaseRedQuietSwallows and reach checks BaseRedNever{Opens,Replaced}
#     must be violated
#   AnsweredQuiet.tla with AnsweredQuiet.cfg (an answered watch judgement's
#     quiet) must pass; its witnesses AnsweredQuiet{Reopens,Swallows} and
#     reach check AnsweredQuietNeverReopens must be violated
#   JudgementId.tla with JudgementId.cfg and JudgementIdEpisode.cfg (a
#     judgement's id: the next episode, one write a judgement an op, one open
#     after a tick) must pass; its witnesses JudgementIdByCount{,Wedged,Episode,
#     Exists} and JudgementIdByHighest{,Unasked} and reach checks
#     JudgementIdNever{Reopens,Superseded,PastCount}, each a cfg on
#     JudgementId.tla, must be violated
#   RowAlive.tla with RowAlive.cfg (every row up on its hook, down off it,
#     its hand returned and dealt again, retired when nova-config stops naming
#     it and back when it names it again: docs/README.md "Hard
#     requirements" 1, 2, 4)
#                                      must pass            (TLC exit 0);
#     its witnesses RowAlive{ManualUp,NoGone,GoneKeeps,HoldKeeps,NoSweep,NoRedeal,
#     RetireEmpty,RetireKeeps,NoRetireFence,NoRehook} and reach checks
#     RowAliveNever{Down,Back,Owed,Retired}, each a cfg on RowAlive.tla,
#     must be violated
#   VerbFence.tla with VerbFence.cfg and VerbFenceCoarse.cfg (a verb on a store others write)
#                                      must pass            (TLC exit 0);
#     its witnesses VerbFence{OneTry,OneTryCoarse,NoOwn} and reach checks
#     VerbFenceNever{Retried,Dealt}, beside it, must be violated
#   Hook.tla with Hook.cfg (the sprint hook bound to the bus hook)
#                                      must pass            (TLC exit 0);
#     its witnesses Hook{AnySession,ReplaceUnhooks,ReplaceChangesRole,UnhookNamesRole} and reach checks
#     HookNever{Replaced,ActsAgain}, beside it, must be violated
#   WorkerForge.tla with WorkerForge.cfg (which rows may work a card, by its
#     stream's forge and the worker's GH_GATE_TOKEN: the deal, the take and
#     the worker's pass), its witnesses WorkerForge{NoTake,NoDeal,NoPass}
#     and reach checks WorkerForgeNever{TokenlessTakes,GitHubTaken,GivenBack,
#     Refused}, each a cfg on WorkerForge.tla, must be violated;
#     WorkerForgeOldStart (the code before: no tokenless worker starts)
#     must pass, NeverTokenlessTakes holding there
#   StreamMove.tla with StreamMove.cfg (stream set --repo: a stream moved to
#     another repository)              must pass            (TLC exit 0);
#     its witnesses StreamMove{NoPin,NoHeld,NoReach} and reach checks
#     StreamMoveNever{Moved,RefusedUnheld,RefusedPinned,RefusedUnreadable,RefusedUnreachable,Fenced},
#     each a cfg on StreamMove.tla, must be violated
#   ForgejoLand.tla with ForgejoLand.cfg, ForgejoLandThree.cfg (two and three
#     landers), ForgejoLandOutside.cfg (merges from outside this process),
#     ForgejoLandHand.cfg (a hand landing from its own process beside the run's) and
#     ForgejoLandLax.cfg (a landing that gates a pending head, Forgejo's
#     required checks still on: the forge holds the gate alone)
#                                      must pass            (TLC exit 0);
#     its witnesses ForgejoLand{NoLock,NoVerify,NoHead,LaxNoCheck,HandPlain} and reach checks
#     ForgejoLandNever{Merged,Moved,Behind,RefusedHead,RefusedChecks,Incident,TwoGated,AllMerged},
#     ForgejoLandHand{NeverIncident,NeverRefused,Outdated},
#     each a cfg on ForgejoLand.tla, must be violated
#   layer 6: Run.tla with Run.cfg, RunReports.cfg, RunInitiallyStopped.cfg,
#     RunStopStart.cfg, RunFailover.cfg; RunClear.tla with RunClear.cfg;
#     Setup.tla, SetupWalk.tla, SetupRun.tla, SetupChoices.tla (SetupChoices.cfg and
#     SetupChoicesTwoKeys.cfg), SetupChoicesWalk.tla, SetupHandoff.tla
#     (SetupHandoff.cfg and SetupHandoffCrash.cfg)
#                                        must pass            (TLC exit 0)
#     (the list is tla/*-runs.json's "pass" entries)
#   the generated witnesses/*.tla (gen-witnesses.sh) with their .cfg
#                                      must report a violation (TLC exit 12)
#   the generated witnesses/layer6/*.tla, and the Setup witnesses beside their
#     models (tla/*-runs.json's "invariant" and "temporal" entries)
#                                      must report a violation (exit 12 or 13)
#   reach/*.cfg                        must report a violation (TLC exit 12):
#     reach/Card*.cfg on CardMachine.tla, reach/Steps*.cfg on Steps.tla,
#     reach/Policy*.cfg on Policy.tla, reach/LandEdge*.cfg on LandEdge.tla,
#     every other one on Store.tla
# A witness's target is the first INVARIANT or PROPERTY line of its cfg; a
# PROPERTY target (a liveness witness) must end in TLC exit 13 with
# "Temporal property <target> was violated" and no invariant violated.
# The trace fixtures (traces/*) are checked by make-traces.sh, not here.
# Exits non-zero if a model fails, if any witness or reach run passes, or if any
# run ends any other way (a parse error, a crash, a timeout is not a violation).
# Run it on a bench host, never on the working machine.
#
# DRY_RUN=1 prints the commands and fetches and runs nothing.
# TLC_SHARD=i/n runs only every n-th run, starting at the i-th (1-based), so
# the nightly spreads the set over n jobs on the runners labelled tlc; unset
# is every run. TLC_CORES is this job's share of the host's cores (default:
# all of them): no run gets more -workers than that, and the live runs'
# workers together stay within it.
# TLA_CACHE is where the pinned tla2tools.jar is kept (default ~/.cache/nova-sprint).
set -u

VERSION=v1.8.0
# This repository's copy of the v1.8.0 jar (release tla-tools-1.8.0): upstream
# replaced its v1.8.0 asset with a different binary, so the pin is kept here.
URL="https://github.com/mas-bandwidth/nova-sprint/releases/download/tla-tools-1.8.0/tla2tools.jar"
# The jar's sha256 (the release asset's "digest" in the releases API).
SHA256=7a0a1e90628ebff2e3e8733375f8b684fa59504d2e02bddc4cb51a7679bb7e04

HERE="$(cd "$(dirname "$0")" && pwd)"
CACHE="${TLA_CACHE:-$HOME/.cache/nova-sprint}"
JAR="$CACHE/tla2tools-$VERSION.jar"
DRY="${DRY_RUN:-0}"

sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1
    else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

find_java() {
    if [ -x "$HOME/sdk/bin/java" ]; then echo "$HOME/sdk/bin/java"; return; fi
    command -v java || true
}

JAVA="$(find_java)"
if [ "$DRY" = 1 ]; then
    echo "dry run: would use jar $JAR (sha256 $SHA256) from $URL"
    echo "dry run: java = ${JAVA:-none found}"
else
    [ -n "$JAVA" ] || { echo "no java on this runner" >&2; exit 1; }
    mkdir -p "$CACHE" || exit 1
    if [ ! -f "$JAR" ] || [ "$(sha256_of "$JAR")" != "$SHA256" ]; then
        curl -fsSL -o "$JAR.part.$$" "$URL" || { echo "download of $URL failed" >&2; exit 1; }
        mv "$JAR.part.$$" "$JAR" || exit 1
    fi
    got="$(sha256_of "$JAR")"
    if [ "$got" != "$SHA256" ]; then
        echo "tla2tools.jar sha256 is $got, want $SHA256" >&2
        rm -f "$JAR"
        exit 1
    fi
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# The reversed witnesses, the reach checks and the passing runs' configs the
# generators write are not committed: every run is made in a copy of this
# directory (gen-witnesses.sh), where the make-*witnesses.py generators ran.
GEN="$WORK/gen"
bash "$HERE/gen-witnesses.sh" "$GEN" || { echo "gen-witnesses.sh failed" >&2; exit 1; }

# At most TLC_JOBS runs at once (default: the machine's cores), each JVM capped at
# TLC_HEAP (default 2g; the main scenarios get twice that). Unbounded, the 200+
# runs each took TLC's default quarter of RAM and the kernel killed them
# (amd-3, 30 GB, 2026-11-07: "Out of memory: Killed process (java)").
cores() {
    if command -v nproc >/dev/null 2>&1; then nproc
    else sysctl -n hw.ncpu 2>/dev/null || echo 4; fi
}
CORES="${TLC_CORES:-$(cores)}"
[ "$CORES" -ge 1 ] 2>/dev/null || { echo "TLC_CORES is \"$CORES\", want a positive count" >&2; exit 1; }
JOBS="${TLC_JOBS:-$CORES}"
HEAP="${TLC_HEAP:-2g}"
SHARD="${TLC_SHARD:-1/1}"
SHARD_I="${SHARD%/*}"; SHARD_N="${SHARD#*/}"
[ "$SHARD_N" -ge 1 ] 2>/dev/null && [ "$SHARD_I" -ge 1 ] 2>/dev/null && [ "$SHARD_I" -le "$SHARD_N" ] ||
    { echo "TLC_SHARD is \"$SHARD\", want i/n with 1 <= i <= n" >&2; exit 1; }
SEQ=0
mkdir -p "$WORK/live" || exit 1
# busy: the workers of the live runs (each live run leaves $WORK/live/NAME
# holding its count, removed when it ends).
busy() {
    cat "$WORK"/live/* 2>/dev/null | awk '{n += $1} END {print n + 0}'
}
# slot W: wait until fewer than JOBS runs are live and W more workers fit in
# CORES (bash 4.3+: wait -n).
slot() {
    while [ "$(jobs -rp | wc -l | tr -d ' ')" -ge "$JOBS" ] || [ $(( $(busy) + $1 )) -gt "$CORES" ]; do
        wait -n 2>/dev/null || sleep 1
    done
}

# run NAME EXPECT DIR CONFIG MODULE WORKERS: one TLC invocation.
# EXPECT is pass or violate. Writes $WORK/NAME.log and $WORK/NAME.result.
run() {
    name="$1"; expect="$2"; dir="$3"; cfg="$4"; mod="$5"; workers="$6"
    SEQ=$(( SEQ + 1 ))
    [ $(( (SEQ - 1) % SHARD_N + 1 )) -eq "$SHARD_I" ] || return 0
    [ "$workers" -le "$CORES" ] || workers="$CORES"
    echo "$name" >> "$WORK/expected"
    if [ "$DRY" = 1 ]; then
        echo "dry run: (cd $GEN/$dir && java -XX:+UseParallelGC -cp $JAR tlc2.TLC -workers $workers -metadir \$WORK/states/$name -config $cfg $mod)  expect $expect"
        return
    fi
    heap="$HEAP"; [ "$workers" -gt 1 ] && heap="$(( ${HEAP%g} * 2 ))g"
    slot "$workers"
    echo "$workers" > "$WORK/live/$name"
    (
        trap 'rm -f "$WORK/live/$name"' EXIT
        cd "$GEN/$dir" || exit 1
        # Own java.io.tmpdir per run: TLC unpacks the standard modules there,
        # and parallel runs sharing /tmp race on it (a parser NPE, exit 150).
        mkdir -p "$WORK/tmp/$name" || exit 1
        # -noGenerateSpecTE: no *_TTrace_*.tla trace modules beside the spec.
        "$JAVA" -XX:+UseParallelGC -Xmx"$heap" -Djava.io.tmpdir="$WORK/tmp/$name" -cp "$JAR" tlc2.TLC \
            -noGenerateSpecTE -workers "$workers" \
            -metadir "$WORK/states/$name" -config "$cfg" "$mod" > "$WORK/$name.log" 2>&1
        code=$?
        # The invariant a violate run must break is the first one in its cfg;
        # a violation of any other invariant is a FAIL (the fault is not the
        # one the witness names, or the model broke elsewhere first).
        tkind="$(grep -m 1 -E '^(INVARIANT|PROPERTY)' "$cfg" | awk '{print $1}')"
        target="$(grep -m 1 -E '^(INVARIANT|PROPERTY)' "$cfg" | awk '{print $2}')"
        if [ "$expect" = pass ] && [ "$code" -eq 0 ]; then
            echo "ok   $name: no error found" > "$WORK/$name.result"
        elif [ "$expect" = violate ] && [ "$tkind" = INVARIANT ] && [ "$code" -eq 12 ] \
            && grep -q "Invariant $target is violated" "$WORK/$name.log"; then
            echo "ok   $name: $target violated, as required" > "$WORK/$name.result"
        elif [ "$expect" = violate ] && [ "$tkind" = PROPERTY ] && [ "$code" -eq 13 ] \
            && grep -q "Temporal property $target was violated" "$WORK/$name.log" \
            && ! grep -q "Invariant .* is violated" "$WORK/$name.log"; then
            echo "ok   $name: $target violated, as required" > "$WORK/$name.result"
        else
            echo "FAIL $name: TLC exit $code, wanted $expect (log below)" > "$WORK/$name.result"
            echo 1 > "$WORK/$name.failed"
        fi
    ) &
}

run Store pass . Store.cfg Store.tla 4
run StoreRecords pass . StoreRecords.cfg Store.tla 4
run CardMachine pass . CardMachine.cfg CardMachine.tla 4
run CardDeps pass . CardDeps.cfg CardMachine.tla 4
run CardPreempt pass . CardPreempt.cfg CardMachine.tla 4
run CardReads pass . CardReads.cfg CardMachine.tla 4
run CardMerge pass . CardMerge.cfg CardMachine.tla 4
run CardMergePre pass . CardMergePre.cfg CardMachine.tla 4
run CardMergeDeps pass . CardMergeDeps.cfg CardMachine.tla 4
run CardRepeat pass . CardRepeat.cfg CardMachine.tla 4
run StepsPre pass . StepsPre.cfg Steps.tla 8
run StepsPrePack1 pass . StepsPrePack1.cfg Steps.tla 8
run StepsDeal pass . StepsDeal.cfg Steps.tla 8
run StepsLand pass . StepsLand.cfg Steps.tla 4
run StepsLandBase pass . StepsLandBase.cfg Steps.tla 4
run StepsBurst pass . StepsBurst.cfg Steps.tla 4
run Policy pass . Policy.cfg Policy.tla 4
run LandEdge pass . LandEdge.cfg LandEdge.tla 2
run LandEdgeLive pass . LandEdgeLive.cfg LandEdge.tla 2
run LandEdgeHeld pass . LandEdgeHeld.cfg LandEdge.tla 2
run LandEdgeSharedLive pass . LandEdgeSharedLive.cfg LandEdge.tla 2
run LandEdgeQueuedLive pass . LandEdgeQueuedLive.cfg LandEdge.tla 2
run Runner pass . Runner.cfg Runner.tla 2
run RowAlive pass . RowAlive.cfg RowAlive.tla 2
run VerbFence pass . VerbFence.cfg VerbFence.tla 2
run VerbFenceCoarse pass . VerbFenceCoarse.cfg VerbFence.tla 2
run BaseRed pass . BaseRed.cfg BaseRed.tla 2
run MergeNag pass . MergeNag.cfg MergeNag.tla 2
run MergeFlow pass . MergeFlow.cfg MergeFlow.tla 2
run AnsweredQuiet pass . AnsweredQuiet.cfg AnsweredQuiet.tla 2
run JudgementId pass . JudgementId.cfg JudgementId.tla 2
run JudgementIdEpisode pass . JudgementIdEpisode.cfg JudgementId.tla 2
run Hook pass . Hook.cfg Hook.tla 2
run StreamMove pass . StreamMove.cfg StreamMove.tla 2
run WorkerForge pass . WorkerForge.cfg WorkerForge.tla 2
run WorkerForgeOldStart pass . WorkerForgeOldStart.cfg WorkerForge.tla 2
run ForgejoLand pass . ForgejoLand.cfg ForgejoLand.tla 2
run ForgejoLandThree pass . ForgejoLandThree.cfg ForgejoLand.tla 4
run ForgejoLandOutside pass . ForgejoLandOutside.cfg ForgejoLand.tla 4
run ForgejoLandHand pass . ForgejoLandHand.cfg ForgejoLand.tla 4
run ForgejoLandLax pass . ForgejoLandLax.cfg ForgejoLand.tla 2

# Layer 6: the run (chooser, tick, pusher), its clear, setup and install.
run Run pass . Run.cfg Run.tla 2
run RunReports pass . RunReports.cfg Run.tla 2
run RunInitiallyStopped pass . RunInitiallyStopped.cfg Run.tla 2
run RunStopStart pass . RunStopStart.cfg Run.tla 2
run RunFailover pass . RunFailover.cfg Run.tla 4
run RunClear pass . RunClear.cfg RunClear.tla 2
run Setup pass . Setup.cfg Setup.tla 2
run SetupWalk pass . SetupWalk.cfg SetupWalk.tla 2
run SetupRun pass . SetupRun.cfg SetupRun.tla 2
run SetupChoices pass . SetupChoices.cfg SetupChoices.tla 2
run SetupChoicesTwoKeys pass . SetupChoicesTwoKeys.cfg SetupChoices.tla 2
run SetupChoicesWalk pass . SetupChoicesWalk.cfg SetupChoicesWalk.tla 2
run SetupHandoff pass . SetupHandoff.cfg SetupHandoff.tla 2
run SetupHandoffCrash pass . SetupHandoffCrash.cfg SetupHandoff.tla 2

for f in "$GEN"/witnesses/*.tla; do
    m="$(basename "$f" .tla)"
    run "witness-$m" violate witnesses "$m.cfg" "$m.tla" 1
done

# Layer 6's reversed witnesses, run from their own directory.
for f in "$GEN"/witnesses/layer6/*.tla; do
    m="$(basename "$f" .tla)"
    run "witness-l6-$m" violate witnesses/layer6 "$m.cfg" "$m.tla" 1
done

# The Setup witnesses live beside their models (tla/*-runs.json).
for m in SetupChoicesNoneNeedsKey SetupChoicesReprompt \
         SetupHandoffEarlyRecord SetupHandoffLostRecord SetupHandoffNoLease \
         SetupHandoffOldProbe SetupHandoffParentSecret SetupHandoffRefusedEffect \
         SetupHandoffReuseSkips SetupHandoffStaleRecord SetupHandoffWrongSeat \
         SetupHandoffWrongType \
         SetupRunFreshRunning \
         HookAnySession HookReplaceUnhooks HookReplaceChangesRole HookUnhookNamesRole \
         BaseRedNoPush BaseRedQuietSwallows AnsweredQuietReopens AnsweredQuietSwallows \
         MergeNagPerCard MergeNagOnce MergeNagNeverStops MergeNagOffBus MergeNagToNexus; do
    run "witness-$m" violate . "$m.cfg" "$m.tla" 1
done

# VerbFence's reversed witnesses (one try: the old rule, fenced on the gens
# and on every card; a retry without the own check) and reach checks (a
# refused op planned again commits; a dealt card is replaced to), each
# violated on VerbFence.tla.
for m in VerbFenceOneTry VerbFenceOneTryCoarse VerbFenceNoOwn VerbFenceNeverRetried VerbFenceNeverDealt; do
    run "witness-$m" violate . "$m.cfg" VerbFence.tla 1
done
# JudgementId's reversed witnesses (the next episode named by the count of
# judgements: an id that exists, the tick thrown away for ever; one past the
# highest with every lapse still reopening: one new id put twice, and a count
# never asked) and reach checks (a lapse reopens; an open episode is
# superseded; a count is asked past its own number), each a cfg on
# JudgementId.tla.
for m in ByCount ByCountWedged ByCountEpisode ByCountExists ByHighest ByHighestUnasked; do
    run "witness-JudgementId$m" violate . "JudgementId$m.cfg" JudgementId.tla 1
done
for m in NeverReopens NeverSuperseded NeverPastCount; do
    run "reach-JudgementId$m" violate . "JudgementId$m.cfg" JudgementId.tla 1
done
# BaseRed's reach checks (a judgement opens; a changed red set opens the next).
for m in NeverOpens NeverReplaced; do
    run "reach-BaseRed$m" violate . "BaseRed$m.cfg" BaseRed.tla 1
done
run reach-AnsweredQuietNeverReopens violate . AnsweredQuietNeverReopens.cfg AnsweredQuiet.tla 1
run reach-MergeNagNeverNags violate . MergeNagNeverNags.cfg MergeNag.tla 1
run reach-MergeNagNeverSkipsNexus violate . MergeNagNeverSkipsNexus.cfg MergeNag.tla 1
# MergeFlow's reversed witnesses: the uncapped group and the red group held
# starve (MergingDrains), no cancel queues the gate behind its cards (GateFirst).
for m in MergeFlowUncapped MergeFlowNoPeel MergeFlowNoCancel; do
    run "witness-$m" violate . "$m.cfg" MergeFlow.tla 1
done


# RowAlive's reversed witnesses (one per requirement it holds) and reach
# checks (a row goes down, comes back up by itself, and is retired), each a cfg on
# RowAlive.tla.
for m in ManualUp NoGone GoneKeeps HoldKeeps NoSweep NoRedeal RetireEmpty RetireKeeps NoRetireFence NoRehook; do
    run "witness-RowAlive$m" violate . "RowAlive$m.cfg" RowAlive.tla 1
done
for m in NeverDown NeverBack NeverOwed NeverRetired; do
    run "reach-RowAlive$m" violate . "RowAlive$m.cfg" RowAlive.tla 1
done

# Hook's reach checks (a stale hook is replaced with a hand held, and a name
# acts again on a later bus session).
for m in NeverReplaced NeverActsAgain; do
    run "reach-Hook$m" violate . "Hook$m.cfg" Hook.tla 1
done

# StreamMove's reversed witnesses (a move with work in flight, a move of an
# unheld stream raced by a read cut, a move without the heads) and reach
# checks (a move, each of its refusals, a fenced commit), each a cfg on
# StreamMove.tla.
for m in NoPin NoHeld NoReach NeverMoved NeverRefusedUnheld NeverRefusedPinned NeverRefusedUnreadable NeverRefusedUnreachable NeverFenced; do
    run "witness-StreamMove$m" violate . "StreamMove$m.cfg" StreamMove.tla 1
done

# WorkerForge's reversed witnesses (no take guard: a worker without the
# token takes a github card; no deal guard; no pass checks: a card it cannot
# work stays in its hand) and reach checks, each a cfg on WorkerForge.tla.
for m in NoTake NoDeal NoPass NeverTokenlessTakes NeverGitHubTaken NeverGivenBack NeverRefused; do
    run "witness-WorkerForge$m" violate . "WorkerForge$m.cfg" WorkerForge.tla 1
done

# ForgejoLand's reversed witnesses (no lock and no live read: Forgejo's
# stale stored count the only outdated check; no first-parent check; no
# head_commit_id; a lax landing with no required checks) and reach checks
# (each answer, an incident, two landings gated at once, every lander
# merged), each a cfg on ForgejoLand.tla.
for m in NoLock NoVerify NoHead LaxNoCheck HandPlain NeverMerged NeverMoved NeverBehind NeverRefusedHead NeverRefusedChecks NeverIncident NeverTwoGated NeverAllMerged HandNeverIncident HandNeverRefused HandOutdated; do
    run "witness-ForgejoLand$m" violate . "ForgejoLand$m.cfg" ForgejoLand.tla 1
done

# SetupRun's reach checks (the run up on a fresh store, a stop and a move,
# each before the walk is done): each must be violated on SetupRun.tla.
for m in NeverRunUpFreshMidWalk NeverStoppedMidWalk NeverMovedMidWalk; do
    run "reach-SetupRun$m" violate . "SetupRun$m.cfg" SetupRun.tla 1
done

for f in "$GEN"/reach/*.cfg; do
    m="$(basename "$f" .cfg)"
    case "$m" in
        Card*) mod=CardMachine.tla ;;   # the card machine's reach checks
        Steps*) mod=Steps.tla ;;        # the steps' reach checks
        Policy*) mod=Policy.tla ;;      # the policy model's
        LandEdge*) mod=LandEdge.tla ;;  # the landing model's
        Runner*) mod=Runner.tla ;;      # the runner model's (passes, stop, restart)
        *) mod=Store.tla ;;
    esac
    run "reach-$m" violate . "reach/$m.cfg" "$mod" 1
done

wait
[ "$DRY" = 1 ] && exit 0

status=0
# A run that ended before writing its result (a failed cd or mkdir) is a
# failure too, never a silent skip.
while read -r name; do
    if [ ! -f "$WORK/$name.result" ]; then
        echo "FAIL $name: no result written" > "$WORK/$name.result"
        echo 1 > "$WORK/$name.failed"
        touch "$WORK/$name.log"
    fi
done < "$WORK/expected"
for r in "$WORK"/*.result; do
    cat "$r"
    if [ -f "${r%.result}.failed" ]; then
        status=1
        echo "---- ${r%.result}.log (tail)"
        tail -n 40 "${r%.result}.log"
    fi
done
exit $status
