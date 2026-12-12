package steps

import (
	"fmt"
	"slices"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTickHappyPath: one producer from waiting to landed, tick by tick,
// every op accepted (conformance, happy).
func TestTickHappyPath(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	p := s.tick()
	require.Len(t, s.tickOps(), 1, "one op: Resolve")
	require.Empty(t, s.rejected)
	s.requireState("p1", "ready")
	p = s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "working")
	s.requireState("p1.w1", "working")
	assert.Equal(t, "r1", s.card("p1.w1").Holder, "the idle lane with most room, by name")
	assert.Equal(t, "sprint/s1/p1", s.card("p1.w1").Branch)
	assert.Equal(t, base, s.card("p1.w1").BaseSHA)
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	p = s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "review")
	s.requireState("p1.r1.1", "working")
	assert.Equal(t, "r2", s.card("p1.r1.1").Holder, "the rank above the writer's, never the author")
	s.take("p1.r1.1")
	s.report("p1.r1.1", "ok", sha(1), "fine")
	p = s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "merging")
	p = s.tick()
	require.Len(t, p.Edges, 1, "a land request")
	req := s.request("land", "s1")
	assert.Equal(t, []string{"p1"}, req.Cards)
	assert.Equal(t, []string{sha(1)}, req.Heads)
	assert.Equal(t, base, req.Base)
	p = s.tick()
	assert.Empty(t, p.Edges, "one land request in flight per stream")
	s.land(req)
	p = s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "landed")
	assert.Empty(t, p.Carry)
	s.settle()
	s.arrive(InboxItem{Kind: "land", Request: req.ID, Outcome: "landed", Landed: req.Heads, Main: true})
	p = s.tick()
	assert.Empty(t, p.Ops, "a repeated result is consumed with no move")
	assert.Empty(t, p.Carry)
}

// TestTickLandedMeansMain: a card merged onto a base that is not main is
// never recorded landed (Glenn, 2026-11-08: "to me landed means on main").
// It stays merging with its base merge recorded, is not asked to land onto
// its base again, and its stream asks one promote request with the merge;
// a promotion that finds the merge on main lands it; a promotion that
// fails is a land judgement, nothing moved (LANDING.md, "Landed means on
// main").
func TestTickLandedMeansMain(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.run(2)
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	s.take("p1.r1.1")
	s.report("p1.r1.1", "ok", sha(1), "fine")
	s.tick()
	s.requireState("p1", "merging")
	s.tick()
	req := s.request("land", "s1")
	s.landWith(req, InboxItem{Kind: "land", Request: req.ID, Outcome: "landed", Landed: req.Heads, Merge: sha(50)})
	s.tick()
	require.Empty(t, s.rejected)
	for _, p := range req.Cards {
		s.requireState(p, "merging")
		assert.Equal(t, "on base "+sha(50)+": merged onto main; landed when that merge is on main", s.card(p).Reason, "the base merge is recorded")
	}
	p := s.tick()
	prom := s.request("promote", "s1")
	assert.Equal(t, req.Cards, prom.Cards)
	assert.Equal(t, []string{sha(50)}, prom.Merges, "the promotion carries each card's base merge")
	assert.False(t, slices.ContainsFunc(p.Edges, func(r EdgeRequest) bool { return r.Kind == "land" }), "a card on base is never asked to land onto its base again")
	assert.Empty(t, s.openJudgements("engine"), "a card on base with its promotion in flight is explained")
	s.landWith(prom, InboxItem{Kind: "land", Request: prom.ID, Outcome: "ci_red", Reason: "red on unit"})
	s.tick()
	require.Len(t, s.openJudgements("land"), len(req.Cards), "a failed promotion is a land judgement per card")
	s.requireState(req.Cards[0], "merging")
	for _, id := range s.openJudgements("land") {
		_, ref := s.verb(Request{Actor: "rowan", Judgement: id, Answer: "retry"})
		require.Nil(t, ref)
	}
	s.tick()
	prom = s.request("promote", "s1")
	s.landWith(prom, InboxItem{Kind: "land", Request: prom.ID, Outcome: "landed", Landed: prom.Merges, Merge: sha(60)})
	s.tick()
	require.Empty(t, s.rejected)
	for _, p := range req.Cards {
		s.requireState(p, "landed")
		assert.Equal(t, "landed on main at "+sha(60), s.card(p).Reason)
	}
}

// trialStream is a stream on a long-lived trial branch (port/c2) that
// never merges into main, as the sprint registers one for a trial port
// (Emma, 2026-11-30: --base port/<lang> --forge github), landed where land
// says (store.StreamLandMain, the default, or StreamLandBase).
func (s *sim) trialStream(name, land string) {
	s.t.Helper()
	s.must("stream", store.PutStream{Name: name, Repo: "mas-bandwidth/trial", Base: "port/c2", Pos: len(s.v.Streams) + 1, Forge: "github"})
	if land != store.StreamLandMain {
		s.must("land", store.SetStreamLand{Stream: name, Land: land})
	}
}

// mergedOnce brings p1 of stream st to merging and its land request's
// landed result onto the base (not main) at sha(50): the request it was.
func (s *sim) mergedOnce(st string) EdgeRequest {
	s.t.Helper()
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.beat("r1", "forgejo,github,none") // their workers hold GH_GATE_TOKEN: a trial stream's forge is github
	s.beat("r2", "forgejo,github,none")
	s.producer("p1", st, "pro", "a/x")
	s.run(2)
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	s.take("p1.r1.1")
	s.report("p1.r1.1", "ok", sha(1), "fine")
	s.tick()
	s.requireState("p1", "merging")
	s.tick()
	req := s.request("land", st)
	s.landWith(req, InboxItem{Kind: "land", Request: req.ID, Outcome: "landed", Landed: req.Heads, Merge: sha(50)})
	s.tick()
	require.Empty(s.t, s.rejected)
	return req
}

// TestTickTrialBaseWaitsForMain reproduces the report (Emma, 2026-11-30):
// a stream on a trial branch that lands on main (the default) has its card
// merged onto port/c2 and then held merging, on base, with a promotion
// port/c2 -> main asked for it; port/c2 never merges into main, so the card
// never lands. That is Landed means on main working as designed for a
// workstream base; a trial base needs land base (the next test).
func TestTickTrialBaseWaitsForMain(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.trialStream("c2", store.StreamLandMain)
	s.mergedOnce("c2")
	s.requireState("p1", "merging")
	assert.Equal(t, "on base "+sha(50)+": merged onto port/c2; landed when that merge is on main", s.card("p1").Reason)
	s.tick()
	prom := s.request("promote", "c2")
	assert.Equal(t, []string{"p1"}, prom.Cards, "the card waits for port/c2 to merge into main")
}

// TestTickLandsOnItsBase: a stream that lands on its base (--land base)
// records its card landed when the merge is on that base, with no
// promotion (LANDING.md, "A stream that lands on its base"); and a stream
// set to land on its base after its card went on base lands that card at
// the landing's next pass, which finds its head on base.
func TestTickLandsOnItsBase(t *testing.T) {
	t.Parallel()
	t.Run("from the start", func(t *testing.T) {
		t.Parallel()
		s := newSim(t)
		s.trialStream("c2", store.StreamLandBase)
		s.mergedOnce("c2")
		s.requireState("p1", "landed")
		assert.Equal(t, "landed on base port/c2 at "+sha(50), s.card("p1").Reason)
		merge, ok := store.LandedMerge(s.card("p1").Reason)
		assert.True(t, ok)
		assert.Equal(t, sha(50), merge, "the base watch reads the merge as the sprint's own")
		p := s.tick()
		assert.False(t, slices.ContainsFunc(p.Edges, func(r EdgeRequest) bool { return r.Kind == "promote" }), "nothing is promoted")
		assert.Empty(t, s.openJudgements("engine"))
	})
	t.Run("its base is main", func(t *testing.T) {
		t.Parallel()
		s := newSim(t)
		s.stream("m")
		s.must("land", store.SetStreamLand{Stream: "m", Land: store.StreamLandBase})
		s.row("r1", 2, "pro")
		s.row("r2", 1, "pro", "heavy")
		s.producer("p1", "m", "pro", "a/x")
		s.run(2)
		s.take("p1.w1")
		s.report("p1.w1", "ok", sha(1), "done")
		s.tick()
		s.take("p1.r1.1")
		s.report("p1.r1.1", "ok", sha(1), "fine")
		s.tick()
		s.tick()
		req := s.request("land", "m")
		s.landWith(req, InboxItem{Kind: "land", Request: req.ID, Outcome: "landed", Landed: req.Heads, Merge: sha(50), Main: true})
		s.tick()
		s.requireState("p1", "landed")
		assert.Equal(t, "landed on main at "+sha(50), s.card("p1").Reason, "one spelling for landing on main")
	})
	t.Run("set after the merge", func(t *testing.T) {
		t.Parallel()
		s := newSim(t)
		s.trialStream("c2", store.StreamLandMain)
		s.mergedOnce("c2")
		s.requireState("p1", "merging")
		s.must("land", store.SetStreamLand{Stream: "c2", Land: store.StreamLandBase})
		p := s.tick()
		assert.False(t, slices.ContainsFunc(p.Edges, func(r EdgeRequest) bool { return r.Kind == "promote" }), "a card on base no longer waits for main")
		assert.Empty(t, s.openJudgements("engine"), "the card on base is asked to land")
		req := s.request("land", "c2")
		assert.Equal(t, []string{"p1"}, req.Cards)
		// LandPass finds every head already on base: landed at base's tip,
		// recorded at the card's own base merge
		s.landWith(req, InboxItem{Kind: "land", Request: req.ID, Outcome: "landed", Landed: req.Heads, Merge: sha(70)})
		s.tick()
		require.Empty(t, s.rejected)
		s.requireState("p1", "landed")
		assert.Equal(t, "landed on base port/c2 at "+sha(50), s.card("p1").Reason, "its own recorded merge, not base's tip")
	})
}

// TestTickFixPath: a read says fix; the producer goes back to ready with
// the finding, is dealt again carrying its head, and a second read says yes.
func TestTickFixPath(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.run(2)
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	s.take("p1.r1.1")
	s.report("p1.r1.1", "fix", sha(1), "the test is wrong")
	s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "ready")
	assert.Equal(t, "the test is wrong", s.card("p1").Finding)
	assert.Equal(t, 1, s.card("p1").Bounces)
	s.tick()
	s.requireState("p1", "working")
	w2 := s.card("p1.w2")
	assert.Equal(t, sha(1), w2.Prior, "the fix continues from the head")
	assert.Equal(t, "the test is wrong", w2.Finding)
	s.take("p1.w2")
	s.report("p1.w2", "ok", sha(2), "fixed")
	s.tick()
	s.take("p1.r2.1")
	s.report("p1.r2.1", "ok", sha(2), "fine")
	s.tick()
	s.requireState("p1", "merging")
}

// toMerging takes p1 of s1 through one work and one ok read to merging,
// with its land request in flight.
func toMerging(s *sim) EdgeRequest {
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.run(2)
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	s.take("p1.r1.1")
	s.report("p1.r1.1", "ok", sha(1), "fine")
	s.run(2)
	return s.request("land", "s1")
}

// TestTickLandJudgementEveryOutcome: anything but landed (intent rule 32)
// is one land judgement per card on the coordinator's row, that tick, with
// the facts and the choices land, fix and retry; nothing moves, nothing is
// blamed, and no new request is asked while it is open. A conflict is the
// card's fix instead (TestTickConflictGoesToFix), and so is a card's own red
// (TestTickOwnRedGoesToFix), unless land_on_shared_red is off, which this
// checks too.

func TestTickLandJudgementEveryOutcome(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"ci_red", "no-ci", "conflict", "merge_refused", "pr_unopenable", "branch_failed", "ci_fault", "missing_head", "head_moved", "hand", "fault"} {
		s := newSim(t)
		first := toMerging(s)
		if outcome == "conflict" || outcome == "ci_red" {
			holdShared(s)
		}
		s.arrive(InboxItem{Kind: "land", Request: first.ID, Outcome: outcome, Reason: "rung 1; base tip " + base + "; failing unit; first failing lines: --- FAIL: TestX"})
		p := s.tick()
		require.Empty(t, s.rejected, outcome)
		s.requireState("p1", "merging")
		j := s.snap().Judgements["land.p1.1"]
		assert.Equal(t, "open", j.State, outcome)
		assert.Contains(t, j.Question, outcome)
		assert.Contains(t, j.Question, "--- FAIL: TestX")
		assert.Contains(t, j.Question, "card p1 (stream s1 onto ")
		assert.Contains(t, j.Question, "head "+first.Heads[0])
		assert.Contains(t, j.Command, "choices: land | fix | retry")
		assert.Empty(t, p.Edges, outcome)
		s.run(3)
		assert.Empty(t, s.inflight, "no request while the judgement is open (%s)", outcome)
		assert.Empty(t, s.openJudgements("engine"), "a judged card is not unlanded (%s)", outcome)
	}
}

// TestTickLandedOnSharedRedRecordsWhy: a landing on the base's own reds
// is landed by the tick with no judgement, the edge's why in the card's
// landed reason.
func TestTickLandedOnSharedRedRecordsWhy(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	req := toMerging(s)
	why := "on the base's own reds (heavy) at base " + base + ": heavy red on the base tip " + base + "; gated " + req.Heads[0]
	s.arrive(InboxItem{Kind: "land", Request: req.ID, Outcome: "landed", Landed: req.Heads, Merge: sha(9), Main: true, Reason: why})
	s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "landed")
	assert.Equal(t, "landed on main at "+sha(9)+": "+why, s.card("p1").Reason)
	assert.Empty(t, s.openJudgements("land"))
}

// TestTickLandAnswers: fix sends the producer to fix with the finding (a
// red: review +1); retry asks a new landing; land records it landed.
func TestTickLandAnswers(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	first := toMerging(s)
	s.arrive(InboxItem{Kind: "land", Request: first.ID, Outcome: "merge_refused", Reason: "failing unit"})
	s.run(2)
	_, ref := s.verb(Request{Actor: "rowan", Judgement: "land.p1.1", Answer: "retry"})
	require.Nil(t, ref)
	s.run(2)
	second := s.request("land", "s1")
	assert.Equal(t, first.Heads, second.Heads, "retry asks the landing again")
	s.arrive(InboxItem{Kind: "land", Request: second.ID, Outcome: "merge_refused", Reason: "failing unit again"})
	s.run(2)
	_, ref = s.verb(Request{Actor: "rowan", Card: "p1", Event: card.Red{Head: sha(1), Reason: "unit fails: fix TestX"}, Judgement: "land.p1.2", Answer: "fix"})
	require.Nil(t, ref)
	s.requireState("p1", "ready")
	assert.True(t, s.card("p1").Red)
	assert.Equal(t, 2, s.card("p1").Review)
	assert.Equal(t, "unit fails: fix TestX", s.card("p1").Finding)
	s.run(2)
	s.requireState("p1.w2", "working")
	assert.Equal(t, "unit fails: fix TestX", s.card("p1.w2").Finding, "the fix attempt carries the finding")

	h := newSim(t)
	req := toMerging(h)
	holdShared(h)
	h.arrive(InboxItem{Kind: "land", Request: req.ID, Outcome: "conflict"})
	h.run(2)
	_, ref = h.verb(Request{Actor: "rowan", Card: "p1", Event: card.Landed{Head: sha(1), Merge: sha(7), Reason: "by hand: merged"}, Judgement: "land.p1.1", Answer: "land"})
	require.Nil(t, ref)
	h.requireState("p1", "landed")
	assert.Equal(t, "landed on main at "+sha(7)+": by hand: merged", h.card("p1").Reason)
}

// TestTickLadderRungs: one head waiting is a request of its own (rung 1);
// at policy's backed_up (2 by default) every waiting head is one request
// (rung 2), and the request names each head's branch and the CI wait.
func TestTickLadderRungs(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 4, "pro")
	s.row("r2", 4, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.producer("p2", "s1", "pro", "a/y")
	s.run(2)
	for i, p := range []string{"p1", "p2"} {
		s.take(p + ".w1")
		s.report(p+".w1", "ok", sha(i+1), "done")
	}
	s.tick()
	for _, p := range []string{"p1", "p2"} {
		s.take(p + ".r1.1")
		s.report(p+".r1.1", "ok", s.card(p).Head, "fine")
	}
	s.run(2)
	req := s.request("land", "s1")
	assert.Equal(t, []string{"p1", "p2"}, req.Cards, "backed up: one request for both")
	assert.Equal(t, []string{"sprint/s1/p1", "sprint/s1/p2"}, req.Branches)
	assert.Equal(t, Engine.Landing.CIWait, req.Wait)
}

// TestTickFaultSpendsNothing: a fault report returns the producer to ready
// with no bounce, and the next deal carries the pushed head.
func TestTickFaultSpendsNothing(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.producer("p1", "s1", "pro", "a/x")
	s.run(2)
	s.take("p1.w1")
	s.report("p1.w1", "fault", "", "exit 137")
	s.requireState("p1", "ready")
	assert.Equal(t, 0, s.card("p1").Bounces)
	s.tick()
	s.requireState("p1.w2", "working")
}

// TestTickFaultedReadIsOwedAgain (defect 58, PR 641 F3): a review whose
// only read faulted is not stuck: the verdict is retry (no ok read, so
// never a yes), the faulted read is not counted, and the next tick deals a
// new read while the producer stays in review.
func TestTickFaultedReadIsOwedAgain(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.tick()
	s.tick()
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1.r1.1", "working")
	s.take("p1.r1.1")
	s.report("p1.r1.1", "fault", "", "exit 137")
	s.tick()
	s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p1", "review")
	var dealt []string
	for _, c := range s.snap().Cards {
		if c.Of == "p1" && c.Kind == "read" && c.State == "working" {
			dealt = append(dealt, c.ID)
		}
	}
	require.Len(t, dealt, 1, "one new read owed and dealt")
	assert.NotEqual(t, "p1.r1.1", dealt[0])
}

// TestTickReadFaultsHold: reads of one review and head that fault the
// faults limit's times running hold the producer with a held judgement
// carrying the newest fault's reason; no further read is dealt (live
// 2026-11-09: one read faulted 378 times on the same missing route, each
// fault owed and dealt again). A fault short of the limit is owed again.
func TestTickReadFaultsHold(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.tick()
	s.tick()
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	limit := Engine.Limits.Faults
	why := card.MissingRoute + " wstring no toolchain on this row"
	for i := 1; i <= limit; i++ {
		id := fmt.Sprintf("p1.r1.%d", i)
		require.Empty(t, s.rejected)
		s.requireState(id, "working")
		s.take(id)
		s.report(id, "fault", "", why)
		s.tick()
	}
	require.Empty(t, s.rejected)
	s.requireState("p1", "waiting")
	assert.Equal(t, fmt.Sprintf("held: reads faulted %d times running at review 1, the limit is %d: %s", limit, limit, why), s.card("p1").Reason)
	require.Equal(t, []string{"held.p1.1"}, s.openJudgements("held"))
	s.run(3)
	s.requireState("p1", "waiting")
	_, dealt := s.snap().Cards[fmt.Sprintf("p1.r1.%d", limit+1)]
	assert.False(t, dealt, "never dealt again by itself")
	rc, ref := s.verb(Request{Actor: "rowan", Judgement: "held.p1.1", Answer: "unhold", Card: "p1", Event: card.UnholdCard{Reason: "route fixed"}})
	require.Nil(t, ref)
	require.True(t, rc.Accepted, rc.Reason)
	s.run(3)
	require.Empty(t, s.rejected)
	s.requireState("p1.w2", "working")
	assert.Empty(t, s.openJudgements("held"), "unheld, it is dealt again as work and not held again")
}

// TestTickBriefJudgementSaysWhatReworkDoes: the same finding twice opens a
// brief judgement while the fix is dealt anyway; its question says that
// rework only closes it (the fix goes ahead on the brief as it is) and how
// to change the brief, so the choice is not mistaken for a move.
func TestTickBriefJudgementSaysWhatReworkDoes(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.stream("s1")
	s.row("r1", 2, "pro")
	s.row("r2", 1, "pro", "heavy")
	s.producer("p1", "s1", "pro", "a/x")
	s.run(2)
	s.take("p1.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.tick()
	s.take("p1.r1.1")
	s.report("p1.r1.1", "fix", sha(1), "the test is wrong")
	s.run(2)
	s.take("p1.w2")
	s.report("p1.w2", "ok", sha(2), "fixed")
	s.tick()
	s.take("p1.r2.1")
	s.report("p1.r2.1", "fix", sha(2), "the test is wrong")
	s.tick()
	require.Empty(t, s.rejected)
	js := s.openJudgements("brief")
	require.Len(t, js, 1)
	j := s.snap().Judgements[js[0]]
	assert.Contains(t, j.Question, "rework closes this and nothing more: the fix is dealt on the brief as it is")
	assert.Contains(t, j.Question, "nova-sprint replace p1 --by <card>")
	assert.Contains(t, j.Command, "choices: rework | drop")
}

// The review of 2026-11-30, two requests on different lanes: on a stream
// landing on main whose base is a trial branch, p1 is on base with its
// promotion in flight (lane main) while p2's land request is in flight
// (lane port/c2). The promotion is due for p1, so stream set --land base
// refuses (PromotionDue). Should the switch land anyway (a writer that
// raced it), p2's landed result lands p2 on the base, the promotion's
// abandoned result (the edge reads the land again) is a land judgement on
// p1 with nothing moved, and the retry lands p1 on the base at its own
// recorded merge, not the base's tip.
func TestTickPromotionInFlightWhenTheStreamLandsOnItsBase(t *testing.T) {
	t.Parallel()
	s := newSim(t)
	s.trialStream("c2", store.StreamLandMain)
	s.row("r1", 2, "pro")
	s.row("r2", 2, "pro", "heavy")
	s.beat("r1", "forgejo,github,none") // their workers hold GH_GATE_TOKEN: a trial stream's forge is github
	s.beat("r2", "forgejo,github,none")
	s.producer("p1", "c2", "pro", "a/x")
	s.producer("p2", "c2", "pro", "b/x")
	s.run(2)
	s.take("p1.w1")
	s.take("p2.w1")
	s.report("p1.w1", "ok", sha(1), "done")
	s.report("p2.w1", "ok", sha(2), "done")
	s.tick()
	s.take("p1.r1.1")
	s.report("p1.r1.1", "ok", sha(1), "fine")
	s.tick()
	s.requireState("p1", "merging")
	s.tick()
	first := s.request("land", "c2")
	require.Equal(t, []string{"p1"}, first.Cards)
	s.take("p2.r1.1")
	s.report("p2.r1.1", "ok", sha(2), "fine")
	s.tick()
	s.requireState("p2", "merging")
	s.landWith(first, InboxItem{Kind: "land", Request: first.ID, Outcome: "landed", Landed: first.Heads, Merge: sha(50)})
	s.tick()
	s.tick()
	prom, land := s.request("promote", "c2"), s.request("land", "c2")
	require.Equal(t, []string{"p1"}, prom.Cards)
	require.Equal(t, []string{"p2"}, land.Cards, "the land and the promote lanes are apart")
	assert.Equal(t, []string{"p1"}, PromotionDue(s.snap(), "c2"), "the switch is refused while p1's promotion is in flight")

	s.must("land", store.SetStreamLand{Stream: "c2", Land: store.StreamLandBase}) // a raced writer
	s.landWith(land, InboxItem{Kind: "land", Request: land.ID, Outcome: "landed", Landed: land.Heads, Merge: sha(60)})
	s.landWith(prom, InboxItem{Kind: "land", Request: prom.ID, Outcome: "abandoned", Reason: "stream c2 now lands on its base"})
	s.tick()
	require.Empty(t, s.rejected)
	s.requireState("p2", "landed")
	assert.Equal(t, "landed on base port/c2 at "+sha(60), s.card("p2").Reason)
	s.requireState("p1", "merging")
	require.Equal(t, []string{"land.p1.1"}, s.openJudgements("land"), "the abandoned promotion is a judgement")
	_, ref := s.verb(Request{Actor: "rowan", Judgement: "land.p1.1", Answer: "retry"})
	require.Nil(t, ref)
	p := s.tick()
	assert.False(t, slices.ContainsFunc(p.Edges, func(r EdgeRequest) bool { return r.Kind == "promote" }), "no promotion after the switch")
	again := s.request("land", "c2")
	require.Equal(t, []string{"p1"}, again.Cards)
	s.landWith(again, InboxItem{Kind: "land", Request: again.ID, Outcome: "landed", Landed: again.Heads, Merge: sha(80)})
	s.tick()
	s.requireState("p1", "landed")
	assert.Equal(t, "landed on base port/c2 at "+sha(50), s.card("p1").Reason, "its own merge, not base's tip")
}
