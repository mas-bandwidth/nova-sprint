package verbs

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// TestFunctionalStreamForgejoOnPostgreSQL runs every refusal of a forgejo
// stream (fjRefusals) on a real store, each changing nothing (the streams
// and the seq as they were), then a forgejo stream added, its API set
// apart, kept when the stream is moved, and dropped when it leaves forgejo,
// each one stream-add or stream-set event. The fake origin and forgejotest
// play the repository and the instance.
func TestFunctionalStreamForgejoOnPostgreSQL(t *testing.T) {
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
	r, err := pg.Apply(ctx, store.Op{ID: "seed", Epoch: 1, Actor: "test", Kind: "seed", At: time.Unix(1000, 0),
		Writes: []store.Write{store.PutStream{Name: "s", Repo: "o/r", Base: "main", Pos: 1, Mode: "auto"}, store.SetStreamHeld{Stream: "s", Held: true},
			store.PutRow{Name: "carol", Session: "s-carol", Role: "coordinator"}}})
	if err != nil || !r.Accepted {
		t.Fatal(r, err)
	}
	if r, err = pg.Apply(ctx, store.Op{ID: "up", Epoch: 1, Actor: "test", Kind: "seed", At: time.Unix(1001, 0), Writes: []store.Write{store.SetRowState{Row: "carol", State: "up"}}}); err != nil || !r.Accepted {
		t.Fatal(r, err)
	}
	snap := func() store.Snapshot {
		t.Helper()
		s, err := pg.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	world := func() *fjWorld {
		w := newFJWorld(t, nil)
		w.e.Store = pg
		return w
	}
	for _, c := range fjRefusals() {
		w := world()
		if c.setup != nil {
			c.setup(w)
		}
		before := snap()
		res := w.do("carol", c.args...)
		if res.Exit != c.exit {
			t.Fatalf("%s: exit %d, want %d:\n%s", c.name, res.Exit, c.exit, res.Output)
		}
		want(t, res, c.exit, c.want...)
		w.noSecret(t, res)
		if after := snap(); after.Seq != before.Seq || !reflect.DeepEqual(after.Streams, before.Streams) {
			t.Fatalf("%s: a refusal wrote: seq %d -> %d, streams %+v", c.name, before.Seq, after.Seq, after.Streams)
		}
	}

	w := world()
	want(t, w.do("carol", "stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI), 0, "forge=forgejo api="+fjAPI)
	if st := snap().Streams["f"]; st.Forge != "forgejo" || st.ForgeAPI != fjAPI {
		t.Fatalf("stream f %+v", st)
	}
	// s, held with no cards, moves onto the instance: repository, forge and API in one op
	want(t, w.do("carol", "stream", "set", "s", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI), 0, "STREAM s repo="+fjRepo+" (was o/r)", "forge=forgejo api="+fjAPI)
	if st := snap().Streams["s"]; st.Repo != fjRepo || st.Forge != "forgejo" || st.ForgeAPI != fjAPI || !st.Held {
		t.Fatalf("stream s %+v", st)
	}
	want(t, w.do("carol", "stream", "set", "s", "--forge", "none"), 0, "forge=none applied")
	if st := snap().Streams["s"]; st.Forge != "" || st.ForgeAPI != "" {
		t.Fatalf("the API outlived the forge: %+v", st)
	}
}
