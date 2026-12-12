package steps

import (
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/stretchr/testify/assert"
)

// beat is row's heartbeat advertising forges (worker.Runner.Forges).
func (w *world) beat(row, forges string) {
	w.must("beat", store.SetRowLoad{Row: row, Cores: 1, Forges: forges}) // no tiers and no slots: nova-config's shape stays (roster.Advertised)
}

// TestTickDealsGitHubCardsOnlyToRowsWithTheToken: a card of a github stream
// is dealt to no worker row that has not advertised github (a worker without
// GH_GATE_TOKEN, or one that has not beaten); it waits on the unserved
// judgement naming the credential, while a card of a stream with no forge is
// dealt to that row; once the row beats with github the card is dealt to it
// and the judgement clears (tla/WorkerForge.tla Eligible, DealOnlyEligible).
func TestTickDealsGitHubCardsOnlyToRowsWithTheToken(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("gh")
	s.must("forge", store.SetStreamForge{Stream: "gh", Forge: "github"})
	s.stream("robot")
	s.row("b1", 2, "pro")
	s.beat("b1", "forgejo,none")
	s.producer("g1", "gh", "pro", "a/x")
	s.producer("n1", "robot", "pro", "b/y")
	s.run(3)
	s.requireState("g1", "ready")
	s.requireState("n1", "working")
	assert.Equal(t, []string{"unserved.pro+forge:github.1"}, s.openJudgements("unserved"), "a tier served by a row without the forge does not clear it")
	assert.Contains(t, s.snap().Judgements["unserved.pro+forge:github.1"].Question, "on stream gh, whose forge github is worked only by a friend row or a worker whose environment holds GH_GATE_TOKEN")
	s.beat("b1", "forgejo,github,none")
	s.run(2)
	s.requireState("g1", "working")
	assert.Equal(t, "b1", s.card("g1.w1").Holder)
	assert.Empty(t, s.openJudgements("unserved"), "the cause cleared")
}

// TestTickGitHubReadsGoOnlyToRowsWithTheToken: a read of a github card is a
// consumer of the stream too (it clones the repository): a worker row
// without the forge is never dealt it, one with it is.
func TestTickGitHubReadsGoOnlyToRowsWithTheToken(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("gh")
	s.must("forge", store.SetStreamForge{Stream: "gh", Forge: "github"})
	s.row("b1", 2, "pro")
	s.beat("b1", "forgejo,github,none")
	s.producer("g1", "gh", "pro", "a/x")
	s.run(2)
	s.take("g1.w1")
	s.report("g1.w1", "ok", sha(1), "done")
	s.row("b2", 2, "pro")
	s.beat("b2", "forgejo,none")
	s.run(2)
	for _, c := range s.snap().Cards {
		if c.Of == "g1" && c.Kind == "read" {
			t.Fatalf("read %s dealt to %s, which has no github credential", c.ID, c.Holder)
		}
	}
	s.beat("b2", "forgejo,github,none")
	s.run(2)
	assert.Equal(t, "b2", s.card("g1.r1.1").Holder, "the read goes to the row that advertised github")
}

// TestTickFriendRowsWorkGitHubWithoutBeating: a friend row acts with its own
// credentials and never beats: it is dealt a github card.
func TestTickFriendRowsWorkGitHubWithoutBeating(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("gh")
	s.must("forge", store.SetStreamForge{Stream: "gh", Forge: "github"})
	s.kin("f1", "m-friend", 1, "pro")
	s.producer("g1", "gh", "pro", "a/x")
	s.run(2)
	s.requireState("g1", "working")
	assert.Equal(t, "f1", s.card("g1.w1").Holder)
}
