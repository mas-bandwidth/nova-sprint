package steps

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// The ladder, highest first (Glenn, 2026-11-06: "low, normal, high, read,
// critical, blocker in specific order"); read is the rung every read
// consumer occupies.
var ladder = []string{"blocker", "critical", "read", "high", "normal", "low"}

// cand is one deal candidate: a ready producer (work) or a review owed reads
// (read), with policy's order key.
type cand struct {
	c    store.Card
	kind string
	key  []any
}

// deal is the deal and reads step (LAYER-3 "Deal and reads"; the model's
// DealStep; NeverDealtTwice, NeverBelowTier, guarantee 8). One candidate
// list down the ladder, within a rung in policy's order then id; each
// candidate is dealt to a row with room (working under policy's work, at
// most the width: the deal is the take, defect 52), the
// row from policy's rows answer, else the engine's ranking; a candidate no
// row has room for stays ready, queued. Escalation is row choice: a work
// consumer at the card's own rank, one up at escalate_after bounces, the
// top rank at frontier_after; a read at the rank above the writer's. No
// tier is ever written, and a row below the card's tier is never offered.
func (t *tick) deal() {
	if t.gated() {
		return
	}
	for _, x := range t.cands() {
		if !t.free(x.c.ID) {
			continue
		}
		if x.kind == "work" {
			t.dealWork(x.c)
		} else {
			t.dealRead(x.c)
		}
	}
}

// cands is the candidate list in ladder order.
func (t *tick) cands() []cand {
	var out []cand
	for _, level := range ladder {
		var rung []cand
		if level == "read" {
			for _, p := range t.v.Producers("review") {
				if c := t.v.Cards[p]; t.owed(c) > 0 {
					rung = append(rung, cand{c: c, kind: "read", key: t.o.order(t.facts(c))})
				}
			}
		} else {
			for p := range t.v.byRung[level] {
				if c := t.v.Cards[p]; c.State == "ready" && c.Kind == "producer" && t.admitted(p) {
					rung = append(rung, cand{c: c, kind: "work", key: t.o.order(t.facts(c))})
				}
			}
		}
		slices.SortFunc(rung, func(a, b cand) int { return cmp.Or(cmpKeys(a.key, b.key), cmp.Compare(a.c.ID, b.c.ID)) })
		out = append(out, rung...)
	}
	return out
}

// cmpKeys orders two order tuples position by position: ints by value,
// strings by text, an int before a string, a shorter tuple first.
func cmpKeys(a, b []any) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := cmpKey(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

func cmpKey(a, b any) int {
	ai, aok := a.(int)
	bi, bok := b.(int)
	switch {
	case aok && bok:
		return cmp.Compare(ai, bi)
	case aok:
		return -1
	case bok:
		return 1
	}
	as, _ := a.(string)
	bs, _ := b.(string)
	return cmp.Compare(as, bs)
}

func (t *tick) dealWork(c store.Card) {
	if t.v.Streams[c.Stream].Held {
		return
	}
	answered := t.rowsAnswer(c, "work")
	serving := t.serving(c)
	if len(serving) == 0 {
		q := "no open row serves tier " + c.Tier + routesClause(c) + t.forgeClause(c) + "; ready " + c.ID + " waits"
		var resting []string // serving is empty: every candidate rests after faults
		for _, f := range t.candidates(c, "work") {
			resting = append(resting, f.Name)
		}
		if len(resting) > 0 {
			q += "; resting after faults, dealt to again when the rest ends: " + strings.Join(resting, ", ")
		}
		t.judge("unserved", unservedAbout(c, t.v.Streams[c.Stream].Forge), q)
		return
	}
	named := t.named(c, serving)
	if len(named) == 0 {
		t.noModel(c, serving)
		return
	}
	base, ok := t.base(c.Stream)
	if !ok || (t.overBudget() && rung(c) != "blocker") {
		return // past the budget nothing more is dealt; the judgements above are still opened
	}
	row := t.pickRow(c, t.named(c, answered), t.withRoom(t.dealable(c, named)))
	if row == "" {
		return
	}
	t.tally[row]++ // the in-tick tally counts the deal whether or not the budget admits it
	t.provTally[provider(t.model(c, row))]++
	start := card.Start{Row: row, Branch: branch(c), Base: base, Model: t.model(c, row)}
	if g := t.group("start", c.ID, t.producerMove(c.ID, start)); g != nil {
		g.blocker = rung(c) == "blocker"
	}
}

func (t *tick) dealRead(c store.Card) {
	if t.v.Streams[c.Stream].Held {
		return
	}
	answered := t.rowsAnswer(c, "read")
	serving := t.servingKind(c, "read")
	if len(serving) == 0 {
		t.judge("cannot-read", c.ID, "no open row may read "+c.ID+" (author "+c.Author+"); the review waits on nothing")
		return
	}
	named := t.named(c, serving)
	if len(named) == 0 {
		t.noModel(c, serving)
		return
	}
	if t.overBudget() {
		return
	}
	var rows, models []string
	for _, r := range t.pickRows(c, t.named(c, answered), t.withRoom(t.dealable(c, named)), t.owed(c)) {
		if m := t.model(c, r); len(t.dealable(c, []string{r})) > 0 { // the budget counts this read's earlier rows
			t.tally[r]++
			t.provTally[provider(m)]++
			rows, models = append(rows, r), append(models, m)
		}
	}
	if len(rows) == 0 {
		return
	}
	t.group("read", c.ID, t.producerMove(c.ID, card.AskReads{Rows: rows, Models: models}))
}

// dealable drops the rows whose model for c rests after a provider's rate
// limit (View.RateLimited, for policy's route_rest_for), or whose provider
// is at its concurrency budget: its consumers live across the fleet plus
// this tick's deals (Answers.Concurrency; none is unlimited).
func (t *tick) dealable(c store.Card, rows []string) []string {
	var out []string
	for _, r := range rows {
		m := t.model(c, r)
		if at, ok := t.v.RateLimited[m]; ok && t.in.Now.Before(at.Add(seconds(t.tmo.RouteRestFor))) {
			continue
		}
		if budget, ok := t.o.a.Concurrency[provider(m)]; ok && t.providerUsed(provider(m)) >= budget {
			continue
		}
		out = append(out, r)
	}
	return out
}

// providerUsed is the consumers live on provider p's models, fleet-wide,
// plus this tick's deals.
func (t *tick) providerUsed(p string) int {
	n := t.provTally[p]
	for _, ids := range t.v.liveOnRow {
		for id := range ids {
			if provider(t.v.Cards[id].Model) == p {
				n++
			}
		}
	}
	return n
}

// provider is the provider half of a provider/model id.
func provider(model string) string {
	p, _, _ := strings.Cut(model, "/")
	return p
}

// withRoom keeps the rows with room: live consumers plus this tick's deals
// under policy's work, at most the width. Every live consumer is in hand
// (working; a ready one is a pre-deal-is-take leftover the holds step
// withdraws), so this is the width check at the deal.
func (t *tick) withRoom(rows []string) []string {
	var out []string
	for _, r := range rows {
		if t.used(r) < t.room(r) {
			out = append(out, r)
		}
	}
	return out
}

func (t *tick) used(r string) int { return len(t.v.liveOnRow[r]) + t.tally[r] }

// room is policy's work for row r, read once per tick.
func (t *tick) room(r string) int {
	if n, ok := t.roomCache[r]; ok {
		return n
	}
	w := t.o.width(t.rowFacts(t.v.Rows[r]))
	t.roomCache[r] = w.Work
	return t.roomCache[r]
}

// rankIndex is row r's rank as an index into store.Tiers, once per tick.
func (t *tick) rankIndex(r string) int {
	if n, ok := t.rankCache[r]; ok {
		return n
	}
	t.rankCache[r] = tierIndex(t.rank(r))
	return t.rankCache[r]
}

// rowsAnswer is policy's rows answer for c, read once per candidate (the
// oracle records a miss per question whatever the candidate's fate); nil
// when the engine's ranking decides. The candidates policy was offered
// include rows resting after faults (the rest is known only after the
// questions); the answer drops them, and an answer naming only resting rows
// is no answer, never a miss: policy named a row it was offered.
func (t *tick) rowsAnswer(c store.Card, kind string) []string {
	answered := t.o.rows(RowsQuestion{Card: t.facts(c), Kind: kind, Candidates: t.candidates(c, kind)})
	if answered == nil {
		return nil
	}
	out := slices.DeleteFunc(slices.Clone(answered), func(r string) bool { _, resting := t.rested[r]; return resting })
	if len(out) == 0 && len(answered) > 0 {
		return nil
	}
	return out
}

// pickRow is one row for c among rows: the engine's best of the rows policy
// answered with room, else of them all.
func (t *tick) pickRow(c store.Card, answered, rows []string) string {
	picks := t.pickRows(c, answered, rows, 1)
	if len(picks) == 0 {
		return ""
	}
	return picks[0]
}

// pickRows is up to n distinct rows for c among rows (every one eligible,
// with room): policy's answered rows are the set a card may go to, its order
// no preference; the engine's ranking (which counts this tick's deals) picks
// among them, then among the rest. An answer naming no row with room is a
// miss, as an answer naming a row not offered is.
func (t *tick) pickRows(c store.Card, answered, rows []string, n int) []string {
	if len(rows) == 0 || n <= 0 {
		return nil
	}
	if answered != nil && !slices.ContainsFunc(answered, func(r string) bool { return slices.Contains(rows, r) }) {
		t.o.refuse("rows", fmt.Sprintf("rows(%s) names %s, none with room (rows with room: %s)", c.ID, firstIDs(answered), cmp.Or(firstIDs(rows), "none")))
	}
	allowed := slices.DeleteFunc(slices.Clone(rows), func(r string) bool { return !slices.Contains(answered, r) })
	out := t.ranked(c, kindOf(c), allowed, n)[:min(n, len(allowed))]
	if len(out) >= n {
		return out
	}
	rest := slices.DeleteFunc(slices.Clone(rows), func(r string) bool { return slices.Contains(out, r) })
	out = append(out, t.ranked(c, kindOf(c), rest, n-len(out))[:min(n-len(out), len(rest))]...)
	return out
}

func kindOf(c store.Card) string {
	if c.State == "review" {
		return "read"
	}
	return "work"
}

// ranked is rows in the engine's order (the model's DefaultRow): the desired
// rank exactly, then above it, then an idle lane, then most room, then name;
// a row the card was withdrawn from last, when another remains (LPM D22).
// rows come in name order, so a stable sort keeps the name tie-break; a
// single candidate's best row is one pass (the deal's common case).
func (t *tick) ranked(c store.Card, kind string, rows []string, n int) []string {
	want := t.desired(c, kind)
	score := func(r string) int {
		rk := t.rankIndex(r)
		s := 0
		switch {
		case rk == want:
			s = 100
		case rk > want:
			s = 50
		}
		if t.used(r) == 0 {
			s += 10
		}
		if t.withdrawnFrom(c, r) {
			s -= 1000
		}
		return s + t.room(r) - t.used(r)
	}
	if n == 1 {
		best, bestScore := "", 0
		for _, r := range rows {
			if s := score(r); best == "" || s > bestScore {
				best, bestScore = r, s
			}
		}
		return []string{best}
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(score(b), score(a)) })
	return out
}

// desired is the rank wanted for c (LAYER-3 "Escalation"): a read at the
// rank above the writer's row (the top stays the top); work at the card's
// tier, one up at escalate_after bounces, the top at frontier_after.
func (t *tick) desired(c store.Card, kind string) int {
	top := t.topRank()
	if kind == "read" {
		if rk := t.rank(c.Author); rk != "" {
			return min(tierIndex(rk)+1, top)
		}
		return tierIndex(c.Tier)
	}
	want := tierIndex(c.Tier)
	switch {
	case c.Bounces >= t.lim.FrontierAfter:
		want = top
	case c.Bounces >= t.lim.EscalateAfter:
		want++
	}
	return min(want, top)
}

// topRank is the highest rank any listed row serves: the top escalation
// reaches (the top stays the top); the top tier when no row is listed.
func (t *tick) topRank() int {
	top := -1
	for n := range t.v.Rows {
		if t.listed(n) {
			top = max(top, tierIndex(t.rank(n)))
		}
	}
	if top < 0 {
		return len(store.Tiers) - 1
	}
	return top
}

// withdrawnFrom says whether a consumer of c was withdrawn from row.
func (t *tick) withdrawnFrom(c store.Card, row string) bool {
	for id := range t.v.consOf[c.ID] {
		if x := t.v.Cards[id]; x.State == "fail" && x.Holder == row && x.Kind == "work" {
			return true
		}
	}
	return false
}

// routesClause is " with route(s) <a, b>" for a card that declares routes
// (card.NeedsRoutes), then " on its AI <row>" for a pinned card, else "".
func routesClause(c store.Card) string {
	out := ""
	if rs := card.NeedsRoutes(c.Brief); len(rs) > 0 {
		out = " with route(s) " + strings.Join(rs, ", ")
	}
	if ai := card.PinnedAI(c.Brief); ai != "" {
		out += " on its " + card.AIField + " " + ai + " (it is dealt to no other row: wait for " + ai + "; to move it, nova-sprint replace " + c.ID + " --by <card> --reason <why> with a brief naming another " + card.AIField + "; to end it, nova-sprint drop " + c.ID + " --reason <why>)"
	}
	return out
}

// forgeClause is " on stream <s>, whose forge github is worked only by a
// friend row or a worker whose environment holds GH_GATE_TOKEN" for a card
// of a stream whose forge needs a worker credential (store.WorkerCredential),
// else "".
func (t *tick) forgeClause(c store.Card) string {
	f := t.v.Streams[c.Stream].Forge
	k := store.WorkerCredential(f)
	if k == "" {
		return ""
	}
	return " on stream " + c.Stream + ", whose forge " + f + " is worked only by a friend row or a worker whose environment holds " + k + " (nova-secrets grant " + k + " --to <bench>, then restart its worker)"
}

// forgeMark is the part of an unserved judgement's about that names a forge
// needing a worker credential (unservedAbout; cleared reads it back).
const forgeMark = "forge:"

// unservedAbout is what an unserved judgement is about: the card's tier,
// then "+<route>" for each route it declares, then "+forge:<forge>" when its
// stream's forge needs a worker credential, then "@<row>" for the AI row
// it pins (cleared reads it back), so a tier served without the route, by a
// row that cannot work the forge, or by another row than the AI, does not
// clear it.
func unservedAbout(c store.Card, forge string) string {
	parts := append([]string{c.Tier}, card.NeedsRoutes(c.Brief)...)
	if store.WorkerCredential(forge) != "" {
		parts = append(parts, forgeMark+forge)
	}
	about := strings.Join(parts, "+")
	if ai := card.PinnedAI(c.Brief); ai != "" {
		about += "@" + ai
	}
	return about
}

// splitForge is an unserved judgement's about parts without its forge mark,
// and the forge it names ("" none).
func splitForge(parts []string) ([]string, string) {
	if l := parts[len(parts)-1]; len(parts) > 1 && strings.HasPrefix(l, forgeMark) {
		return parts[:len(parts)-1], strings.TrimPrefix(l, forgeMark)
	}
	return parts, ""
}
