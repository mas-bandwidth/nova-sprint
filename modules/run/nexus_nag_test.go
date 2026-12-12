package run

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/bus"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// onBus is nova-bus who with row bench's hook shown as hook (keyed by
// seat, as bus.ParseWho keys it).
func onBus(hook string) map[string]bus.Presence {
	return map[string]bus.Presence{"bench": {Name: hook}}
}

// nexusNagTicks runs the loop's tick (who, tick, push) every second for
// ticks seconds and returns what was sent. Before tick n, bus(n, b) sets
// what the fake bus shows (b.who, b.whoFails). bench is dealt p1 and never
// takes it, so its NUDGE is due from testReadyNag after the deal.
func nexusNagTicks(t *testing.T, ticks int, bus func(n int, b *fakeBus)) []sent {
	t.Helper()
	f := started(t)
	must(t, f, "stream", store.PutStream{Name: "s", Repo: "https://example.invalid/r.git", Base: "main", Forge: "github"})
	must(t, f, "row", store.PutRow{Name: "bench", Session: "sess-1", Role: "worker"}, githubBeat("bench"))
	must(t, f, "up", store.SetRowState{Row: "bench", State: "up"})
	must(t, f, "card", store.PutCard{ID: "p1", Kind: "producer", Stream: "s", Tier: "pro", Brief: "do p1", Paths: []string{"a"}})
	ro, err := NewConfigRoster(&fakeConfigSnapshot{}, noFriends{}, 8)
	if err != nil {
		t.Fatal(err)
	}
	clock := &beats{now: t0, tick: make(chan time.Time)}
	b := &fakeBus{}
	var log strings.Builder
	ctx := context.Background()
	l, err := coldStart(ctx, Config{Store: f, Roster: ro, Bus: b, Policy: &answering{}, Git: stillGit{}, ReposDir: t.TempDir(), Clock: clock, Log: &log}, &healthy{})
	if err != nil {
		t.Fatal(err)
	}
	l.edges.heads = map[string]string{"s": strings.Repeat("a", 40)}
	for n := 1; n <= ticks; n++ {
		bus(n, b)
		clock.now = t0.Add(time.Duration(n) * time.Second)
		if err := l.tick(ctx, n); err != nil {
			t.Fatalf("tick %d: %v\n%s", n, err, log.String())
		}
	}
	if w := l.ticker.Snapshot().Cards["p1.w1"]; w.State != "working" || w.Holder != "bench" {
		t.Fatalf("p1 was not dealt to bench: %+v\n%s", w, log.String())
	}
	return b.sent
}

// kinds counts the sent messages to bench by the kinds of their lines
// (DEAL, NUDGE, MERGING, ...), one per line.
func kinds(t *testing.T, ss []sent) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, s := range ss {
		if s.to != "bench" {
			t.Fatalf("a message to %q: %+v", s.to, s)
		}
		for line := range strings.SplitSeq(s.body, "\n") {
			out[strings.Fields(line)[0]]++
		}
	}
	return out
}

// TestNexusRowGetsTheDealAndNoNags (Glenn 2026-11-30): over 3 x ready_nag
// one-second ticks of the run loop, a row whose hook nova-bus who shows as
// nexus/bench gets its DEAL once and no NUDGE or MERGING; with its hook
// plain, the same run sends the DEAL and then a NUDGE every ready_nag from
// ready_nag after the deal (ticks 12 and 22 of the deal at tick 2), exactly
// as before. The clock is the test's.
func TestNexusRowGetsTheDealAndNoNags(t *testing.T) {
	t.Parallel()
	const ticks = 3 * testReadyNag
	plain := kinds(t, nexusNagTicks(t, ticks, func(_ int, b *fakeBus) { b.who = onBus("bench") }))
	if plain["DEAL"] != 1 || plain["NUDGE"] != 2 || len(plain) != 2 {
		t.Fatalf("plain row: want one DEAL and two NUDGEs, got %v", plain)
	}
	nexus := kinds(t, nexusNagTicks(t, ticks, func(_ int, b *fakeBus) { b.who = onBus("nexus/bench") }))
	if nexus["DEAL"] != 1 || len(nexus) != 1 {
		t.Fatalf("nexus/ row: want one DEAL and nothing else, got %v", nexus)
	}
}

// TestNexusRowStaysQuietWhileUnseen: a failed who read is no evidence
// the hook changed, and neither is a hook gone from who for a moment (a
// Nexus AI restarting) while the row still counts present: the hook it
// last showed stands, so no NUDGE goes out (ticks 20 to 24 cover the plain
// row's second NUDGE at 22).
func TestNexusRowStaysQuietWhileUnseen(t *testing.T) {
	t.Parallel()
	for name, gap := range map[string]func(b *fakeBus){
		"failed who": func(b *fakeBus) { b.who, b.whoFails = onBus("nexus/bench"), 1 },
		"hook gone":  func(b *fakeBus) { b.who = map[string]bus.Presence{} },
	} {
		got := kinds(t, nexusNagTicks(t, 3*testReadyNag, func(n int, b *fakeBus) {
			if b.who, b.whoFails = onBus("nexus/bench"), 0; n >= 20 && n <= 24 {
				gap(b)
			}
		}))
		if got["DEAL"] != 1 || len(got) != 1 {
			t.Fatalf("%s: want one DEAL and nothing else, got %v", name, got)
		}
	}
}

// TestNexusRowHookedPlainAgainIsNagged: the skip follows the hook. When
// bench's hook moves from nexus/bench back to bench (tick 15), the NUDGE
// comes back: at once (due since tick 12, never sent) and again a
// ready_nag later (tick 25).
func TestNexusRowHookedPlainAgainIsNagged(t *testing.T) {
	t.Parallel()
	got := kinds(t, nexusNagTicks(t, 3*testReadyNag, func(n int, b *fakeBus) {
		b.who = onBus("nexus/bench")
		if n >= 15 {
			b.who = onBus("bench")
		}
	}))
	if got["DEAL"] != 1 || got["NUDGE"] != 2 || len(got) != 2 {
		t.Fatalf("want one DEAL and the NUDGE back once plain, got %v", got)
	}
}
