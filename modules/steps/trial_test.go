package steps

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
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

// TestTrialWithdrawScoresAStartedAttempt: a trial's taken work consumer
// past its deadline (late) is never given back free: it is scored a fail,
// done with result fail and the withdraw's note, one bounce spent, the
// producer back for its next attempt. Reversed: an ordinary stream's is
// withdrawn (failed, no bounce).
func TestTrialWithdrawScoresAStartedAttempt(t *testing.T) {
	t.Parallel()
	for _, trial := range []bool{true, false} {
		s := newSim(t)
		s.stream("s1")
		if trial {
			s.must("trial", store.SetStreamIsolation{Stream: "s1", Isolation: store.StreamTrial})
		}
		s.row("r1", 1, "pro")
		w := s.roster.Workers["r1"]
		w.OS = "linux"
		s.roster.Workers["r1"] = w
		s.must("add", store.PutCard{ID: "p1", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nBASE: " + strings.Repeat("a", 40) + "\n\ndo p1"})
		s.tick()
		s.tick()
		s.requireState("p1.w1", "working")
		s.ack("p1.w1")
		if trial {
			startTrial_internal(s, "p1.w1")
		}
		s.fold()
		dealt := s.v.TakenAt["p1.w1"]
		s.now = dealt.Add(seconds(Engine.Timeouts.ReadyTake + Engine.Timeouts.Consumer["pro"]))
		s.tick()
		c, p := s.card("p1.w1"), s.card("p1")
		if trial {
			assert.Equal(t, "done", c.State)
			assert.Equal(t, "fail", c.Result)
			assert.True(t, strings.HasPrefix(c.Reason, card.TrialWithdrawnPrefix), c.Reason)
			assert.Equal(t, 1, p.Bounces, "a withdrawn attempt counts as one")
		} else {
			assert.Equal(t, "fail", c.State)
			assert.Equal(t, 0, p.Bounces)
		}
		s.requireState("p1", "ready")
	}
}

// trialSim_internal is a sim with trial stream s1 (or an ordinary one), a
// Linux bench row r1 of width w, and producer p1 pinned to its base,
// dealt and taken.
func trialSim_internal(t *testing.T, trial bool, w int) *sim {
	t.Helper()
	s := newSim(t)
	s.stream("s1")
	if trial {
		s.must("trial", store.SetStreamIsolation{Stream: "s1", Isolation: store.StreamTrial})
	}
	s.row("r1", w, "pro")
	r := s.roster.Workers["r1"]
	r.OS = "linux"
	s.roster.Workers["r1"] = r
	s.must("add", store.PutCard{ID: "p1", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nBASE: " + strings.Repeat("a", 40) + "\n\ndo p1"})
	s.tick()
	s.tick()
	s.requireState("p1.w1", "working")
	s.ack("p1.w1")
	return s
}

// startTrial_internal is the worker's nova-sprint trial start of c.
func startTrial_internal(s *sim, c string) {
	snap := s.snap()
	s.apply("trial-start", []store.Expect{store.CardGen{Card: c, Gen: snap.Cards[c].Gen}}, store.SetCursor{Name: TrialStartCursor(snap.Epoch, c), Seq: max(snap.Seq, 1)})
	s.fold()
}

// Fifth review, finding 2, end to end: a trial attempt started on r1, its
// worker restarting (its row unhooked), survives the run's tick in r1's
// hand, and when the worker hooks in again its report scores the head it
// collected. Reversed: an attempt not yet started goes back on the unhook's
// tick with nothing spent; a started one on a row gone down is scored a
// fail, its note naming the row and no "dealt again".
func TestTrialUnhookKeepsAStartedAttempt(t *testing.T) {
	t.Parallel()
	s := trialSim_internal(t, true, 1)
	startTrial_internal(s, "p1.w1")
	s.must("unhook", store.PutRow{Name: "r1"})
	s.fold()
	s.tick()
	if c := s.card("p1.w1"); c.State != "working" || c.Holder != "r1" {
		t.Fatalf("the unhook's tick took the started attempt: %+v", c)
	}
	s.must("hook", store.PutRow{Name: "r1", Session: "hook-r1-2", Role: "worker"})
	s.fold()
	s.report("p1.w1", "ok", strings.Repeat("c", 40), "trial: DONE-WHENs green; referee green")
	s.fold()
	if c := s.card("p1.w1"); c.Result != "ok" {
		t.Fatalf("the restarted worker's report: %+v, want its collected head scored ok", c)
	}
	// reversed: not started, the unhook's tick gives it back, nothing spent
	u := trialSim_internal(t, true, 1)
	u.must("unhook", store.PutRow{Name: "r1"})
	u.fold()
	u.tick()
	if c, p := u.card("p1.w1"), u.card("p1"); c.State == "working" || c.Result != "" || p.Bounces != 0 {
		t.Fatalf("an unstarted attempt on an unhooked row: %+v, producer bounces %d: want given back free", c, p.Bounces)
	}
	// a started one on a row gone down: scored a fail
	d := trialSim_internal(t, true, 1)
	startTrial_internal(d, "p1.w1")
	d.must("down", store.SetRowState{Row: "r1", State: "down"})
	d.fold()
	d.tick()
	c := d.card("p1.w1")
	if c.Result != "fail" || !strings.HasPrefix(c.Reason, card.TrialWithdrawnPrefix+" its row r1") || strings.Contains(c.Reason, "dealt again") || strings.Contains(c.Reason, "released") {
		t.Fatalf("a started attempt on a row gone down: %+v, want a scored fail naming the row", c)
	}
}

// Fifth review, 7: a started trial attempt is never preempted: a blocker
// waits (or takes another row). Reversed: an ordinary stream's youngest
// working consumer is preempted.
func TestTrialNeverPreempted(t *testing.T) {
	t.Parallel()
	for _, trial := range []bool{true, false} {
		s := trialSim_internal(t, trial, 1)
		if trial {
			startTrial_internal(s, "p1.w1")
		}
		s.must("add", store.PutCard{ID: "b", Kind: "producer", Stream: "s1", Tier: "pro", Brief: "tier: pro\nBASE: " + strings.Repeat("a", 40) + "\n\ndo b"})
		s.must("priority", store.SetCardPriority{Card: "b", Priority: "blocker"})
		s.tick()
		s.tick()
		preempted := s.state("p1.w1") == "fail" && strings.Contains(s.card("p1.w1").Reason, "preempted")
		if preempted == trial {
			t.Fatalf("trial %v: p1.w1 %+v: preempted %v", trial, s.card("p1.w1"), preempted)
		}
	}
}

// Fifth review, 8: a trial card's attempts are each scored: a fail that
// repeats the previous one's line (or refutes the brief) leaves the
// producer ready for its next attempt, never held. Reversed: an ordinary
// card's repeat is held.
func TestTrialRepeatedFailNotHeld(t *testing.T) {
	t.Parallel()
	for _, trial := range []bool{true, false} {
		s := trialSim_internal(t, trial, 1)
		for attempt := 1; attempt <= 2; attempt++ {
			id := fmt.Sprintf("p1.w%d", attempt)
			if attempt > 1 {
				s.tick()
				s.tick()
				s.requireState(id, "working")
				s.ack(id)
			}
			if trial {
				startTrial_internal(s, id)
			}
			s.report(id, "fail", strings.Repeat(fmt.Sprint(attempt), 40), "tests red: TestSlot3 failed")
			s.fold()
		}
		p := s.card("p1")
		held := p.State == "waiting" && strings.HasPrefix(p.Reason, card.HeldPrefix)
		if held == trial {
			t.Fatalf("trial %v: producer %s %q after a repeated fail: held %v", trial, p.State, p.Reason, held)
		}
	}
}

// Sixth review, finding 3: a give-back of a trial attempt planned before its
// start (its trial-start cursor unwritten) carries a fence on the cursor's
// absence, so committed after the worker writes the start it is refused:
// never a free re-deal of an attempt whose run is going on. Reversed:
// committed before the start, it is taken.
func TestTrialGiveBackFencedOnTheStart(t *testing.T) {
	t.Parallel()
	for _, startBetween := range []bool{true, false} {
		s := trialSim_internal(t, true, 1)
		snap := s.snap()
		c, p := snap.Cards["p1.w1"], snap.Cards["p1"]
		var cons []card.Card
		for _, x := range snap.Cards {
			if x.Of == "p1" {
				cons = append(cons, card.FromStore(x))
			}
		}
		plan, ref := card.MoveConsumer(card.FromStore(c), card.FromStore(p), cons, s.cardRow(snap.Rows["r1"]),
			card.Withdraw{Reason: card.ReleasedPrefix + "the bench is going away", Stream: card.StreamFromStore(snap.Streams["s1"]), Unstarted: TrialStartCursor(snap.Epoch, "p1.w1")})
		if ref != nil {
			t.Fatal(ref)
		}
		if startBetween {
			startTrial_internal(s, "p1.w1")
		}
		r := s.apply("release", plan.Expect, plan.Writes...)
		if r.Accepted == startBetween {
			t.Fatalf("start between the plan and its commit %v: accepted %v (%s)", startBetween, r.Accepted, r.Reason)
		}
		if startBetween && !strings.Contains(r.Reason, "trial-start:") {
			t.Fatalf("the refusal %q does not name the start", r.Reason)
		}
	}
}

// Sixth review: the escalation and Refuted exemptions. A trial producer's
// desired tier stays its own however many bounces; an ordinary one's
// escalates. A trial attempt's fail that refutes the brief is its score:
// the producer goes on to its next attempt, never held; an ordinary one's
// is held.
func TestTrialNoEscalationNoRefutedHold(t *testing.T) {
	t.Parallel()
	for _, trial := range []bool{true, false} {
		s := trialSim_internal(t, trial, 1)
		if trial {
			startTrial_internal(s, "p1.w1")
		}
		s.report("p1.w1", "fail", strings.Repeat("1", 40), "refuted: the red test passes at the base")
		s.fold()
		p := s.card("p1")
		held := p.State == "waiting" && strings.HasPrefix(p.Reason, card.HeldPrefix)
		if held == trial {
			t.Fatalf("trial %v: a refuted fail left the producer %s %q", trial, p.State, p.Reason)
		}
		s.row("r2", 1, "frontier") // a higher tier to escalate to
		s.fold()
		tk := newTick(s.v, s.inputs())
		tk.lim = Engine.Limits
		c := s.card("p1")
		c.Bounces = 99
		if got, base := tk.desired(c, "work"), tierIndex(c.Tier); (got == base) != trial {
			t.Fatalf("trial %v: desired rank %d at 99 bounces (its tier's %d)", trial, got, base)
		}
	}
}
