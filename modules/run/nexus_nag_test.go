package run

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge/bus"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// nexusNagTicks runs the loop's tick (who, tick, push) every second for
// ticks seconds, with row bench on the bus under hook, and returns what
// was sent. bench is dealt p1 and never takes it, so its NUDGE is due from
// testReadyNag after the deal. failWho fails that many who reads after the
// first ticks seconds and ticks through them too.
func nexusNagTicks(t *testing.T, hook string, ticks, failWho int) []sent {
	t.Helper()
	f := started(t)
	must(t, f, "stream", store.PutStream{Name: "s", Repo: "https://example.invalid/r.git", Base: "main", Forge: "github"})
	must(t, f, "row", store.PutRow{Name: "bench", Session: "sess-1", Role: "worker"})
	must(t, f, "up", store.SetRowState{Row: "bench", State: "up"})
	must(t, f, "card", store.PutCard{ID: "p1", Kind: "producer", Stream: "s", Tier: "pro", Brief: "do p1", Paths: []string{"a"}})
	ro, err := NewConfigRoster(&fakeConfigSnapshot{}, noFriends{}, 8)
	if err != nil {
		t.Fatal(err)
	}
	clock := &beats{now: t0, tick: make(chan time.Time)}
	b := &fakeBus{who: map[string]bus.Presence{"bench": {Name: hook}}} // who keyed by seat, as bus.ParseWho keys it
	var log strings.Builder
	ctx := context.Background()
	l, err := coldStart(ctx, Config{Store: f, Roster: ro, Bus: b, Policy: &answering{}, Git: stillGit{}, ReposDir: t.TempDir(), Clock: clock, Log: &log}, &healthy{})
	if err != nil {
		t.Fatal(err)
	}
	l.edges.heads = map[string]string{"s": strings.Repeat("a", 40)}
	for n := 1; n <= ticks+failWho; n++ {
		if n == ticks+1 {
			b.whoFails = failWho
		}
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
	plain := kinds(t, nexusNagTicks(t, "bench", ticks, 0))
	if plain["DEAL"] != 1 || plain["NUDGE"] != 2 || len(plain) != 2 {
		t.Fatalf("plain row: want one DEAL and two NUDGEs, got %v", plain)
	}
	nexus := kinds(t, nexusNagTicks(t, "nexus/bench", ticks, 0))
	if nexus["DEAL"] != 1 || len(nexus) != 1 {
		t.Fatalf("nexus/ row: want one DEAL and nothing else, got %v", nexus)
	}
}

// TestNexusRowStaysQuietAcrossAFailedWho: a failed who read is no evidence
// the hook changed; the last good read's nexus/ hook stands, so no NUDGE
// goes out while the bus cannot be read (tick 22, a plain row's second
// NUDGE, is one of the failed reads).
func TestNexusRowStaysQuietAcrossAFailedWho(t *testing.T) {
	t.Parallel()
	got := kinds(t, nexusNagTicks(t, "nexus/bench", 2*testReadyNag, 3))
	if got["DEAL"] != 1 || len(got) != 1 {
		t.Fatalf("want one DEAL and nothing else, got %v", got)
	}
}
