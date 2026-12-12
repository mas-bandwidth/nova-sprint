package verbs

import (
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// githubSprint is the fixture sprint with its stream on forge github and the
// rows' heartbeats advertising forges (alice's, bob's; "" said none).
func githubSprint(alice, bob string) store.Snapshot {
	s := sprint()
	st := s.Streams["s"]
	st.Forge = "github"
	s.Streams["s"] = st
	a, b := s.Rows["alice"], s.Rows["bob"]
	a.Forges, b.Forges = alice, bob
	s.Rows["alice"], s.Rows["bob"] = a, b
	return s
}

// TestTakeRefusesAGitHubCardWithoutTheToken: a worker row whose heartbeat
// did not advertise github (its worker has no GH_GATE_TOKEN, or it has not
// beaten in this session) is refused the take of a github stream's work or
// read before the acknowledgement, naming release and the grant; with
// github advertised the take succeeds.
func TestTakeRefusesAGitHubCardWithoutTheToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, forges string }{{"no github", "forgejo,none"}, {"no beat", ""}} {
		w := worldFrom(t, githubSprint(tc.forges, tc.forges))
		want(t, w.do("alice", "take", "p1.w1@1"), 1, "row alice cannot work stream s: its forge is github, and the row's heartbeat did not say its worker holds GH_GATE_TOKEN",
			`nova-sprint release p1.w1@1 --as alice --reason "no GH_GATE_TOKEN"`, "nova-secrets grant GH_GATE_TOKEN --to alice")
		want(t, w.do("bob", "take", "p2.r1@1"), 1, "row bob cannot work stream s")
		if _, acked := w.snap(t).Cursors[steps.AckCursor(1, "p1.w1")]; acked {
			t.Fatalf("%s: a refused take acknowledged the card", tc.name)
		}
	}
	w := worldFrom(t, githubSprint("forgejo,github,none", "forgejo,github,none"))
	want(t, w.do("alice", "take", "p1.w1@1"), 0, "TAKEN p1.w1", "forge=github")
	want(t, w.do("bob", "take", "p2.r1@1"), 0, "TAKEN p2.r1")
}

// TestTakeOfAStreamWithNoForgeNeedsNoAdvertisement: a stream with no forge
// (or forgejo) needs no worker credential: a row that advertised nothing
// takes its card.
func TestTakeOfAStreamWithNoForgeNeedsNoAdvertisement(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"", "forgejo"} {
		s := githubSprint("", "")
		st := s.Streams["s"]
		st.Forge = f
		if f == "forgejo" {
			st.Repo = "https://forge.example/o/r.git" // a forgejo stream names its repository by clone URL
		}
		s.Streams["s"] = st
		w := worldFrom(t, s)
		w.origin.tips[st.Repo+" main"], w.origin.tips[st.Repo+" sprint/s/p1"] = base, head
		want(t, w.do("alice", "take", "p1.w1@1"), 0, "TAKEN p1.w1")
	}
}

// TestTakeByAFriendRowOfAGitHubCard: a friend row acts with its own
// credentials and never beats: its take of a github card is not refused.
func TestTakeByAFriendRowOfAGitHubCard(t *testing.T) {
	t.Parallel()
	s := githubSprint("", "")
	c := s.Cards["p1.w1"]
	c.Holder = "dave"
	s.Cards["p1.w1"] = c
	d := s.Rows["dave"]
	d.Session, d.Role = "s-dave", "worker"
	s.Rows["dave"] = d
	w := worldFrom(t, s)
	want(t, w.do("dave", "take", "p1.w1@1"), 0, "p1.w1")
}
