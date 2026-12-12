package verbs

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// TestFunctionalStreamSetRepoOnPostgreSQL walks a move's refusals on a
// real store, in order, each changing nothing (the stream, the cards and
// the seq as they were), then the move itself: one stream-set event noting
// the old and new repository, the cards untouched. The fake origin plays
// the new repository.
func TestFunctionalStreamSetRepoOnPostgreSQL(t *testing.T) {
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
	// the fixtures' sprint (harness_test.go sprint), built by ops: p1's
	// attempt working on alice, p2 in review at head with its read working on bob
	apply(store.PutStream{Name: "s", Repo: "o/r", Base: "main", Pos: 1, Mode: "auto"},
		store.PutRow{Name: "alice", Session: "s-alice", Role: "worker"}, store.PutRow{Name: "bob", Session: "s-bob", Role: "worker"},
		store.PutRow{Name: "carol", Session: "s-carol", Role: "coordinator"},
		store.PutCard{ID: "p1", Kind: "producer", Stream: "s", Tier: "pro", Brief: "tier: pro"},
		store.PutCard{ID: "p2", Kind: "producer", Stream: "s", Tier: "pro", Brief: "tier: pro"})
	apply(store.SetRowState{Row: "alice", State: "up"}, store.SetRowState{Row: "bob", State: "up"}, store.SetRowState{Row: "carol", State: "up"},
		store.SetCardState{Card: "p1", State: "ready"}, store.SetCardState{Card: "p2", State: "ready"})
	apply(store.PutCard{ID: "p1.w1", Kind: "work", Of: "p1", Stream: "s", Attempt: 1, Holder: "alice", Tier: "pro", Brief: "do p1"},
		store.SetCardState{Card: "p1", State: "working"}, store.SetCardBranch{Card: "p1.w1", Branch: "sprint/s/p1"})
	apply(store.SetCardState{Card: "p1.w1", State: "working"})
	apply(store.SetCardState{Card: "p2", State: "review"}, store.SetCardReview{Card: "p2"}, store.SetCardHead{Card: "p2", Head: head}, store.SetCardBranch{Card: "p2", Branch: "sprint/s/p2"},
		store.PutCard{ID: "p2.r1", Kind: "read", Of: "p2", Stream: "s", Attempt: 1, Review: 1, Holder: "bob", Tier: "pro", Brief: "read p2"})
	apply(store.SetCardState{Card: "p2.r1", State: "working"})

	w := newWorld(t)
	w.e.Store = pg
	w.origin.tips[newRepo+" main"] = base
	snap := func() store.Snapshot {
		t.Helper()
		s, err := pg.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	refused := func(exit int, parts ...string) {
		t.Helper()
		before := snap()
		want(t, w.do("carol", "stream", "set", "s", "--repo", newRepo), exit, parts...)
		if after := snap(); after.Seq != before.Seq || !reflect.DeepEqual(after.Streams, before.Streams) || !reflect.DeepEqual(after.Cards, before.Cards) {
			t.Fatalf("a refused move wrote: seq %d -> %d, stream %+v", before.Seq, after.Seq, after.Streams["s"])
		}
	}

	refused(1, "stream s is not held; a move needs it held", "nova-sprint hold s --reason")
	apply(store.SetStreamHeld{Stream: "s", Held: true})
	refused(1, "stream s has work in flight at its repository o/r (p1.w1, p2.r1)", "nova-sprint hold p1 p2 --reason")
	apply(store.SetCardState{Card: "p1.w1", State: "fail"}, store.SetCardState{Card: "p1", State: "ready"},
		store.SetCardState{Card: "p2.r1", State: "done"}, store.SetCardState{Card: "p2", State: "merging"})
	refused(1, "stream s has cards merging (p2), whose landing would land them at the old address")
	apply(store.SetCardState{Card: "p2", State: "review"}, store.SetStreamForge{Stream: "s", Forge: "github"})
	refused(1, "stream s lands through github, which names its repository <org>/<repo>, not "+newRepo, "--forge none")
	apply(store.SetStreamForge{Stream: "s", Forge: ""})
	w.origin.err = errors.New("ssh: connect to host git.example port 22: no route")
	refused(2, "git ls-remote of "+newRepo+" failed")
	w.origin.err = nil
	delete(w.origin.tips, newRepo+" main")
	refused(1, "branch main is not at "+newRepo+"'s origin")
	w.origin.tips[newRepo+" main"] = base
	refused(1, "1 recorded heads of stream s's cards are not at "+newRepo+": p2 (sprint/s/p2 at cccccccccccc)", "nova-sprint replace <card>")
	w.origin.containsE = errors.New("fatal: could not read from remote repository")
	refused(2, "the clone of "+newRepo+" could not be fetched or read to look for p2's head cccccccccccc")
	w.origin.containsE = nil

	w.origin.tips[newRepo+" sprint/s/p2"] = head
	before := snap()
	want(t, w.do("carol", "stream", "set", "s", "--repo", newRepo), 0, "STREAM s repo="+newRepo+" (was o/r) base=main mode=auto forge=none applied at seq", "(p2) keep them")
	after := snap()
	if st := after.Streams["s"]; st.Repo != newRepo || st.Base != "main" || st.Pos != 1 || st.Forge != "" || !st.Held {
		t.Fatalf("stream %+v, want only its repository changed", st)
	}
	if !reflect.DeepEqual(after.Cards, before.Cards) {
		t.Fatalf("the move changed cards")
	}
	evs, err := pg.Events(ctx, before.Seq, 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != "stream-set" || !evs[0].Accepted || evs[0].Receipt.Note != "repo o/r -> "+newRepo || evs[0].After == nil {
		t.Fatalf("the move's event %+v %v, want one accepted stream-set noting the repositories, with its after-image", evs, err)
	}
}
