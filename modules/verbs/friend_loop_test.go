package verbs

import (
	"strings"
	"testing"
)

// A held worker with nothing in hand is told it is held, and why: the run
// deals a held row nothing, so "nothing needs you" would leave a friend
// waiting on a bus that never brings it a deal (the 2026-11-30 audit: every
// friend row held by the Epoch 8 rule, each told only "wait for the bus").
func TestNextNamesAHeldRowsHold(t *testing.T) {
	t.Parallel()
	s := sprint()
	delete(s.Cards, "p2.r1") // bob's hand empty
	bob := s.Rows["bob"]
	bob.Held, bob.Reason = true, "friends write and read cards"
	s.Rows["bob"] = bob
	w := worldFrom(t, s)
	activePolicy(t, w)
	r := w.do("bob", "next")
	want(t, r, 0, "NEXT bob is held (friends write and read cards): the sprint deals it nothing until the coordinator unholds it")
	// a held row's cards in hand answer first: the hold returns them, but a
	// card it still holds is its step
	alice := s.Rows["alice"]
	alice.Held, alice.Reason = true, "r"
	s.Rows["alice"] = alice
	w = worldFrom(t, s)
	activePolicy(t, w)
	r = w.do("alice", "next")
	want(t, r, 0, "NEXT work p1.w1 is in hand with alice")
	if strings.Contains(r.Output, "is held") {
		t.Fatal(r.Output)
	}
}

// Inside Nexus the AI's bus hook is the Nexus server's: a refusal for a name
// not on the bus names that, never the Monitor recipe the AI cannot run
// (emma, 2026-11-30, after a Nexus restart left her out of its bus roster).
func TestNotOnTheBusInsideNexusNamesTheServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.bus.present["alice"] = false
	r := w.do("alice", "take", "p1.w1@1")
	want(t, r, 1, "alice is not on the bus", "nova-bus hook --as alice under your session's Monitor tool")
	w.e.BusOwner = BusOwnerNexus
	r = w.do("alice", "take", "p1.w1@1")
	want(t, r, 1, "alice is not on the bus", "the Nexus server keeps alice's bus hook", "startup.bus_owner nexus-server")
	if strings.Contains(r.Output, "Monitor") {
		t.Fatal(r.Output)
	}
}

// A friend's beat with no flags is refused as a refusal (exit 1) that says
// beat is a bench's, never a parse failure of an empty load.
func TestBeatWithoutFlagsSaysItIsABenchs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.do("alice", "beat")
	want(t, r, 1, "beat is a bench's heartbeat", "a friend row sends none")
	if strings.Contains(r.Output, "byte -1") {
		t.Fatal(r.Output)
	}
	want(t, w.do("alice", "beat", "--load1", "x", "--cores", "1", "--slots-used", "0", "--slots-total", "1"), 2, "--load1 takes")
}
