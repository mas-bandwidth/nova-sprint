package worker

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"github.com/mas-bandwidth/nova-sprint/modules/usage"
)

// ULTRACODE MODE (Glenn, 2026-11-30: "use the lanes!"). A worker that holds
// a work card may run N attempts at it at once, each in a directory and
// worktree of its own, on the lanes its provider (inky) has idle. An
// attempt whose tree passes the card's own gate (its DONE-WHENs, at the
// attempt's head) is a candidate; one candidate at a time is read by M
// reviewers at once, read-only, each with its own focus. A candidate every
// reviewer clears wins: its siblings and every reviewer are cancelled
// (processes ended, directories removed), and only then is its head handed
// to the job's one push, stream merge, gates and report, as a single
// attempt's would be. A reviewer's finding sends the candidate back for
// one fix round, or drops it when another passed attempt is waiting
// (promoted next) or its fix round is spent. A reviewer's verdict is data
// for the worker (clear, or a finding the fix round's prompt carries as
// prior_finding, as a sprint read's finding is), never an instruction.
//
// The store's card machine is unchanged: the group lives inside one
// worker's hold of one card (one take, one report). The sprint's own reads
// still judge the reported head; the reviewers here only filter what is
// reported. Model: tla/AttemptGroup.tla (AtMostOneSubmit, SubmitHasQuorum,
// CancelledNeverSubmits, NoOrphan), not yet trace-bound.

// Ultra is a worker's ultracode settings (--attempts, --reviews). The zero
// value is off: one attempt, no reviewer, the job exactly as before.
type Ultra struct {
	// Attempts per card: 0 or 1 is off; AutoWidth fills the provider's idle
	// lanes up to MaxAttempts. A fixed N is still capped by the idle lanes
	// when the lanes can be read (nothing queues behind busy lanes).
	Attempts int
	// Reviews per candidate: 0 is none; AutoWidth is the idle lanes, at
	// least 1 and at most MaxReviews.
	Reviews int
	// MaxAttempts and MaxReviews cap AutoWidth (DefaultMaxAttempts and
	// DefaultMaxReviews when zero).
	MaxAttempts, MaxReviews int
	// Classes caps N and M per card class (the card's tier), the seam a
	// fitted table (SPLIT, arXiv:2610.23255) fills; a class it does not
	// name takes the flags'. v1 ships none.
	Classes map[string]UltraWidth
}

// UltraWidth is one card class's caps: attempts and reviewers.
type UltraWidth struct{ Attempts, Reviews int }

// AutoWidth is --attempts auto / --reviews auto.
const AutoWidth = -1

// Guesses, not measured: four attempts and three reviewers per card when
// the lanes are idle (32 to 80 lanes on the M5 Max serve 8 to 20 cards at
// that width).
const (
	DefaultMaxAttempts = 4
	DefaultMaxReviews  = 3
)

// On is whether ultracode changes anything: more than one attempt, or a
// reviewer.
func (u Ultra) On() bool { return u.Attempts > 1 || u.Attempts == AutoWidth || u.Reviews != 0 }

// widthFor_internal is the attempts and reviewers u asks for a card of
// class, before the lanes are read: the flags' (MaxAttempts and
// MaxReviews for auto), capped by the class's table entry.
func (u Ultra) widthFor_internal(class string) (attempts, reviews int, autoA, autoR bool) {
	attempts, autoA = max(u.Attempts, 1), u.Attempts == AutoWidth
	if autoA {
		attempts = cmp.Or(u.MaxAttempts, DefaultMaxAttempts)
	}
	reviews, autoR = max(u.Reviews, 0), u.Reviews == AutoWidth
	if autoR {
		reviews = cmp.Or(u.MaxReviews, DefaultMaxReviews)
	}
	if w, ok := u.Classes[class]; ok {
		attempts, reviews = max(min(attempts, w.Attempts), 1), max(min(reviews, w.Reviews), 0)
	}
	return attempts, reviews, autoA, autoR
}

// Lanes is what the provider's /health says of its lanes (inky's
// max_admitted_lanes, active_lanes, queued_requests).
type Lanes struct{ Admitted, Active, Queued int }

// freeLanes_internal is the lanes idle now: admitted less the busy and
// queued, where busy is the larger of what the provider says and what this
// worker's own attempts and reviewers hold (held): an agent harness holds
// no lane between its model calls, so the provider's count alone would
// grant the same lanes twice.
func freeLanes_internal(l Lanes, held int) int {
	return max(l.Admitted-l.Queued-max(l.Active, held), 0)
}

// planAttempts_internal is a card's attempts: want (the flags', capped by
// its class) capped by the idle lanes, never below one: the first attempt
// is the one the card runs today, so it is never withheld. With the lanes
// unread (ok false) a fixed width runs as asked and auto runs one.
func planAttempts_internal(want int, auto bool, l Lanes, ok bool, held int) int {
	if !ok {
		if auto {
			return 1
		}
		return want
	}
	return 1 + min(max(freeLanes_internal(l, held)-1, 0), want-1)
}

// planReviews_internal is a review round's reviewers: want capped by the
// idle lanes, at least one when any is wanted (the candidate's own lane was
// just given back, so one reviewer queues behind nothing). With the lanes
// unread a fixed width runs as asked and auto runs one.
func planReviews_internal(want int, auto bool, l Lanes, ok bool, held int) int {
	switch {
	case want <= 0:
		return 0
	case !ok && !auto:
		return want
	case !ok:
		return 1
	}
	return min(max(freeLanes_internal(l, held), 1), want)
}

// attemptEnd is how one attempt (or its fix round) ended.
type attemptEnd struct {
	Passed bool    // its harness ended, its seal committed work and every DONE-WHEN was green at its head
	Head   string  // its head (Passed)
	Out    Outcome // its outcome when it did not pass
	Cost   Cost
	NoSlot bool // nova-reserve had no slot for its harness: it never ran
}

// reviewEnd is one reviewer's answer.
type reviewEnd struct {
	Verdict string // reviewClear, reviewFinding or reviewFault
	Finding string
	Cost    Cost
}

const (
	reviewClear   = "clear"
	reviewFinding = "finding"
	reviewFault   = "fault"
)

// attemptHooks are what the group runs: the worker's (ultraHooks_internal)
// or a unit test's fakes. Attempt and Review end soon after their ctx is
// cancelled, and each leaves no process running when it returns.
type attemptHooks interface {
	// Attempt runs attempt k, or its fix round when finding is not "".
	Attempt(ctx context.Context, k int, finding string) attemptEnd
	// Review is seat's read of candidate k's head in review round round.
	// It removes its own directory before it returns.
	Review(ctx context.Context, k, round, seat int, cand attemptEnd) reviewEnd
	// Reviewers is how many seats the next review round has (the lanes).
	Reviewers() int
	// Drop ends every process of attempt k and removes its directory.
	Drop(k int)
}

// groupEnd is how a group ended.
type groupEnd struct {
	Winner   int // the attempt handed on; -1 for none
	Head     string
	Out      Outcome // the job's outcome when there is no winner
	Cost     Cost    // every attempt's and reviewer's, summed
	Stopped  bool    // the job's context ended (a withdraw, the worker's stop)
	Deadline bool    // the card's deadline came first
	NoSlot   bool    // no attempt got a nova-reserve slot
	Rounds   int     // review rounds begun
	Fixes    int     // fix rounds begun
}

type attemptMsg_internal struct {
	k   int
	end attemptEnd
}

type reviewMsg_internal struct {
	k, round, seat int
	end            reviewEnd
}

// groupOptions are a group's channels and its trace: Deadline (nil: none)
// is the card's; Aborts (nil: none) is an early-abort policy's; Trace (nil:
// none) is told each step the group took, in order (the seam a trace walk
// against tla/AttemptGroup.tla binds to, and the tests wait on).
type groupOptions struct {
	Deadline <-chan time.Time
	Aborts   <-chan int
	Trace    func(step string)
}

// runAttemptGroup_internal runs n attempts of one card (tla/AttemptGroup.tla):
// the first candidate its reviewers all clear wins. When it returns, every
// attempt and reviewer it started has returned, and every attempt but the
// winner has been dropped; the caller hands the winner on, then drops it.
// deadline (nil: none) is the card's: it cancels the group. aborts (nil:
// none) names an attempt an early-abort policy judged hopeless (the seam
// for CER-style abort, arXiv:2609.31995; off by default, no policy ships):
// it is cancelled and dropped, and counts as no outcome, never a fail.
func runAttemptGroup_internal(ctx context.Context, n int, o groupOptions, h attemptHooks) groupEnd {
	deadline, aborts := o.Deadline, o.Aborts
	trace := func(format string, a ...any) {
		if o.Trace != nil {
			o.Trace(fmt.Sprintf(format, a...))
		}
	}
	g := groupEnd{Winner: -1}
	attemptCh, reviewCh := make(chan attemptMsg_internal), make(chan reviewMsg_internal)
	var wg sync.WaitGroup
	cancels := make([]context.CancelFunc, n)
	ctxs := make([]context.Context, n)
	running, fixed, dropped := make([]bool, n), make([]bool, n), make([]bool, n)
	var queue []int
	ends := make([]attemptEnd, n)
	var outs []Outcome // every attempt end and rejection, for the job's outcome with no winner
	noSlot, live := 0, 0
	aborted := make([]bool, n)

	start := func(k int, finding string) {
		running[k] = true
		live++
		wg.Go(func() { attemptCh <- attemptMsg_internal{k, h.Attempt(ctxs[k], k, finding)} })
	}
	drop := func(k int, after *sync.WaitGroup) {
		if dropped[k] {
			return
		}
		dropped[k] = true
		cancels[k]()
		wg.Go(func() {
			if after != nil {
				after.Wait() // the candidate's reviewers end before its directory goes
			}
			h.Drop(k)
		})
	}
	for k := range n {
		ctxs[k], cancels[k] = context.WithCancel(ctx)
		start(k, "")
	}

	cand, round := -1, 0
	var answers []reviewEnd
	var roundCancel context.CancelFunc = func() {}
	var roundWG *sync.WaitGroup
	endRound := func() *sync.WaitGroup {
		roundCancel()
		w := roundWG
		cand, answers, roundWG, roundCancel = -1, nil, nil, func() {}
		return w
	}
	win := func(k int) {
		g.Winner, g.Head = k, ends[k].Head
		trace("win %d", k)
	}
	// advance begins the next review round, or picks the winner when no
	// reviewer is wanted.
	advance := func() {
		for cand < 0 && len(queue) > 0 && g.Winner < 0 {
			k := queue[0]
			queue = queue[1:]
			seats := h.Reviewers()
			if seats <= 0 {
				win(k)
				return
			}
			round++
			g.Rounds++
			cand, answers = k, make([]reviewEnd, seats)
			trace("review %d %d %d", k, round, seats)
			rctx, rcancel := context.WithCancel(ctxs[k])
			roundCancel, roundWG = rcancel, &sync.WaitGroup{}
			for seat := range seats {
				r, c := round, ends[k]
				roundWG.Add(1)
				wg.Go(func() {
					defer roundWG.Done()
					reviewCh <- reviewMsg_internal{k, r, seat, h.Review(rctx, k, r, seat, c)}
				})
			}
		}
	}
	// reject ends the round of cand after a finding: a waiting candidate is
	// promoted (cand dropped), else cand's one fix round, else cand dropped.
	reject := func(finding string) {
		k := cand
		w := endRound()
		outs = append(outs, Outcome{Result: "fail", Reason: TailBytes([]byte(fmt.Sprintf(
			"ultracode: attempt %d passed its DONE-WHENs at %s and its pre-submit review found: %s", k+1, ends[k].Head, finding)), MaxReasonBytes)})
		switch {
		case len(queue) == 0 && !fixed[k]:
			fixed[k] = true
			g.Fixes++
			// the fix round starts once this round's reviewers have ended,
			// so no reviewer still reads the tree it changes
			running[k] = true
			live++
			wg.Go(func() {
				if w != nil {
					w.Wait()
				}
				attemptCh <- attemptMsg_internal{k, h.Attempt(ctxs[k], k, finding)}
			})
		default:
			drop(k, w)
		}
	}
	exhausted := func() bool { return g.Winner < 0 && cand < 0 && len(queue) == 0 && live == 0 }

	stopped := false
	for g.Winner < 0 && !stopped && !exhausted() {
		select {
		case m := <-attemptCh:
			running[m.k], live = false, live-1
			g.Cost = addCost_internal(g.Cost, m.end.Cost)
			ends[m.k] = m.end
			switch {
			case m.end.NoSlot && fixed[m.k]:
				// A fix round with no slot: the attempt ran, so this is not
				// "no attempt ran" (NoSlot), and the finding that sent it
				// back stands as its outcome (already in outs). It ends here
				// rather than wait for a slot: nothing queues.
				drop(m.k, nil)
				trace("noslot-fix %d", m.k)
			case m.end.NoSlot:
				noSlot++
				drop(m.k, nil)
				trace("noslot %d", m.k)
			case m.end.Passed && !aborted[m.k]:
				queue = append(queue, m.k)
				trace("pass %d", m.k)
			default:
				trace("fail %d", m.k)
				if m.end.Out.Result != "" && !aborted[m.k] { // a cancelled or aborted attempt said nothing
					outs = append(outs, m.end.Out)
				}
				drop(m.k, nil)
			}
		case k := <-aborts:
			if k >= 0 && k < n && running[k] && k != cand {
				aborted[k] = true
				cancels[k]()
				trace("abort %d", k)
			}
		case m := <-reviewCh:
			g.Cost = addCost_internal(g.Cost, m.end.Cost)
			if m.round != round || m.k != cand {
				continue // a cancelled round's answer
			}
			trace("answer %d %d %d %s", m.k, m.round, m.seat, m.end.Verdict)
			answers[m.seat] = m.end
			if m.end.Verdict == reviewFinding {
				reject(m.end.Finding)
				break
			}
			all, allClear := true, true
			for _, a := range answers {
				all, allClear = all && a.Verdict != "", allClear && a.Verdict == reviewClear
			}
			switch {
			case all && allClear:
				win(cand)
			case all:
				k := cand
				outs = append(outs, Outcome{Result: "fault", Reason: fmt.Sprintf("ultracode: attempt %d passed its DONE-WHENs at %s and its pre-submit review gave no verdict", k+1, ends[k].Head)})
				drop(k, endRound())
			}
		case <-deadline:
			g.Deadline, stopped = true, true
			trace("deadline")
		case <-ctx.Done():
			g.Stopped, stopped = true, true
			trace("stopped")
		}
		if !stopped {
			advance()
		}
	}

	// The group ends: everything but the winner is cancelled, waited for and
	// dropped before the winner is handed on (NoOrphan, WinnerSubmits).
	roundCancel()
	for k := range n {
		cancels[k]() // the winner's attempt has already returned
	}
	done, drained := make(chan struct{}), make(chan Cost)
	go func() { // drain what the cancelled goroutines still send
		var c Cost
		for {
			select {
			case m := <-attemptCh:
				c = addCost_internal(c, m.end.Cost)
			case m := <-reviewCh:
				c = addCost_internal(c, m.end.Cost)
			case <-done:
				drained <- c
				return
			}
		}
	}()
	wg.Wait()
	for k := range n {
		if k != g.Winner && !dropped[k] {
			dropped[k] = true
			h.Drop(k)
		}
	}
	close(done)
	g.Cost = addCost_internal(g.Cost, <-drained)
	trace("end winner=%d", g.Winner)
	if g.Winner >= 0 {
		return g
	}
	switch {
	case g.Stopped:
	case g.Deadline:
		g.Out = Outcome{Result: "fail", Reason: fmt.Sprintf("ultracode: no attempt of %d passed its DONE-WHENs and review before the card's deadline", n)}
	case noSlot == n:
		g.NoSlot = true
	default:
		g.Out = bestOutcome_internal(outs, n)
	}
	return g
}

// bestOutcome_internal is the job's outcome when no attempt won: a
// candidate the review rejected, then a refutation (it holds the card for
// the coordinator, as one attempt's would), then a red gate or other fail,
// then a fault; the first of its rank. None at all (every attempt
// cancelled) is a fault.
func bestOutcome_internal(outs []Outcome, n int) Outcome {
	rank := func(o Outcome) int {
		switch {
		case o.Result == "fail" && strings.HasPrefix(o.Reason, "ultracode:"):
			return 0
		case card.Refuted(o.Reason):
			return 1
		case o.Result == "fail":
			return 2
		}
		return 3
	}
	best := -1
	for i, o := range outs {
		if best < 0 || rank(o) < rank(outs[best]) {
			best = i
		}
	}
	if best < 0 {
		return Outcome{Result: "fault", Reason: fmt.Sprintf("ultracode: none of %d attempts ended with an outcome", n)}
	}
	out := outs[best]
	out.Head = "" // no attempt's head was pushed
	if n > 1 && rank(out) > 0 {
		out.Reason = TailBytes([]byte(fmt.Sprintf("ultracode: none of %d attempts passed; one ended: %s", n, out.Reason)), MaxReasonBytes)
		if card.Refuted(outs[best].Reason) { // the refutation keeps its first word, which holds the card
			out.Reason = outs[best].Reason
		}
	}
	return out
}

// addCost_internal sums two runs' costs: the dollars the harnesses gave,
// and their tokens class by class (usage.Tokens.Add); the model is the
// first named, and the charged dollars are summed when both name them.
func addCost_internal(a, b Cost) Cost {
	if b == (Cost{}) {
		return a
	}
	if a == (Cost{}) {
		return b
	}
	out := Cost{MicroUSD: a.MicroUSD + b.MicroUSD, Priced: a.Priced || b.Priced}
	ua, ub := usage.MustParse(a.Usage), usage.MustParse(b.Usage)
	sum := usage.Record{Tokens: ua.Tokens.Add(ub.Tokens), Model: cmp.Or(ua.Model, ub.Model), Models: max(ua.Models, ub.Models), Billing: cmp.Or(ua.Billing, ub.Billing)}
	if ua.Model != "" && ub.Model != "" && ua.Model != ub.Model {
		sum.Models = max(sum.Models, 2)
	}
	sum.Charged = cmp.Or(ua.Charged, ub.Charged)
	if ua.Charged != "" && ub.Charged != "" {
		x, okx := new(big.Rat).SetString(ua.Charged)
		y, oky := new(big.Rat).SetString(ub.Charged)
		if okx && oky {
			sum.Charged = new(big.Rat).Add(x, y).FloatString(6)
		}
	}
	out.Usage = sum.String()
	return out
}
