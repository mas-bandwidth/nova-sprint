package store

import "testing"

// nexus/<name> is the seat of <name> (Glenn, 2026-11-30: Nexus prefixes its
// AIs so); a name with no '/' is itself, judged as before; any other '/' is
// refused.
func TestSeat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in, seat string
		ok       bool
	}{
		{"rowan", "rowan", true},
		{"nexus/rowan", "rowan", true},
		{"nexus/emma", "emma", true},
		{"nexus", "nexus", true},
		{"nexus-rowan", "nexus-rowan", true},
		{"", "", true}, // no name: the caller's refusal, as before
		{"..", "..", true},
		{"nexus/", "nexus/", false},
		{"nexus//rowan", "nexus//rowan", false},
		{"nexus/a/b", "nexus/a/b", false},
		{"nexus/../rowan", "nexus/../rowan", false},
		{"nexus/nexus/rowan", "nexus/nexus/rowan", false},
		{"other/rowan", "other/rowan", false},
		{"Nexus/rowan", "Nexus/rowan", false},
		{"/rowan", "/rowan", false},
		{"rowan/", "rowan/", false},
		{"/", "/", false},
		{"nexus/sprint", "nexus/sprint", false}, // the run's own name is no Nexus AI's seat
		{"sprint", "sprint", true},
	} {
		seat, ok := Seat(c.in)
		if seat != c.seat || ok != c.ok {
			t.Errorf("Seat(%q) = %q, %t; want %q, %t", c.in, seat, ok, c.seat, c.ok)
		}
	}
}
