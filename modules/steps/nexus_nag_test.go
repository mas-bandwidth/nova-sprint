package steps

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nexusNagSim is a sim where both nags are due: p1 merging past
// timeouts merging_nag (the coordinator carol's MERGING line) and p2 dealt
// to a worker and not acknowledged (that worker's NUDGE). nexus names the
// rows whose hook shows as nexus/<row> (Inputs.Nexus); it returns the sim
// and the worker holding p2's consumer.
func nexusNagSim(t *testing.T, nexus func(holder string) []string) (*sim, string) {
	s := newSim(t)
	withCoordinator(s)
	toMerging(s)
	s.now = s.now.Add(seconds(Engine.Timeouts.MergingNag))
	s.producer("p2", "s1", "pro", "a/y")
	s.tick()
	s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p2.w1", "working")
	holder := s.card("p2.w1").Holder
	s.nexus = set{}
	for _, r := range nexus(holder) {
		s.nexus[r] = struct{}{}
	}
	return s, holder
}

// TestNexusRowsGetNoNags (Glenn 2026-11-30): over N one-second ticks with
// both nags due, a row whose hook shows as nexus/<row> is planned no
// NUDGE and a coordinator hooked so no MERGING line; a plain row gets both
// each tick, exactly as before. The card stays in the Nexus row's hand
// (its DEAL is the layer 6 push of the deal, unchanged). The clock is the
// world's.
func TestNexusRowsGetNoNags(t *testing.T) {
	t.Parallel()
	const ticks = 5
	for _, tc := range []struct {
		name  string
		nexus func(holder string) []string
	}{
		{"plain", func(string) []string { return nil }},
		{"nexus", func(holder string) []string { return []string{"carol", holder} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, holder := nexusNagSim(t, tc.nexus)
			for i := range ticks {
				p := s.tick()
				var merging, nudge []Nudge
				for _, n := range p.Nudges {
					switch {
					case n.Card == MergingNagCard:
						merging = append(merging, n)
					case strings.HasPrefix(n.Line, "NUDGE "):
						nudge = append(nudge, n)
					default:
						t.Fatalf("tick %d: a nudge of no known kind: %+v", i, n)
					}
				}
				if tc.name == "nexus" {
					assert.Empty(t, p.Nudges, "tick %d: a nexus/ row is sent no NUDGE and no MERGING", i)
					continue
				}
				require.Len(t, merging, 1, "tick %d: the plain coordinator's MERGING line", i)
				assert.Equal(t, "carol", merging[0].Row)
				assert.True(t, strings.HasPrefix(merging[0].Line, "MERGING 1 cards merging longer than "), merging[0].Line)
				require.Len(t, nudge, 1, "tick %d: the plain worker's NUDGE", i)
				assert.Equal(t, Nudge{Row: holder, Card: "p2.w1"}, Nudge{Row: nudge[0].Row, Card: nudge[0].Card})
			}
			s.requireState("p2.w1", "working")
			assert.Equal(t, holder, s.card("p2.w1").Holder, "the deal stands either way")
		})
	}
}

// TestNexusOnlyTheNexusRowIsQuiet: the skip is per row. With only the
// worker hooked as nexus/<row>, the plain coordinator still gets its
// MERGING line and the worker no NUDGE; with only the coordinator so, the
// worker still gets its NUDGE.
func TestNexusOnlyTheNexusRowIsQuiet(t *testing.T) {
	t.Parallel()
	s, _ := nexusNagSim(t, func(holder string) []string { return []string{holder} })
	p := s.tick()
	require.Len(t, p.Nudges, 1)
	assert.Equal(t, "carol", p.Nudges[0].Row)
	assert.Equal(t, MergingNagCard, p.Nudges[0].Card)

	s, holder := nexusNagSim(t, func(string) []string { return []string{"carol"} })
	p = s.tick()
	require.Len(t, p.Nudges, 1)
	assert.Equal(t, holder, p.Nudges[0].Row)
	assert.Equal(t, "p2.w1", p.Nudges[0].Card)
}
