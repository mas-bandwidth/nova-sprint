package steps

import (
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
	"github.com/stretchr/testify/assert"
)

// TestTickTrialDealsOnlyToBenchRows: a trial stream's work card is dealt
// only to a Linux bench row, whose worker walls the attempt (CARD-CONTRACT
// "Trial isolation"); a kin row and a macOS bench serving the tier are
// passed over, and a Linux bench row is dealt to. Reversed: the same kin row is dealt an ordinary
// stream's card.
func TestTickTrialDealsOnlyToBenchRows(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.must("trial", store.SetStreamIsolation{Stream: "s1", Isolation: store.StreamTrial})
	s.kin("k1", "m-friend", 2, "pro")
	s.must("add", store.PutCard{ID: "p1", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nBASE: " + strings.Repeat("a", 40) + "\n\ndo p1"})
	s.run(3)
	s.requireState("p1", "ready")
	s.row("m1", 1, "pro") // a macOS bench: trials are Linux-only
	w := s.roster.Workers["m1"]
	w.OS = "darwin"
	s.roster.Workers["m1"] = w
	s.run(2)
	s.requireState("p1", "ready")
	s.row("r1", 1, "pro")
	w = s.roster.Workers["r1"]
	w.OS = "linux"
	s.roster.Workers["r1"] = w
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
