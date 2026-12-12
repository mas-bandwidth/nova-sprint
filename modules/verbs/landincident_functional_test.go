package verbs

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// TestFunctionalHandLandIncidentOnPostgreSQL: a hand landing whose merge
// landed off the base tip it was gated on (the lander's incident) records
// it on a real store, in the landed card's reason (show carries it) and in
// the land op's note, after the coordinator's reason.
func TestFunctionalHandLandIncidentOnPostgreSQL(t *testing.T) {
	t.Parallel()
	if os.Getenv("NOVA_FUNCTIONAL") != "1" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	_, dsn := startBackupPG(ctx, t)
	pg, err := store.Open(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if err = pg.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	apply := func(ws ...store.Write) {
		t.Helper()
		n++
		r, err := pg.Apply(ctx, store.Op{ID: "seed." + string(rune('a'+n)), Epoch: 1, Actor: "test", Kind: "seed", At: time.Unix(1000, 0), Writes: ws})
		if err != nil || !r.Accepted {
			t.Fatal(r, err)
		}
	}
	apply(store.PutStream{Name: "s", Repo: "https://forge.example/o/r.git", Base: "main", Pos: 1, Mode: "auto", Forge: "forgejo"},
		store.PutRow{Name: "carol", Session: "s-carol", Role: "coordinator"},
		store.PutCard{ID: "p1", Kind: "producer", Stream: "s", Tier: "pro", Brief: "tier: pro"})
	apply(store.SetRowState{Row: "carol", State: "up"}, store.SetCardState{Card: "p1", State: "ready"})
	apply(store.SetCardState{Card: "p1", State: "merging"}, store.SetCardHead{Card: "p1", Head: head}, store.SetCardBranch{Card: "p1", Branch: "sprint/s/p1"})

	w := newWorld(t)
	w.e.Store = pg
	incident := "INCIDENT merge " + strings.Repeat("e", 40) + " landed on main onto " + strings.Repeat("f", 40) + ", not the gated tip " + base + ": another merge landed between the live read and this merge, so the base holds a merge its CI never saw"
	w.lander.merge, w.lander.incident = strings.Repeat("e", 40), incident
	before, err := pg.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want(t, w.do("carol", "land", "p1", "--reason", "seen green"), 0, "LANDED p1", incident)
	after, err := pg.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := after.Cards["p1"]
	if c.State != "landed" || !strings.Contains(c.Reason, "by hand: seen green; "+incident) {
		t.Fatalf("p1 %s: %q; want landed with the incident in its reason", c.State, c.Reason)
	}
	evs, err := pg.Events(ctx, before.Seq, 10)
	if err != nil || len(evs) == 0 {
		t.Fatal(evs, err)
	}
	if note := evs[len(evs)-1].Receipt.Note; note != "seen green; "+incident {
		t.Fatalf("the land op's note is %q", note)
	}
	want(t, w.do("carol", "show", "p1"), 0, incident)
}
