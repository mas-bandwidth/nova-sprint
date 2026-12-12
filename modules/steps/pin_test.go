package steps

import (
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTickAIPinDealsOnlyToItsRow: a card whose brief names an AI row is
// dealt to that row alone (Steps.tla NeverOffPin). With the row down it
// waits on an unserved judgement about tier@row, which another row serving
// the tier never clears and which names the coordinator's three ways out;
// back up, the row is dealt the card, on every attempt after a bounce too.
func TestTickAIPinDealsOnlyToItsRow(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro")
	s.must("r2 down", store.SetRowState{Row: "r2", State: "down"})
	s.must("add", store.PutCard{ID: "p1", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nAI: r2\nEFFORT: high\n\ndo p1"})
	s.run(3)
	s.requireState("p1", "ready")
	require.Equal(t, []string{"unserved.pro@r2.1"}, s.openJudgements("unserved"), "r1 serves pro but is not the AI")
	q := s.snap().Judgements["unserved.pro@r2.1"].Question
	assert.Contains(t, q, "on its AI r2")
	assert.Contains(t, q, "nova-sprint replace p1 --by <card> --reason <why> with a brief naming another AI")
	assert.Contains(t, q, "nova-sprint drop p1 --reason <why>")

	s.must("r2 up", store.SetRowState{Row: "r2", State: "up"})
	s.run(2)
	s.requireState("p1", "working")
	assert.Empty(t, s.openJudgements("unserved"), "the AI row serves it again")
	assert.Equal(t, "r2", s.card("p1.w1").Holder)

	s.take("p1.w1")
	s.report("p1.w1", "fail", "", "not done")
	s.run(3)
	redealt := 0
	for _, c := range s.snap().Cards {
		if c.Of == "p1" && c.Kind == "work" && c.State == "working" {
			redealt++
			assert.Equal(t, "r2", c.Holder, "a bounced pinned card goes back to its AI, never to r1")
		}
	}
	assert.Equal(t, 1, redealt, "the bounced card is dealt again")
}

// TestTickAIPinQueuesOnAFullRow: a card pinned to a row that is up but at
// its width queues ready with no judgement (the row serves it; it has no
// room yet), never going to the idle row beside it, and is dealt to its
// row when a slot frees.
func TestTickAIPinQueuesOnAFullRow(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro")
	s.must("add", store.PutCard{ID: "p0", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nAI: r2\n\ndo p0", Paths: []string{"a/x"}})
	s.run(2)
	require.Equal(t, "r2", s.card("p0.w1").Holder)
	s.must("add", store.PutCard{ID: "p1", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nAI: r2\n\ndo p1", Paths: []string{"a/y"}})
	s.run(3)
	s.requireState("p1", "ready")
	assert.Empty(t, s.openJudgements("unserved"), "a full AI row is no unserved cause")
	for _, c := range s.snap().Cards {
		assert.NotEqual(t, "r1", c.Holder, "nothing pinned to r2 goes to the idle r1")
	}
	s.take("p0.w1")
	s.report("p0.w1", "ok", sha(1), "done")
	s.run(3)
	assert.Equal(t, "r2", s.card("p1.w1").Holder, "dealt to its row once a slot frees")
}

// TestRouteFixForAnEffortFault: a card held for an effort its row cannot
// run is told apart from a missing device: the fix names the verbs that
// move or end it.
func TestRouteFixForAnEffortFault(t *testing.T) {
	t.Parallel()
	c := store.Card{ID: "p1", Brief: "tier: pro\nAI: b1\nEFFORT: max\n\ndo p1", Reason: "missing-route: effort-max the codex harness takes no effort max"}
	fix := routeFix(c)
	assert.Contains(t, fix, "the row that took it cannot run its EFFORT")
	assert.Contains(t, fix, "nova-sprint replace p1 --by <card> --reason <why>")
	assert.Contains(t, fix, "nova-sprint drop p1 --reason <why>")
}
