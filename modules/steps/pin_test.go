package steps

import (
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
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
	assert.Contains(t, q, "replace the card with a brief naming another AI, or drop it")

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
