package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGroup_internal is a group's hooks driven by the test: each attempt and
// each reviewer waits for the test's answer or its context's end.
type fakeGroup_internal struct {
	mu        sync.Mutex
	attempts  map[int]chan attemptEnd // per attempt: the answers of its runs, in order
	reviews   map[string]chan reviewEnd
	seats     int
	started   chan string // "a<k>" or "a<k>r<round>s<seat>" or "fix<k>:<finding>"
	steps     chan string // the group's trace
	cancelled map[string]bool
	dropped   []int
	live      int
}

func newFakeGroup_internal(n, seats int) *fakeGroup_internal {
	f := &fakeGroup_internal{attempts: map[int]chan attemptEnd{}, reviews: map[string]chan reviewEnd{}, seats: seats,
		started: make(chan string, 64), steps: make(chan string, 256), cancelled: map[string]bool{}}
	for k := range n {
		f.attempts[k] = make(chan attemptEnd, 4)
	}
	return f
}

func reviewKey_internal(k, round, seat int) string { return fmt.Sprintf("a%dr%ds%d", k, round, seat) }

func (f *fakeGroup_internal) review(k, round, seat int) chan reviewEnd {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := reviewKey_internal(k, round, seat)
	if f.reviews[key] == nil {
		f.reviews[key] = make(chan reviewEnd, 1)
	}
	return f.reviews[key]
}

func (f *fakeGroup_internal) enter(name string) {
	f.mu.Lock()
	f.live++
	f.mu.Unlock()
	f.started <- name
}

func (f *fakeGroup_internal) leave(name string, cancelled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live--
	if cancelled {
		f.cancelled[name] = true
	}
}

func (f *fakeGroup_internal) Attempt(ctx context.Context, k int, finding string) attemptEnd {
	name := fmt.Sprintf("a%d", k)
	if finding != "" {
		name = fmt.Sprintf("fix%d:%s", k, finding)
	}
	f.enter(name)
	select {
	case e := <-f.attempts[k]:
		f.leave(name, false)
		return e
	case <-ctx.Done():
		f.leave(name, true)
		return attemptEnd{}
	}
}

func (f *fakeGroup_internal) Review(ctx context.Context, k, round, seat int, _ attemptEnd) reviewEnd {
	name := reviewKey_internal(k, round, seat)
	ch := f.review(k, round, seat)
	f.enter(name)
	select {
	case e := <-ch:
		f.leave(name, false)
		return e
	case <-ctx.Done():
		f.leave(name, true)
		return reviewEnd{Verdict: reviewFault}
	}
}

func (f *fakeGroup_internal) Reviewers() int { return f.seats }

func (f *fakeGroup_internal) Drop(k int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped = append(f.dropped, k)
}

// await reads started names until want has been seen.
func (f *fakeGroup_internal) await(t *testing.T, want ...string) {
	t.Helper()
	seen := map[string]bool{}
	for !allSeen_internal(seen, want) {
		seen[<-f.started] = true
	}
}

func allSeen_internal(seen map[string]bool, want []string) bool {
	for _, w := range want {
		if !seen[w] {
			return false
		}
	}
	return true
}

// leftover is what the group left: live hooks and drops, checked after it
// returned (NoOrphan: nothing runs; every attempt but the winner dropped once).
func (f *fakeGroup_internal) checkNoOrphan(t *testing.T, n int, g groupEnd) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live != 0 {
		t.Fatalf("%d attempts or reviewers still running after the group returned", f.live)
	}
	var want []int
	for k := range n {
		if k != g.Winner {
			want = append(want, k)
		}
	}
	got := slices.Clone(f.dropped)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("dropped %v, want every attempt but the winner %d once: %v", got, g.Winner, want)
	}
}

func runGroupAsync_internal(ctx context.Context, n int, deadline <-chan time.Time, aborts <-chan int, f *fakeGroup_internal) chan groupEnd {
	out := make(chan groupEnd, 1)
	o := groupOptions{Deadline: deadline, Aborts: aborts, Trace: func(s string) { f.steps <- s }}
	go func() { out <- runAttemptGroup_internal(ctx, n, o, f) }()
	return out
}

// awaitStep reads the group's trace until step.
func (f *fakeGroup_internal) awaitStep(t *testing.T, step string) {
	t.Helper()
	for s := <-f.steps; s != step; s = <-f.steps {
	}
}

func TestAttemptGroupFirstPassWinsAndSiblingsCancelled(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(3, 0)
	done := runGroupAsync_internal(context.Background(), 3, nil, nil, f)
	f.await(t, "a0", "a1", "a2")
	f.attempts[1] <- attemptEnd{Passed: true, Head: "h1", Cost: Cost{MicroUSD: 5}}
	g := <-done
	if g.Winner != 1 || g.Head != "h1" || g.Rounds != 0 || g.Cost.MicroUSD != 5 {
		t.Fatalf("want attempt 1 to win at h1 with no review round, got %+v", g)
	}
	f.checkNoOrphan(t, 3, g)
	if !f.cancelled["a0"] || !f.cancelled["a2"] {
		t.Fatalf("the siblings were not cancelled: %v", f.cancelled)
	}
}

func TestAttemptGroupLateSiblingNeverWins(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 1)
	done := runGroupAsync_internal(context.Background(), 2, nil, nil, f)
	f.await(t, "a0", "a1")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0")
	f.review(0, 1, 0) <- reviewEnd{Verdict: reviewClear}
	g := <-done
	f.attempts[1] <- attemptEnd{Passed: true, Head: "h1"} // after the winner: nobody reads it
	if g.Winner != 0 || g.Head != "h0" {
		t.Fatalf("want attempt 0 to win, got %+v", g)
	}
	f.checkNoOrphan(t, 2, g)
}

func TestAttemptGroupAllFail(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(3, 2)
	done := runGroupAsync_internal(context.Background(), 3, nil, nil, f)
	f.await(t, "a0", "a1", "a2")
	f.attempts[0] <- attemptEnd{Out: Outcome{Result: "fault", Reason: "staging fault"}}
	f.attempts[1] <- attemptEnd{Out: Outcome{Result: "fail", Reason: "tests red", Head: "x"}}
	f.attempts[2] <- attemptEnd{Out: Outcome{Result: "fault", Reason: "rate limited"}}
	g := <-done
	if g.Winner != -1 || g.Out.Result != "fail" || g.Out.Head != "" || !strings.Contains(g.Out.Reason, "none of 3 attempts passed") || !strings.Contains(g.Out.Reason, "tests red") {
		t.Fatalf("want the red gate's fail with no head, got %+v", g)
	}
	f.checkNoOrphan(t, 3, g)
}

func TestAttemptGroupRefutationHoldsTheCard(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 0)
	done := runGroupAsync_internal(context.Background(), 2, nil, nil, f)
	f.await(t, "a0", "a1")
	f.attempts[0] <- attemptEnd{Out: Outcome{Result: "fail", Reason: "tests red"}}
	f.attempts[1] <- attemptEnd{Out: Outcome{Result: "fail", Reason: "refuted: the test passes at the base"}}
	g := <-done
	if !strings.HasPrefix(g.Out.Reason, "refuted:") {
		t.Fatalf("want the refutation reported with its first word, got %+v", g.Out)
	}
}

func TestAttemptGroupDeadlineCancelsAttemptsAndReviewers(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 2)
	deadline := make(chan time.Time, 1)
	done := runGroupAsync_internal(context.Background(), 2, deadline, nil, f)
	f.await(t, "a0", "a1")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0", "a0r1s1")
	deadline <- time.Unix(1000, 0)
	g := <-done
	if g.Winner != -1 || !g.Deadline || g.Out.Result != "fail" {
		t.Fatalf("want no winner and the deadline's fail, got %+v", g)
	}
	f.checkNoOrphan(t, 2, g)
	if !f.cancelled["a1"] || !f.cancelled["a0r1s0"] || !f.cancelled["a0r1s1"] {
		t.Fatalf("want the running attempt and both reviewers cancelled, got %v", f.cancelled)
	}
}

func TestAttemptGroupStoppedLeavesNothing(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(3, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := runGroupAsync_internal(ctx, 3, nil, nil, f)
	f.await(t, "a0", "a1", "a2")
	cancel()
	g := <-done
	if !g.Stopped || g.Winner != -1 || g.Out.Result != "" {
		t.Fatalf("want a stopped group with no outcome, got %+v", g)
	}
	f.checkNoOrphan(t, 3, g)
}

func TestAttemptGroupReviewFindingSendsBackForOneFixRound(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(1, 1)
	done := runGroupAsync_internal(context.Background(), 1, nil, nil, f)
	f.await(t, "a0")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0")
	f.review(0, 1, 0) <- reviewEnd{Verdict: reviewFinding, Finding: "a.go:3: off by one"}
	f.await(t, "fix0:a.go:3: off by one")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0b"}
	f.await(t, "a0r2s0")
	f.review(0, 2, 0) <- reviewEnd{Verdict: reviewClear}
	g := <-done
	if g.Winner != 0 || g.Head != "h0b" || g.Rounds != 2 || g.Fixes != 1 {
		t.Fatalf("want the fixed head to win after two rounds and one fix, got %+v", g)
	}
	f.checkNoOrphan(t, 1, g)
}

func TestAttemptGroupSecondFindingIsAFail(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(1, 1)
	done := runGroupAsync_internal(context.Background(), 1, nil, nil, f)
	f.await(t, "a0")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0")
	f.review(0, 1, 0) <- reviewEnd{Verdict: reviewFinding, Finding: "a.go:3: off by one"}
	f.await(t, "fix0:a.go:3: off by one")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0b"}
	f.await(t, "a0r2s0")
	f.review(0, 2, 0) <- reviewEnd{Verdict: reviewFinding, Finding: "a.go:9: still wrong"}
	g := <-done
	if g.Winner != -1 || g.Out.Result != "fail" || !strings.Contains(g.Out.Reason, "pre-submit review found") {
		t.Fatalf("want the second finding to end the card a fail (no submit without the quorum), got %+v", g)
	}
	f.checkNoOrphan(t, 1, g)
}

func TestAttemptGroupFindingPromotesAPassedSibling(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 1)
	done := runGroupAsync_internal(context.Background(), 2, nil, nil, f)
	f.await(t, "a0", "a1")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0")
	f.attempts[1] <- attemptEnd{Passed: true, Head: "h1"}
	f.awaitStep(t, "pass 1")
	f.review(0, 1, 0) <- reviewEnd{Verdict: reviewFinding, Finding: "a.go:1: wrong"}
	f.await(t, "a1r2s0")
	f.review(1, 2, 0) <- reviewEnd{Verdict: reviewClear}
	g := <-done
	if g.Winner != 1 || g.Head != "h1" || g.Fixes != 0 {
		t.Fatalf("want the waiting sibling promoted and winning with no fix round, got %+v", g)
	}
	f.checkNoOrphan(t, 2, g)
}

func TestAttemptGroupReviewerFaultIsNoQuorum(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(1, 2)
	done := runGroupAsync_internal(context.Background(), 1, nil, nil, f)
	f.await(t, "a0")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0", "a0r1s1")
	f.review(0, 1, 0) <- reviewEnd{Verdict: reviewClear}
	f.review(0, 1, 1) <- reviewEnd{Verdict: reviewFault}
	g := <-done
	if g.Winner != -1 || g.Out.Result != "fault" || !strings.Contains(g.Out.Reason, "gave no verdict") {
		t.Fatalf("want no submit and a fault (no quorum, nothing to fix), got %+v", g)
	}
	f.checkNoOrphan(t, 1, g)
}

func TestAttemptGroupNoSlotForAny(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 0)
	done := runGroupAsync_internal(context.Background(), 2, nil, nil, f)
	f.await(t, "a0", "a1")
	f.attempts[0] <- attemptEnd{NoSlot: true}
	f.attempts[1] <- attemptEnd{NoSlot: true}
	if g := <-done; !g.NoSlot || g.Winner != -1 {
		t.Fatalf("want the job left waiting for a slot, got %+v", g)
	}
}

// A fix round that gets no slot is not "no attempt ran": the attempt ran
// and was rejected, so the group ends a fail that keeps the finding, never
// NoSlot (which would leave the job staged and lose the finding).
func TestAttemptGroupFixRoundWithNoSlotKeepsTheFinding(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 1)
	done := runGroupAsync_internal(context.Background(), 2, nil, nil, f)
	f.await(t, "a0", "a1")
	f.attempts[1] <- attemptEnd{NoSlot: true} // the slot provider had none for the sibling
	f.awaitStep(t, "noslot 1")
	f.attempts[0] <- attemptEnd{Passed: true, Head: "h0"}
	f.await(t, "a0r1s0")
	f.review(0, 1, 0) <- reviewEnd{Verdict: reviewFinding, Finding: "a.go:7: the error is dropped"}
	f.await(t, "fix0:a.go:7: the error is dropped")
	f.attempts[0] <- attemptEnd{NoSlot: true} // and none for the fix round
	g := <-done
	if g.NoSlot || g.Winner != -1 || g.Out.Result != "fail" || !strings.Contains(g.Out.Reason, "the error is dropped") {
		t.Fatalf("want a fail keeping the finding, not NoSlot, got %+v", g)
	}
	f.checkNoOrphan(t, 2, g)
}

func TestAttemptGroupEarlyAbortIsNoOutcome(t *testing.T) {
	t.Parallel()
	f := newFakeGroup_internal(2, 0)
	aborts := make(chan int, 1)
	done := runGroupAsync_internal(context.Background(), 2, nil, aborts, f)
	f.await(t, "a0", "a1")
	aborts <- 0
	f.attempts[1] <- attemptEnd{Out: Outcome{Result: "fail", Reason: "tests red"}}
	g := <-done
	if g.Winner != -1 || !strings.Contains(g.Out.Reason, "tests red") {
		t.Fatalf("want the other attempt's fail (an abort says nothing), got %+v", g)
	}
	f.checkNoOrphan(t, 2, g)
	if !f.cancelled["a0"] {
		t.Fatalf("want the aborted attempt cancelled, got %v", f.cancelled)
	}
}

func TestPlanAttemptsFillsIdleLanesOnly(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		want     int
		auto, ok bool
		l        Lanes
		held, n  int
	}{
		{4, true, true, Lanes{Admitted: 32, Active: 10}, 0, 4},
		{4, true, true, Lanes{Admitted: 32, Active: 30}, 0, 2},
		{4, true, true, Lanes{Admitted: 32, Active: 32, Queued: 3}, 0, 1},
		{4, true, true, Lanes{Admitted: 32, Active: 2}, 31, 1}, // the worker's own attempts hold more than inky shows
		{4, true, false, Lanes{}, 0, 1},
		{3, false, false, Lanes{}, 0, 3},
		{3, false, true, Lanes{Admitted: 8, Active: 7}, 0, 1},
	} {
		if got := planAttempts_internal(c.want, c.auto, c.l, c.ok, c.held); got != c.n {
			t.Fatalf("planAttempts(%+v) = %d, want %d", c, got, c.n)
		}
	}
	for _, c := range []struct {
		want     int
		auto, ok bool
		l        Lanes
		m        int
	}{
		{0, false, true, Lanes{Admitted: 32}, 0},
		{3, true, true, Lanes{Admitted: 32, Active: 32}, 1},
		{3, true, true, Lanes{Admitted: 32, Active: 30}, 2},
		{3, true, false, Lanes{}, 1},
		{2, false, false, Lanes{}, 2},
	} {
		if got := planReviews_internal(c.want, c.auto, c.l, c.ok, 0); got != c.m {
			t.Fatalf("planReviews(%+v) = %d, want %d", c, got, c.m)
		}
	}
}

func TestUltraWidthByClass(t *testing.T) {
	t.Parallel()
	u := Ultra{Attempts: AutoWidth, Reviews: 2, Classes: map[string]UltraWidth{"flash": {Attempts: 2, Reviews: 0}}}
	if a, m, auto, _ := u.widthFor_internal("flash"); a != 2 || m != 0 || !auto {
		t.Fatalf("flash: %d %d %v", a, m, auto)
	}
	if a, m, _, _ := u.widthFor_internal("pro"); a != DefaultMaxAttempts || m != 2 {
		t.Fatalf("pro: %d %d", a, m)
	}
	if (Ultra{}).On() || (Ultra{Attempts: 1}).On() || !(Ultra{Reviews: 1}).On() {
		t.Fatal("On: the zero value and one attempt are off")
	}
}

func TestParseLanesAndWidth(t *testing.T) {
	t.Parallel()
	l, err := ParseLanes([]byte(`{"active_lanes":3,"inflight":3,"max_admitted_lanes":32,"ok":true,"queued_requests":1}`))
	if err != nil || l != (Lanes{Admitted: 32, Active: 3, Queued: 1}) {
		t.Fatalf("ParseLanes: %+v %v", l, err)
	}
	if _, err := ParseLanes([]byte(`{"ok":true}`)); err == nil {
		t.Fatal("a /health with no lane count was read as one")
	}
	for in, want := range map[string][2]int{"": {0, 0}, "3": {3, 0}, "auto": {AutoWidth, 0}, "auto:6": {AutoWidth, 6}} {
		n, c, err := ParseWidth("attempts", in)
		if err != nil || n != want[0] || c != want[1] {
			t.Fatalf("ParseWidth(%q) = %d %d %v", in, n, c, err)
		}
	}
	for _, bad := range []string{"-1", "x", "auto:0", "65"} {
		if _, _, err := ParseWidth("attempts", bad); err == nil {
			t.Fatalf("ParseWidth(%q) was not refused", bad)
		}
	}
}

func TestAddCostSumsTokens(t *testing.T) {
	t.Parallel()
	a := Cost{MicroUSD: 10, Priced: true, Usage: "input=100 output=5 model=inky/inkling-2-mini charged=0.01"}
	b := Cost{MicroUSD: 20, Usage: "input=50 cache_read=7 model=inky/inkling-2-mini charged=0.02"}
	got := addCost_internal(a, b)
	if got.MicroUSD != 30 || !got.Priced || got.Usage != "input=150 cache_read=7 output=5 model=inky/inkling-2-mini charged=0.030000" {
		t.Fatalf("addCost = %+v", got)
	}
	if addCost_internal(Cost{}, b) != b {
		t.Fatal("adding to nothing changed the cost")
	}
}

// A restart sweeps the attempts a dead worker of its row left: every
// process ended and every directory removed; another row's are left.
func TestRestartSweepsAttemptsLeftByADeadWorker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var mu sync.Mutex
	var killed []string
	r, err := NewRunner(Runner{RootDir: root, Now: testClock_internal(), Sleep: noSleep_internal,
		KillJob: func(d string) (int, error) { mu.Lock(); killed = append(killed, d); mu.Unlock(); return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	mine, theirs := filepath.Join(root, AttemptsDir, "p1.w1"), filepath.Join(root, AttemptsDir, "p2.w1")
	for _, d := range []string{filepath.Join(mine, "a1", "repo"), filepath.Join(mine, "a2r1s1", "home"), filepath.Join(theirs, "a1")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	empty, unnamed := filepath.Join(root, AttemptsDir, "p3.w1"), filepath.Join(root, AttemptsDir, "p4.w1")
	for _, d := range []string{empty, filepath.Join(unnamed, "a1")} { // a start that died before naming its row; one of unknown row
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(mine, attemptRowFile), []byte("amd-1.ds\n"), 0o600)
	_ = os.WriteFile(filepath.Join(theirs, attemptRowFile), []byte("other.ds\n"), 0o600)
	r.killLeftovers_internal("amd-1.ds")
	if _, err := os.Stat(mine); !os.IsNotExist(err) {
		t.Fatalf("the row's attempts were not removed: %v", err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Fatalf("another row's attempts were touched: %v", err)
	}
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Fatalf("an empty attempts root with no row was left: %v", err)
	}
	if _, err := os.Stat(unnamed); err != nil {
		t.Fatalf("a non-empty attempts root naming no row was removed: %v", err)
	}
	slices.Sort(killed)
	if want := []string{filepath.Join(mine, "a1"), filepath.Join(mine, "a2r1s1")}; !slices.Equal(killed, want) {
		t.Fatalf("ended %v, want %v", killed, want)
	}
	if err := jobDirOfRoot_internal(root, filepath.Join(mine, "a1")); err != nil {
		t.Fatalf("an attempt directory is a job directory of the worker: %v", err)
	}
	if err := jobDirOfRoot_internal(root, mine); err == nil {
		t.Fatal("a whole consumer's attempts root was taken for one job's directory")
	}
}
