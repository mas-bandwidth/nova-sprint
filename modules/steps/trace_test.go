package steps

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The trace walk: the Go steps driving one of tla/Steps.tla's scenarios on
// store.Fake, each step one of the model's actions (Snap, Tick, Take, Report,
// an environment move, an edge result), each recorded with the model's
// variables projected from the code's state (trace.go). tla/check-trace.sh
// runs TLC on the records: a trace the model refuses names the first record
// it cannot take. TestTraceWalk runs the walk for depth; TestTraceFixtures
// writes the fixed seed set CI checks (NOVA_TRACES=<dir>).

// modelDefaults sets the engine's escalation to the model's (EscalateAfter
// 1: the model bounds bounces at MaxBounce, so it escalates after one) for
// the test and restores it after; the trace tests are the only ones that
// write it, and they are serial: a serial top-level test ends before any
// parallel one starts.
func modelDefaults(t *testing.T) {
	was := Engine.Limits.EscalateAfter
	Engine.Limits.EscalateAfter = 1
	t.Cleanup(func() { Engine.Limits.EscalateAfter = was })
}

// TraceVerb runs one nova-sprint command line as actor on st, the verbs
// layer for real, and is its exit and output (set by traceverbs_test.go,
// package steps_test: the verbs import steps, so only the external test
// package reaches them). The landbase walk drives stream set --land and
// land through it.
var TraceVerb func(st store.Store, now time.Time, l TraceLander, actor string, args ...string) (int, string)

// TraceLander is the git edge's answers to a hand landing in the walk:
// the merge a landing makes, and whether a sha is on main (the model's
// HandOnMain); a merge recorded on base is on it (the walk moves no base).
type TraceLander struct {
	Merge  string
	OnMain func(stream, sha string) bool
}

// traceScenarios are the model's five, with the constants its cfgs carry.
var traceScenarios = map[string]struct {
	budget, pack int
}{"pre": {2, 2}, "deal": {2, 2}, "land": {2, 2}, "landbase": {2, 2}, "burst": {1, 1}}

// traceWalk is one scenario's world and its trace.
type traceWalk struct {
	*sim
	scen     string
	sc       TraceScenario
	rng      *rand.Rand
	records  []string
	stamp    map[string]int
	reqID    map[string]string
	phase    string   // idle or snapped
	pref     string   // the asker's preferred row, "" for failed
	offered  []string // every row the last tick's rows questions offered, as <<producer, kind, row>>
	raced    bool     // a move came after the fold
	truth    *View    // the store as it is, for the records; the tick's view (w.v) is folded only at Snap
	tcursor  int64
	landing  string // the producer the walk's hand landing is of
	counting bool   // picks count toward the depth: a producer is not final
	picked   int
	legal    int
}

// traceAsker answers as the model's oracle: every question in domain from
// the engine's own defaults (so the steps use the version's answers, never a
// miss), rows as the walk prefers, or failed.
type traceAsker struct{ w *traceWalk }

func (a traceAsker) Ask(q Questions) Answers {
	w := a.w
	out := Answers{Version: 1, Order: map[string][]any{}, Rows: map[string][]string{}, Reads: map[string]int{}, Verdict: map[string]string{},
		Width: map[string]WidthAnswer{}, Landing: map[string]LandingAnswer{}, Failed: map[string]string{}, Models: benchModels()}
	for _, c := range q.Order {
		out.Order[c.ID] = []any{} // id order, as the model
	}
	for _, c := range q.Reads {
		out.Reads[c.ID] = 1
	}
	for _, v := range q.Verdict {
		// the model's Verdict: fix on a fix read, else yes on an ok read, else retry
		said := func(res string) bool {
			return slices.ContainsFunc(v.Reads, func(r ReadFacts) bool { return r.Result == res })
		}
		switch {
		case said("fix"):
			out.Verdict[v.Card.ID] = "fix"
		case said("ok"):
			out.Verdict[v.Card.ID] = "yes"
		default:
			out.Verdict[v.Card.ID] = "retry"
		}
	}
	for _, r := range q.Width {
		out.Width[r.Name] = WidthAnswer{Work: r.Width}
	}
	for _, s := range q.Landing {
		// above the scenario's producers: the model's requests are rung 1's
		out.Landing[s.Name] = LandingAnswer{BackedUp: 1000, Flowing: 1, CIWait: 600}
	}
	w.offered = nil
	for _, r := range q.Rows {
		for _, c := range r.Candidates { // the model's OfferedTo: policy is offered the deal's own list
			w.offered = append(w.offered, fmt.Sprintf("<<%q, %q, %q>>", r.Card.ID, r.Kind, c.Name))
		}
		if w.pref == "" {
			out.Failed["rows"] = "the walk's policy failed"
		} else {
			out.Rows[r.Card.ID] = []string{w.pref}
		}
	}
	day := 86400
	out.Limits = &Limits{Bounces: 100, Faults: 100, SameFinding: 10, ReportsPerTick: 10000, RouteRestWindow: 100, RouteRestAfter: 100,
		EscalateAfter: 1, FrontierAfter: 100, FlapLimit: 100, Budget: traceScenarios[w.scen].budget, Pack: traceScenarios[w.scen].pack}
	out.Timeouts = &Timeouts{RowSilentGone: day, RowSilentWithdraw: day, LandingStall: day, Judgement: day, RouteRestFor: day, ReadyNag: day, ReadyTake: day, BaseRegate: []int{day}}
	return out
}

func newTraceWalk(t *testing.T, scen string, seed int64) *traceWalk {
	w := &traceWalk{sim: newSim(t), scen: scen, sc: TraceScenario{Tiers: []string{"pro", "heavy"}}, rng: rand.New(rand.NewSource(seed)),
		stamp: map[string]int{}, reqID: map[string]string{}, phase: "idle"}
	w.ask = traceAsker{w}
	landLike := scen == "land" || scen == "landbase" || scen == "burst"
	w.stream("s1")
	w.stream("s2")
	if landLike {
		s2 := w.snap().Streams["s2"]
		s2.Base = "sprint/s2"
		w.must("s2 base", store.PutStream{Name: s2.Name, Repo: s2.Repo, Base: s2.Base, Pos: s2.Pos})
	}
	w.row("r1", 1, "pro")
	if scen == "landbase" { // r1 is the coordinator too: the walk drives its verbs (TraceVerb)
		w.must("coordinator", store.PutRow{Name: "r1", Session: "hook-r1", Role: "coordinator"})
	}
	w.row("r2", 2, "pro", "heavy")
	qStream, qPath := "s1", "a/z"
	if landLike {
		qStream = "s2"
	} else if scen == "deal" {
		qPath = "a/x"
	}
	w.producer("p", "s1", "pro", "a/x", "a/*") // in deal q names p's file too: both start
	q := store.PutCard{ID: "q", Kind: "producer", Stream: qStream, Tier: "pro", Brief: "do q", Paths: []string{qPath, "a/*"}}
	if landLike {
		q.After = []string{"p"}
	} else if scen == "deal" {
		q.Brief += "\n" + card.AIField + ": r2" // the model's Pin: q's work on r2 alone, though r1 serves its tier
	}
	w.must("add", q)
	if !landLike {
		b := store.PutCard{ID: "b", Kind: "producer", Stream: "s2", Tier: "pro", Brief: "do b", Paths: []string{"a/y"}}
		if scen == "deal" {
			b.Tier, b.Needs = "heavy", []string{"p"}
		} else {
			b.Priority = "blocker"
		}
		w.must("add", b)
	}
	if landLike { // p and q merging at head 1, author r1, review 1
		for _, id := range []string{"p", "q"} {
			w.must("merging", store.SetCardState{Card: id, State: "merging"}, store.SetCardHead{Card: id, Head: Sha(1)},
				store.SetCardAuthor{Card: id, Author: "r1"}, store.SetCardAttempt{Card: id, Attempt: 1}, store.SetCardReview{Card: id})
		}
	}
	if scen == "pre" {
		w.must("r1 down", store.SetRowState{Row: "r1", State: "down"})
		w.must("s2 held", store.SetStreamHeld{Stream: "s2", Held: true})
	}
	w.fold()
	w.sc.Gen0 = map[string]int{}
	for n, r := range w.v.Rows {
		w.sc.Gen0[n] = r.Gen
	}
	w.record("Init", nil)
	return w
}

// truthView is the store as it is now, folded from every event (the tick's
// own view, w.v, stays as the last Snap left it, so a tick plans on a stale
// view exactly as the model's does).
func (w *traceWalk) truthView() *View {
	w.t.Helper()
	if w.truth == nil {
		w.truth = Build(store.Snapshot{Epoch: 1, Streams: map[string]store.Stream{}, Cards: map[string]store.Card{}, Rows: map[string]store.Row{}, Judgements: map[string]store.Judgement{}}, t0)
	}
	for {
		es, err := w.f.Events(w.t.Context(), w.tcursor, 0)
		require.NoError(w.t, err)
		if len(es) == 0 {
			return w.truth
		}
		w.truth.Fold(es)
		w.tcursor = es[len(es)-1].Seq
	}
}

// record appends one record: the action, its arguments and the model's
// variables projected from the store as the fake holds it now.
func (w *traceWalk) record(action string, args []string) {
	w.t.Helper()
	v := w.truthView()
	fields := []string{fmt.Sprintf("i |-> %d", len(w.records)+1), fmt.Sprintf("action |-> %q", action)}
	fields = append(fields, args...)
	fields = append(fields, StoreTLA(v, w.sc), "inbox |-> "+InboxTLA(w.inbox, w.stamp, w.reqID),
		"inflight |-> "+InflightTLA(w.inflight, w.reqID, w.sent), "js |-> "+JudgementsTLA(v, w.sc), "bus |-> "+w.busTLA(), "admitted |-> "+w.admTLA())
	w.records = append(w.records, "["+strings.Join(fields, ", ")+"]")
}

// asked says whether a question has subjects now (the model's Asked): a
// ready producer, a read owed.
func (w *traceWalk) asked() bool {
	for _, c := range w.v.Cards {
		if isConsumer(c) {
			continue
		}
		if c.State == "ready" && c.Kind == "producer" {
			return true
		}
		if c.State == "review" {
			owed := true
			for _, r := range w.v.Consumers(c.ID) {
				if r.Kind == "read" && r.Review == c.Review && r.State != "fail" {
					owed = false
				}
			}
			if owed {
				return true
			}
		}
	}
	return false
}

// step takes one model action at random: in idle Snap or a take; in snapped
// Tick; reports, environment moves and edge results in either phase. Picks
// count toward the depth only while a producer is not final (the scenario's
// world is three cards; once every one has landed nothing is legal but the
// tick).
func (w *traceWalk) step() {
	w.t.Helper()
	w.counting = false
	for _, c := range w.v.Cards {
		if !isConsumer(c) && c.State != "landed" && c.State != "fail" {
			w.counting = true
		}
	}
	var moves []func()
	if w.phase == "idle" {
		moves = append(moves, w.snapAction, w.snapAction)
	} else {
		moves = append(moves, w.tickOnce, w.tickOnce)
	}
	blind := w.rng.Intn(4) == 0 // one pick in four is blind, so refusals are met too
	if blind || len(w.consumersIn("working")) > 0 {
		moves = append(moves, w.reportOne)
	}
	if blind || slices.ContainsFunc(w.inflight, func(r EdgeRequest) bool { _, sent := w.sent[r.ID]; return !sent }) {
		moves = append(moves, w.edgeOne)
	}
	if blind || w.scen != "burst" {
		moves = append(moves, w.envOne)
	}
	if len(w.openLand()) > 0 { // the coordinator answers only what is open
		moves = append(moves, w.answerOne)
	}
	moves[w.rng.Intn(len(moves))]()
}

func (w *traceWalk) snapAction() {
	w.fold()
	w.phase, w.raced = "snapped", false
	w.record("Snap", nil)
}

func (w *traceWalk) tickOnce() {
	w.t.Helper()
	answer := "failed"
	if w.asked() && w.pref != "" {
		answer = w.pref
	}
	w.planTick()
	if !w.raced {
		require.Empty(w.t, w.rejected, "%s: an op refused with no race: %+v", w.scen, w.rejected)
	}
	for _, e := range w.last.Edges {
		w.reqID[e.ID] = ReqID(w.v, e)
	}
	w.phase = "idle"
	w.record("Tick", []string{fmt.Sprintf("answer |-> [rows |-> %q]", answer), "offered |-> {" + strings.Join(w.offered, ", ") + "}"})
	w.pref = []string{"r1", "r2", ""}[w.rng.Intn(3)]
}

func (w *traceWalk) moved(action string, args []string) {
	if w.phase == "snapped" {
		w.raced = true
	}
	w.record(action, args)
}

// The walk has no take: the deal is the take (defect 52), and a row's
// acknowledgement moves no card, so the model has no action for it.

// results are the scenario's result sets: work ok (and fail for p in deal),
// read ok (and fix and fault for p in deal).
func (w *traceWalk) results(c store.Card) []string {
	bounce := w.scen == "deal" && c.Of == "p"
	if c.Kind == "work" {
		if bounce {
			return []string{"ok", "fail"}
		}
		return []string{"ok"}
	}
	if bounce {
		return []string{"ok", "fix", "fault"}
	}
	return []string{"ok"}
}

func (w *traceWalk) reportOne() {
	ids := w.consumersIn("working")
	w.pick()
	if len(ids) == 0 {
		return
	}
	id := ids[w.rng.Intn(len(ids))]
	c := w.snap().Cards[id]
	results := w.results(c)
	res := results[w.rng.Intn(len(results))]
	head := c.Head
	if c.Kind == "work" {
		head = ""
		if res == "ok" {
			head = Sha(c.Attempt)
		}
	}
	// Each reason names its consumer: Steps.tla leaves reasons out, so the
	// walk never repeats a fail's first line, which would hold the card
	// (card.RepeatedFail, modelled in tla/CardMachine.tla and bound by the
	// card walk's trace, not here).
	pl, r := w.reportPlan(id, res, head, res+" by the walk at "+id)
	if r != nil || !w.apply("report", pl.Expect, pl.Writes...).Accepted {
		return
	}
	w.ok()
	w.moved("Report", []string{"card |-> " + SlotTLA(w.view(), id), fmt.Sprintf("res |-> %q", res)})
}

// busTLA is the model's bus: every row on nova-bus but the walk's away ones.
func (w *traceWalk) busTLA() string {
	var out []string
	for _, r := range []string{"r1", "r2"} {
		_, gone := w.away[r]
		out = append(out, fmt.Sprintf("%s |-> %s", r, tlaBool(!gone)))
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// admTLA is the model's admitted: every producer but the ones the walk's
// admission re-proof refuses.
func (w *traceWalk) admTLA() string {
	var out []string
	for _, id := range sortedKeys(w.snap().Cards) {
		if c := w.snap().Cards[id]; c.Kind == "producer" {
			_, refused := w.unadmitted[id]
			out = append(out, fmt.Sprintf("%s |-> %s", id, tlaBool(!refused)))
		}
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// envOne is the scenario's environment: pre lifts s2's hold and flips r2;
// deal flips r1, takes r2 off the bus and back (D1'), or moves s1's base
// under p so the re-proof refuses it and admits it again (Refuse, Admit);
// land holds and lifts s1; landbase switches s2's land; burst has none.
func (w *traceWalk) envOne() {
	w.pick()
	s := w.snap()
	switch w.scen {
	case "pre":
		if w.rng.Intn(2) == 0 && s.Streams["s2"].Held {
			w.unhold("s2")
			return
		}
		w.flip("r2")
	case "deal":
		switch w.rng.Intn(3) {
		case 0:
			w.presence("r2")
		case 1:
			w.admission("p")
		default:
			w.flip("r1")
		}
	case "landbase":
		w.setLand()
	case "land":
		if s.Streams["s1"].Held {
			w.unhold("s1")
		} else {
			w.hold("s1")
		}
	}
}

func (w *traceWalk) hold(stream string) {
	s := w.snap()
	pl, r := card.MoveStream(card.StreamFromStore(s.Streams[stream]), card.HoldStream{Reason: "walk", Ready: w.readyOf(stream), Seq: s.Seq})
	if r == nil && w.apply("hold", pl.Expect, pl.Writes...).Accepted {
		w.ok()
		w.moved("Hold", nil)
	}
}

func (w *traceWalk) unhold(stream string) {
	pl, r := card.MoveStream(card.StreamFromStore(w.snap().Streams[stream]), card.UnholdStream{Reason: "walk"})
	if r == nil && w.apply("unhold", pl.Expect, pl.Writes...).Accepted {
		w.ok()
		w.moved("Unhold", nil)
	}
}

// flip is the row's Gone, with its hand returned in the same op (the
// model's ReturnHand), or its Seen.
func (w *traceWalk) flip(row string) {
	r := w.cardRow(w.snap().Rows[row])
	var e card.Event = card.Gone{}
	action := "Gone"
	if r.State == "down" {
		e, action = card.Seen{}, "Seen"
	}
	op, ref := Verb(Build(w.snap(), w.now), Inputs{Now: w.now}, Request{Actor: Actor, Row: row, Event: e})
	if ref == nil && w.apply("row", op.Expect, op.Writes...).Accepted {
		w.ok()
		w.moved(action, nil)
	}
}

func (w *traceWalk) readyOf(stream string) []card.Card {
	var out []card.Card
	for _, id := range sortedKeys(w.snap().Cards) {
		if c := w.snap().Cards[id]; c.Kind == "producer" && c.Stream == stream && c.State == "ready" {
			out = append(out, card.FromStore(c))
		}
	}
	return out
}

// edgeOne answers a request in flight not yet answered, once or twice.
func (w *traceWalk) edgeOne() {
	w.pick()
	var open []EdgeRequest
	for _, r := range w.inflight {
		if _, sent := w.sent[r.ID]; !sent {
			open = append(open, r)
		}
	}
	if len(open) == 0 {
		return
	}
	req := open[w.rng.Intn(len(open))]
	it := InboxItem{Kind: req.Kind, Request: req.ID, Outcome: "ack"}
	if req.Kind == "land" || req.Kind == "promote" {
		// s1's base is main, s2's a workstream branch (the model's MainBase);
		// a promotion reports the merges it found on main.
		it.Kind, it.Outcome, it.Landed, it.Main = "land", "landed", req.Heads, req.Stream == "s1"
		if req.Kind == "promote" {
			it.Landed = req.Merges
		}
		if req.Kind == "promote" && w.snap().Streams[req.Stream].Land == store.StreamLandBase {
			// the edge reads the land again: the promotion is abandoned (run.OutcomeAbandoned)
			it.Outcome, it.Landed = "abandoned", nil
		}
		if (w.scen == "land" || w.scen == "landbase" || w.scen == "burst") && it.Outcome != "abandoned" && w.rng.Intn(2) == 0 {
			it.Outcome, it.Landed = "red", nil
		}
	}
	n := 1 + w.rng.Intn(2)
	for i := 0; i < n; i++ {
		w.arrive(it)
		w.stamp[w.inbox[len(w.inbox)-1].ID] = w.arrived
	}
	w.ok()
	w.moved("EdgeResult", []string{"id |-> " + w.reqID[req.ID], fmt.Sprintf("out |-> %q", it.Outcome), fmt.Sprintf("n |-> %d", n)})
}

// openLand is the producers with an open land judgement, by id.
func (w *traceWalk) openLand() []string {
	js := w.truthView().Judgements
	var out []string
	for _, id := range sortedKeys(js) {
		if j := js[id]; j.Kind == "land" && j.State == "open" {
			out = append(out, j.About)
		}
	}
	return out
}

// answerOne is the coordinator's answer to a land judgement (the model's
// Answer): land, fix or retry, one verb op.
func (w *traceWalk) answerOne() {
	ps := w.openLand()
	w.pick()
	if len(ps) == 0 {
		return
	}
	p := ps[w.rng.Intn(len(ps))]
	choice := []string{"land", "fix", "retry"}[w.rng.Intn(3)]
	r := Request{Actor: "rowan", Judgement: "land." + p + "." + fmt.Sprint(w.episodes("land", p)), Answer: choice}
	c := w.snap().Cards[p]
	head := c.Head
	switch choice {
	case "land": // landed only on main: s1's base, or s2's merged into main by hand (the model's HandOnMain)
		if w.scen == "landbase" { // verbs' hand landing for real: on main, on base, or landed on s2's base (HandLands)
			w.handLand(p, c)
			return
		}
		r.Card, r.Event = p, card.Landed{Head: head, Merge: Sha(90), Reason: "by hand: the walk"}
		if c.Stream == "s2" && !onBase(c) {
			r.Event = card.OnBase{Head: head, Merge: Sha(90), Base: "sprint/s2"}
		}
	case "fix":
		r.Card, r.Event = p, card.Red{Head: head, Reason: "the walk's finding"}
	}
	r.Coordinators = []string{"rowan"}
	op, ref := Verb(Build(w.snap(), w.now), Inputs{Now: w.now}, r)
	if ref != nil || !w.apply("answer", op.Expect, op.Writes...).Accepted {
		return
	}
	w.ok()
	w.moved("Answer", []string{fmt.Sprintf("p |-> %q", p), fmt.Sprintf("choice |-> %q", choice)})
}

// verb runs one nova-sprint command line as r1, the landbase walk's
// coordinator, through the verbs layer (TraceVerb), on the walk's store
// and clock; exit 0 is applied.
func (w *traceWalk) verb(args ...string) bool {
	w.t.Helper()
	require.NotNil(w.t, TraceVerb, "traceverbs_test.go sets TraceVerb")
	w.now = w.now.Add(time.Second)
	onMain := func(stream, sha string) bool { // the model's HandOnMain: s1's base is main; on base a coordinator merged into main
		c, ok := w.snap().Cards[w.landing]
		return stream == "s1" || ok && onBase(c) && w.snap().Streams["s2"].Land != store.StreamLandBase
	}
	exit, out := TraceVerb(w.f, w.now, TraceLander{Merge: Sha(90), OnMain: onMain}, "r1", args...)
	require.Contains(w.t, []int{0, 1}, exit, "%v: %s", args, out)
	return exit == 0
}

// handLand is the coordinator's land answer as the verbs make it (land
// <card>, which answers its open land judgement): the model's Answer land.
func (w *traceWalk) handLand(p string, c store.Card) {
	w.landing = p
	if !w.verb("land", p, "--reason", "the walk") {
		return
	}
	w.ok()
	w.moved("Answer", []string{fmt.Sprintf("p |-> %q", p), `choice |-> "land"`})
}

// setLand is stream set s2 --land base|main, the verbs' own refusal
// included (the model's SetLand, SetLandOK).
func (w *traceWalk) setLand() {
	land := "base"
	if w.snap().Streams["s2"].Land == store.StreamLandBase {
		land = "main"
	}
	if !w.verb("stream", "set", "s2", "--land", land) {
		return
	}
	w.ok()
	w.moved("SetLand", nil)
}

// episodes is how many land judgements p has had (the open one is the last).
func (w *traceWalk) episodes(kind, about string) int {
	n := 0
	for _, j := range w.truthView().Judgements {
		if j.Kind == kind && j.About == about {
			n++
		}
	}
	return n
}

func (w *traceWalk) view() *View { return w.truthView() }

func (w *traceWalk) pick() {
	if w.counting {
		w.picked++
	}
}

func (w *traceWalk) ok() {
	if w.counting {
		w.legal++
	}
}

func (w *traceWalk) consumersIn(state string) []string {
	var out []string
	for _, c := range w.snap().Cards {
		if isConsumer(c) && c.State == state {
			out = append(out, c.ID)
		}
	}
	slices.Sort(out)
	return out
}

// presence takes row off nova-bus, or puts it back: the store is untouched
// (its hook record stands), only the tick's Seen changes (Leave, Return).
func (w *traceWalk) presence(row string) {
	w.ok()
	if _, gone := w.away[row]; gone {
		delete(w.away, row)
		w.moved("Return", nil)
		return
	}
	if w.away == nil {
		w.away = set{}
	}
	w.away[row] = struct{}{}
	w.moved("Leave", nil)
}

// admission flips producer p's re-proof: refused at its stream's base (the
// base moved and its PATHS went), or admitted again. The store is untouched;
// only the tick's Inputs.Unadmitted changes.
func (w *traceWalk) admission(p string) {
	w.ok()
	if _, refused := w.unadmitted[p]; refused {
		delete(w.unadmitted, p)
		w.moved("Admit", nil)
		return
	}
	if w.unadmitted == nil {
		w.unadmitted = map[string]string{}
	}
	w.unadmitted[p] = "card " + p + ": PATHS a/x: neither it nor its directory a/ is there: the walk"
	w.moved("Refuse", nil)
}

// module is the StepsTraceLog module of the records, and cfg the trace cfg:
// the scenario's constants, the model's bounds above anything the walk
// reaches.
func (w *traceWalk) module() string {
	return "---- MODULE StepsTraceLog ----\n\\* Written by the steps trace walk (modules/steps/trace_test.go); do not edit.\nEXTENDS TLC\n\nTraceLog == <<\n  " +
		strings.Join(w.records, ",\n  ") + "\n>>\n====\n"
}

func (w *traceWalk) cfg() string {
	c := traceScenarios[w.scen]
	return fmt.Sprintf("\\* Written by the steps trace walk; do not edit.\n\\* expect: matched\nCONSTANT Scenario = %q\nCONSTANT K = 60\nCONSTANT MaxAtt = 30\nCONSTANT MaxBounce = 30\nCONSTANT MaxEnv = 1000\nCONSTANT MaxArrive = 1000\nCONSTANT Budget = %d\nCONSTANT Pack = %d\nSPECIFICATION TraceSpec\nPROPERTY TraceMatched\nCHECK_DEADLOCK FALSE\n", w.scen, c.budget, c.pack)
}

// TestTraceWalk: every scenario, 100 seeds, 2,000 steps; at least 40% of the
// picked moves legal; no op refused without a race.
func TestTraceWalk(t *testing.T) { // unitlint: serial, modelDefaults writes the package's Engine, which every tick reads
	modelDefaults(t)
	steps, seeds := 2000, int64(100)
	if testing.Short() {
		steps, seeds = 300, 10
	}
	for scen := range traceScenarios {
		t.Run(scen, func(t *testing.T) {
			var mu sync.Mutex
			picked, legal := 0, 0
			for seed := int64(1); seed <= seeds; seed++ {
				t.Run(fmt.Sprint(seed), func(t *testing.T) {
					t.Parallel()
					w := newTraceWalk(t, scen, seed)
					for i := 0; i < steps; i++ {
						w.step()
					}
					mu.Lock()
					defer mu.Unlock()
					picked += w.picked
					legal += w.legal
				})
			}
			t.Cleanup(func() {
				t.Logf("%s: %d picked, %d legal (%.0f%%)", scen, picked, legal, 100*float64(legal)/float64(max(picked, 1)))
				assert.GreaterOrEqual(t, float64(legal), 0.4*float64(picked), "depth")
			})
		})
	}
}

// TestTraceFixtures writes the fixed seed set's traces under NOVA_TRACE_DIR
// (steps-walk-<scenario>-<seed>), for tla/make-traces.sh and check-trace.sh;
// without it the walk runs and writes nothing.
func TestTraceFixtures(t *testing.T) { // unitlint: serial, modelDefaults writes the package's Engine, which every tick reads
	modelDefaults(t)
	dir := os.Getenv("NOVA_TRACE_DIR") // make-traces.sh's, absolute
	if dir != "" && !filepath.IsAbs(dir) {
		dir = filepath.Join("..", "..", dir) // relative to the repository root, as CI gives it
	}
	for _, scen := range []string{"pre", "deal", "land", "landbase", "burst"} {
		for seed := int64(1); seed <= 3; seed++ {
			w := newTraceWalk(t, scen, seed)
			for i := 0; i < 150; i++ {
				w.step()
			}
			if dir == "" {
				continue
			}
			d := filepath.Join(dir, fmt.Sprintf("steps-walk-%s-%d", scen, seed))
			require.NoError(t, os.MkdirAll(d, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(d, "StepsTraceLog.tla"), []byte(w.module()), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(d, "StepsTrace.cfg"), []byte(w.cfg()), 0o644))
			t.Logf("%s: %d records", d, len(w.records))
		}
	}
}
