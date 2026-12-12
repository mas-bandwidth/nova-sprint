package verbs

import (
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// merging2 is p2 merging at its read-ok head, its read consumer gone.
func merging2(s *store.Snapshot) {
	setCard("p2", func(c *store.Card) { c.State = "merging" })(s)
	delete(s.Cards, "p2.r1")
}

func landJudged2(s *store.Snapshot) {
	merging2(s)
	withJudgement("land.p2.1", "land", "land", "p2", "land | fix | retry")(s)
}

// land merges the card's own head by hand and records it landed with the
// merge sha and the reason, in one op (intent rule 32).
func TestLandByHand(t *testing.T) {
	t.Parallel()
	s := sprint()
	merging2(&s)
	w := worldFrom(t, s)
	merge := strings.Repeat("e", 40)
	want(t, w.do("carol", "land", "p2", "--reason", "red is a flake"), 0, "LANDED p2 head="+head+" merge="+merge+" by hand", "next: "+waitNext)
	if got := w.lander.landed; len(got) != 1 || got[0] != "sprint/s/p2@"+head {
		t.Fatalf("landed %v", got)
	}
	if c := w.snap(t).Cards["p2"]; c.State != "landed" || !strings.Contains(c.Reason, merge) || !strings.Contains(c.Reason, "by hand: red is a flake") {
		t.Fatalf("p2 %+v", c)
	}
}

// Landed means on main: a hand merge onto a base that is not main records
// the card on base (merging); a second land refuses until the base is on
// main, then records it landed with no second merge.
func TestLandByHandOffMain(t *testing.T) {
	t.Parallel()
	s := sprint()
	landJudged2(&s)
	w := worldFrom(t, s)
	w.lander.offMain = true
	merge := strings.Repeat("e", 40)
	want(t, w.do("carol", "land", "p2", "--reason", "looked"), 0, "ON BASE p2 head="+head+" merge="+merge)
	snap := w.snap(t)
	if c := snap.Cards["p2"]; c.State != "merging" || !strings.HasPrefix(c.Reason, store.OnBaseReason(snap.Streams["s"].Base, merge)) {
		t.Fatalf("p2 %+v", c)
	}
	if j := snap.Judgements["land.p2.1"]; j.State == "open" || j.Answer != "land" {
		t.Fatalf("judgement %+v", j)
	}
	want(t, w.do("carol", "land", "p2", "--reason", "again"), 1, "not on main yet", "into main")
	w.lander.offMain = false
	want(t, w.do("carol", "land", "p2", "--reason", "promoted"), 0, "LANDED p2 head="+head+" merge="+merge)
	if c := w.snap(t).Cards["p2"]; c.State != "landed" || !strings.HasPrefix(c.Reason, store.LandedReason) {
		t.Fatalf("p2 %+v", c)
	}
	if got := w.lander.landed; len(got) != 1 {
		t.Fatalf("merged %v, want one merge", got)
	}
}

func TestLandRefusals(t *testing.T) {
	t.Parallel()
	land := []string{"land", "p2", "--reason", "r"}
	runCases(t, []tcase{
		{name: "no reason", as: "carol", snap: merging2, args: []string{"land", "p2"}, exit: 1, want: []string{"needs its reason", "--reason"}},
		{name: "a worker", as: "alice", snap: merging2, args: land, exit: 1, want: []string{"land is the coordinator's"}},
		{name: "not merging", as: "carol", args: land, exit: 1, want: []string{"p2 is review", "nova-sprint show p2"}},
		{name: "a consumer", as: "carol", args: []string{"land", "p1.w1", "--reason", "r"}, exit: 1, want: []string{"no producer p1.w1"}},
		{name: "another head", as: "carol", snap: merging2, args: []string{"land", "p2", "--reason", "r", "--head", base}, exit: 1,
			want: []string{"p2's finished head is " + head}},
		{name: "the merge fails", as: "carol", snap: merging2, args: land, exit: 2,
			prep: func(_ *testing.T, w *world) { w.lander.landErr = errBroken }, want: []string{"the hand landing of p2 failed"}},
		{name: "no landing edge", as: "carol", snap: merging2, args: land, exit: 2,
			prep: func(_ *testing.T, w *world) { w.e.Lander = nil }, want: []string{"the landing edge is not configured"}},
	})
}

// A land judgement's three answers: land is the hand merge, fix sends the
// producer back to work (ready, red, review one up) with the reason as its
// finding, retry is a new landing
// request (the card stays merging; the next tick asks).
func TestJudgeLandAnswers(t *testing.T) {
	t.Parallel()
	cases := []struct{ choice, state string }{{"land", "landed"}, {"fix", "ready"}, {"retry", "merging"}}
	for _, c := range cases {
		t.Run(c.choice, func(t *testing.T) {
			s := sprint()
			landJudged2(&s)
			w := worldFrom(t, s)
			want(t, w.do("carol", "judge", "land.p2.1", c.choice, "--reason", "looked at the log"), 0, "land.p2.1")
			snap := w.snap(t)
			p := snap.Cards["p2"]
			if p.State != c.state || (c.choice == "fix") != (p.Red && p.Finding == "looked at the log" && p.Review == 2) {
				t.Fatalf("p2 is %s, want %s: %+v", p.State, c.state, p)
			}
			if j := snap.Judgements["land.p2.1"]; j.State == "open" || j.Answer != c.choice {
				t.Fatalf("judgement %+v", j)
			}
			if (c.choice == "land") != (len(w.lander.landed) == 1) {
				t.Fatalf("landed %v for %s", w.lander.landed, c.choice)
			}
		})
	}
}

// stream add creates sprint-group/<stream> at the base tip for a stream
// that lands through a forge, and refuses, naming the fix, when it cannot.
func TestStreamAddCreatesTheGroupBranch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--forge", "github"), 0, "STREAM t")
	if got := w.lander.created; len(got) != 1 || got[0] != "t@"+base {
		t.Fatalf("created %v", got)
	}
	w = newWorld(t)
	w.lander.heads = map[string]string{"refs/heads/sprint-group/t": base}
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--forge", "github"), 0, "STREAM t")
	if len(w.lander.created) != 0 {
		t.Fatalf("created %v over an existing group branch", w.lander.created)
	}
	w = newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--mode", "hand", "--forge", "none"), 0, "STREAM t")
	if len(w.lander.created) != 0 {
		t.Fatalf("created %v for a hand stream", w.lander.created)
	}
	add := []string{"stream", "add", "t", "--repo", "o/r", "--forge", "github"}
	runCases(t, []tcase{
		{name: "a blocking branch", as: "carol", args: add, exit: 1, prep: func(_ *testing.T, w *world) {
			w.lander.heads = map[string]string{"refs/heads/sprint-group": base}
		}, want: []string{"branch sprint-group at o/r keeps the group branch sprint-group/t from being created", "rename or delete sprint-group"}},
		{name: "a name git refuses", as: "carol", args: []string{"stream", "add", "t.lock", "--repo", "o/r", "--forge", "github"}, exit: 1,
			want: []string{"cannot be created"}},
		{name: "heads unreadable", as: "carol", args: add, exit: 2, prep: func(_ *testing.T, w *world) { w.lander.headErr = errBroken },
			want: []string{"listing o/r's branches failed"}},
		{name: "creation fails", as: "carol", args: add, exit: 2, prep: func(_ *testing.T, w *world) { w.lander.createErr = errBroken },
			want: []string{"creating sprint-group/t at o/r failed", "push access"}},
	})
}

// stream set admits the stream it makes as stream add does: a forge given
// to a stream creates its group branch, and a branch that blocks it
// refuses with nothing written.
func TestStreamSetAdmitsAsAddDoes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "set", "s", "--forge", "github"), 0, "STREAM s mode=auto forge=github applied")
	if got := w.lander.created; len(got) != 1 || got[0] != "s@"+base {
		t.Fatalf("created %v", got)
	}
	w = newWorld(t)
	w.lander.heads = map[string]string{"refs/heads/sprint-group": base}
	want(t, w.do("carol", "stream", "set", "s", "--forge", "github"), 1, "keeps the group branch sprint-group/s from being created")
	if s := w.snap(t).Streams["s"]; s.Forge != "" {
		t.Fatalf("a refused set wrote the forge: %+v", s)
	}
}

// A stream that lands on its base (--land base, a trial branch such as
// port/c2 that never merges into main; Emma, 2026-11-30): stream add and
// stream set write it, a bad value is refused, and a hand landing records
// the card landed on the base at once, never on base waiting for main.
func TestStreamLandsOnItsBase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--forge", "github", "--land", "base"), 0, "STREAM t repo=o/r base=main mode=auto forge=github land=base applied at seq")
	if s := w.snap(t).Streams["t"]; s.Land != store.StreamLandBase {
		t.Fatalf("stream %+v", s)
	}
	want(t, w.do("carol", "stream", "set", "t", "--land", "main"), 0, "STREAM t mode=auto forge=github applied at seq")
	if s := w.snap(t).Streams["t"]; s.Land != store.StreamLandMain {
		t.Fatalf("stream %+v", s)
	}
	want(t, w.do("carol", "stream", "set", "t", "--land", "main"), 0, "unchanged")
	want(t, w.do("carol", "stream", "set", "t", "--land", "dev"), 2, "--land is main", "or base")

	s := sprint()
	landJudged2(&s)
	w = worldFrom(t, s)
	w.lander.offMain = true
	want(t, w.do("carol", "stream", "set", "s", "--land", "base"), 0, "land=base applied")
	merge := strings.Repeat("e", 40)
	want(t, w.do("carol", "land", "p2", "--reason", "looked"), 0, "LANDED p2 head="+head+" merge="+merge+" on "+w.snap(t).Streams["s"].Base+" by hand")
	snap := w.snap(t)
	if c := snap.Cards["p2"]; c.State != "landed" || c.Reason != store.LandedOnBaseReason+snap.Streams["s"].Base+" at "+merge+": by hand: looked" {
		t.Fatalf("p2 %+v", c)
	}
	if j := snap.Judgements["land.p2.1"]; j.State == "open" || j.Answer != "land" {
		t.Fatalf("judgement %+v", j)
	}
}

// onBase2 is p2 merging on base (its base merge recorded) with its land
// judgement open: a promotion that did not land it.
func onBase2(s *store.Snapshot) {
	landJudged2(s)
	setCard("p2", func(c *store.Card) { c.Reason = store.OnBaseReason(s.Streams["s"].Base, strings.Repeat("e", 40)) })(s)
}

// A card on base waiting for main: stream set --land base is refused while
// its promotion is in flight or due (no land judgement on it), and taken
// once a judgement stops it (the review of 2026-11-30, item 1).
func TestLandBaseRefusedWhilePromotionDue(t *testing.T) {
	t.Parallel()
	s := sprint()
	landJudged2(&s)
	w := worldFrom(t, s)
	w.lander.offMain = true
	want(t, w.do("carol", "land", "p2", "--reason", "looked"), 0, "ON BASE p2")
	want(t, w.do("carol", "stream", "set", "s", "--land", "base"), 1, "promotion to main in flight or due for p2", "set --land base again")
	if got := w.snap(t).Streams["s"].Land; got != store.StreamLandMain {
		t.Fatalf("a refused switch wrote land %q", got)
	}
	w = worldFrom(t, func() store.Snapshot { s := sprint(); onBase2(&s); return s }())
	want(t, w.do("carol", "stream", "set", "s", "--land", "base"), 0, "land=base applied")
}

// A card on base when its stream is set to land on its base: a hand
// landing checks its recorded merge on the base the stream has now and
// records it landed there with no second merge; a merge on main is landed
// on main, the one spelling (items 2 and 5).
func TestLandOnBaseAfterTheSwitch(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("e", 40)
	for _, c := range []struct {
		name             string
		offMain, offBase bool
		exit             int
		want             []string
		reason           string
	}{
		{"off main", true, false, 0, []string{"LANDED p2 head=" + head + " merge=" + merge + " on port/c2 by hand"}, store.LandedOnBaseReason + "port/c2 at " + merge},
		{"merge not on base", true, true, 1, []string{"recorded merge " + merge + " is not on", "fix"}, ""},
		{"on main", false, false, 0, []string{"LANDED p2 head=" + head + " merge=" + merge + " on main by hand"}, store.LandedReason},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := sprint()
			onBase2(&s)
			s.Streams["s"] = func() store.Stream { x := s.Streams["s"]; x.Base, x.Land = "port/c2", store.StreamLandBase; return x }()
			w := worldFrom(t, s)
			w.lander.offMain, w.lander.offBase = c.offMain, c.offBase
			want(t, w.do("carol", "land", "p2", "--reason", "a trial base"), c.exit, c.want...)
			got := w.snap(t).Cards["p2"]
			if c.exit == 0 && (got.State != "landed" || !strings.HasPrefix(got.Reason, c.reason)) {
				t.Fatalf("p2 %+v", got)
			}
			if c.exit != 0 && got.State != "merging" {
				t.Fatalf("a refused landing moved p2: %+v", got)
			}
			if len(w.lander.landed) != 0 {
				t.Fatalf("merged %v, want no second merge", w.lander.landed)
			}
		})
	}
}

// --land base --base port/new with a card recorded on the old base is
// refused: a hand landing would record it landed on a base it was never
// merged onto (the review of 2026-11-30, item 2).
func TestLandBaseNewBaseRefusedWhileCardsOnTheOldOne(t *testing.T) {
	t.Parallel()
	s := sprint()
	onBase2(&s)
	w := worldFrom(t, s)
	want(t, w.do("carol", "stream", "set", "s", "--land", "base", "--base", "port/new"), 1, "has cards recorded on main (p2)", "then set the base again")
	if st := w.snap(t).Streams["s"]; st.Base != "main" || st.Land != store.StreamLandMain {
		t.Fatalf("a refused set wrote %+v", st)
	}
	want(t, w.do("carol", "stream", "set", "s", "--land", "base"), 0, "land=base applied")
	want(t, w.do("carol", "stream", "set", "s", "--base", "port/new"), 1, "has cards recorded on main (p2)")
	// the stream's base is main, the repository's default branch: landed on
	// main, the automatic landing's spelling (item 5)
	want(t, w.do("carol", "land", "p2", "--reason", "on the old base"), 0, "LANDED p2", "on main by hand")
	if c := w.snap(t).Cards["p2"]; c.State != "landed" || !strings.HasPrefix(c.Reason, store.LandedReason+" at ") {
		t.Fatalf("p2 %+v", c)
	}
}
