package steps

import (
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
	"github.com/stretchr/testify/assert"
)

// TestTickTrialDealsOnlyToBenchRows: a trial stream's work card is dealt
// only to a bench row, whose worker walls the attempt (CARD-CONTRACT
// "Trial isolation"); a kin row serving the tier is passed over, and a
// bench row is dealt to. Reversed: the same kin row is dealt an ordinary
// stream's card.
func TestTickTrialDealsOnlyToBenchRows(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.must("trial", store.SetStreamIsolation{Stream: "s1", Isolation: store.StreamTrial})
	s.kin("k1", "m-friend", 2, "pro")
	s.producer("p1", "s1", "pro")
	s.run(3)
	s.requireState("p1", "ready")
	s.row("r1", 1, "pro")
	s.run(2)
	s.requireState("p1", "working")
	for _, c := range s.snap().Cards {
		if c.Of == "p1" && c.Kind == "work" {
			assert.Equal(t, "r1", c.Holder, "a trial's work is dealt to the bench row")
		}
	}

	o := newSim(t)
	o.stream("s2")
	o.kin("k1", "m-friend", 2, "pro")
	o.producer("p2", "s2", "pro")
	o.run(3)
	o.requireState("p2", "working")
}
