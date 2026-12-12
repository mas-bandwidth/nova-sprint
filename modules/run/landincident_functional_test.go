package run

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/stretchr/testify/require"
)

// zeroAsk answers no policy question: the defaults.
type zeroAsk struct{}

func (zeroAsk) Ask(steps.Questions) steps.Answers { return steps.Answers{} }

// TestFunctionalLandIncidentOnPostgreSQL: the run's landing of a merge that
// landed off its gated tip (git.LandResult.Incident, forge.OffBaseError's
// line) reaches layer 3 in the land result's reason (landItem), and the
// tick records it on a real store in the landed card's reason, which show
// and the board read.
func TestFunctionalLandIncidentOnPostgreSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pg, err := store.Open(ctx, chooserTestPG(t), "")
	require.NoError(t, err)
	t.Cleanup(pg.Close)
	require.NoError(t, pg.Migrate(ctx))
	head, merge, parent, tip := strings.Repeat("a", 40), strings.Repeat("e", 40), strings.Repeat("f", 40), strings.Repeat("b", 40)
	n := 0
	apply := func(ws ...store.Write) {
		t.Helper()
		n++
		r, err := pg.Apply(ctx, store.Op{ID: "seed." + string(rune('a'+n)), Epoch: 1, Actor: "test", Kind: "seed", At: time.Unix(1000, 0), Writes: ws})
		require.NoError(t, err)
		require.True(t, r.Accepted, r.Reason)
	}
	apply(store.PutStream{Name: "s", Repo: "https://forge.example/o/r.git", Base: "main", Pos: 1, Mode: "auto", Forge: "forgejo"},
		store.PutCard{ID: "p1", Kind: "producer", Stream: "s", Tier: "pro", Brief: "tier: pro"})
	apply(store.SetCardState{Card: "p1", State: "ready"})
	apply(store.SetCardState{Card: "p1", State: "merging"}, store.SetCardHead{Card: "p1", Head: head}, store.SetCardBranch{Card: "p1", Branch: "sprint/s/p1"})

	req := steps.EdgeRequest{ID: "land.s.p1", Kind: "land", Stream: "s", Cards: []string{"p1"}, Heads: []string{head}, Branches: []string{"sprint/s/p1"}}
	off := &forge.OffBaseError{Merge: merge, Base: "main", Parent: parent, Gated: tip}
	it := landItem(req.ID, git.LandResult{Outcome: git.OutcomeLanded, MergeSHA: merge, LandedHeads: []string{head}, BaseTip: tip, Incident: off.Incident()}, nil, time.Minute)
	it.ID, it.Main = "r1", true
	snap, err := pg.Snapshot(ctx)
	require.NoError(t, err)
	now := time.Unix(2000, 0).UTC()
	plan := steps.Tick(steps.Build(snap, now), steps.Inputs{Now: now, Inbox: []steps.InboxItem{it}, Inflight: []steps.EdgeRequest{req}}, zeroAsk{})
	for _, op := range plan.Ops {
		op.At = now
		_, err := pg.Apply(ctx, op)
		require.NoError(t, err)
	}
	snap, err = pg.Snapshot(ctx)
	require.NoError(t, err)
	c := snap.Cards["p1"]
	require.Equal(t, "landed", c.State, "plan %+v", plan.Ops)
	require.Contains(t, c.Reason, "at "+merge)
	require.Contains(t, c.Reason, off.Incident(), "the landed card's reason carries the incident, shas whole")
}
