package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo/forgejotest"
)

// The walk tla/ForgejoLandTrace.tla checks against tla/ForgejoLand.tla
// (tla/make-traces.sh, group edge): LandPass for streams a and b, one head
// each, onto one base main, through forgejo.Client (MergeOnto) against
// forgejotest (Forgejo in memory: required check, a stored behind-count
// that only a recheck updates, head_commit_id) over the git fake. Two
// windows: before MergeOnto takes the base's lock (the client's BeforeLock
// seam), where pushes, checks, rechecks, an outside merge or the other
// stream's whole pass may come; and after its live read, before Forgejo
// answers the merge call (the fake's Before hook), where only pushes,
// checks, rechecks and an outside merge may come (the lock holds the other
// stream back). Each record is read back from the walk and checked against
// the fake: the base's merges, each head's base, version, checks, rung and
// Forgejo's stored behind-count, the gate and the lock, the merges made,
// and the code's answer.

const (
	fjtRepo  = "https://forge.test/o/r.git"
	fjtAPI   = "https://forge.test/api/v1"
	fjtCheck = "ci / test (pull_request)"
	fjtMax   = 4 // tla/ForgejoLandTrace.cfg MaxVer
	fjtOut   = 1 // and MaxOutside
)

var fjtLanders = []string{"a", "b"}

// fjtMerge is one merge as the model records it.
type fjtMerge struct {
	l               string
	on, at, ver, gv int
	ci              string
	reported        bool
}

// fjtStep is one record: the step, its lander and argument, and the state.
type fjtStep struct {
	action, lander, arg string
	base, outside       int
	on, ver, gver       map[string]int
	ci                  map[string]string
	rung2, stale, gated map[string]bool
	locked, done        map[string]bool
	merged              []fjtMerge
	said                string
}

// fjtLander is a stream's landing as the walk keeps it: its card branch's
// tip, the head CI checks (the card's head on rung 1, the group branch's
// on rung 2), the base merges that head contains, its version, checks,
// Forgejo's stored behind-count of its pull, the gate and the lock.
type fjtLander struct {
	card, cur           string
	rung2, stale        bool
	on, ver, gver       int
	ci                  string
	gated, locked, done bool
}

type fjtWalk struct {
	t       *testing.T
	f       *Fake
	srv     *forgejotest.Server
	c       *forgejo.Client
	rng     *rand.Rand
	base    int
	outside int
	ls      map[string]*fjtLander
	merged  []fjtMerge
	steps   []fjtStep
	files   int
	passing []string // the landers whose passes are running, innermost last
	seen    map[string]bool
	// windows: the BeforeLock and the merge-call hooks open one (false:
	// the breaker plays its own)
	windows bool
}

// fakeForgejoGit is the git fake as forgejotest's Git: a merge is a merge
// commit whose first parent is the base's tip as it is then.
type fakeForgejoGit struct{ f *Fake }

func (g fakeForgejoGit) Tip(b string) (string, bool) {
	sha := g.f.OriginRef(b)
	return sha, sha != ""
}
func (g fakeForgejoGit) IsAncestor(a, d string) bool {
	ok, _ := g.f.IsAncestor(context.Background(), "", a, d)
	return ok
}
func (g fakeForgejoGit) Merge(base, head string) (string, error) {
	tip := g.f.OriginRef(base)
	var sha string
	if g.IsAncestor(tip, head) { // no fast-forward: a merge commit of the tip and the head
		w := g.f.world
		w.mu.Lock()
		hc := w.commits[head]
		sum := sha256.Sum256([]byte("noff\x00" + tip + "\x00" + head))
		sha = hex.EncodeToString(sum[:])[:40]
		w.commits[sha] = FakeCommit{SHA: sha, Parents: []string{tip, head}, Files: hc.Files, Tree: hc.Tree}
		w.originRefs[sha] = sha
		w.mu.Unlock()
	} else {
		m, err := g.f.MergeGroup(context.Background(), "", tip, []string{head})
		if err != nil || m.Kind != MergeOK {
			return "", fmt.Errorf("merge of %s onto %s: %v %s", head, tip, err, m.Reason)
		}
		sha = m.SHA
	}
	g.f.SetOriginRef(base, sha)
	return sha, nil
}
func (g fakeForgejoGit) Tree(sha string) string {
	g.f.world.mu.Lock()
	defer g.f.world.mu.Unlock()
	return g.f.world.commits[sha].Tree
}
func (g fakeForgejoGit) Parents(sha string) []string {
	g.f.world.mu.Lock()
	defer g.f.world.mu.Unlock()
	return slices.Clone(g.f.world.commits[sha].Parents)
}

func newFJTWalk(t *testing.T, seed uint64) *fjtWalk {
	t.Helper()
	f := NewFake(nil)
	root := f.AddCommit("", map[string]string{"README": "r"}, "main")
	srv := forgejotest.New("tok-trace")
	srv.Repos["o/r"] = &forgejotest.Repo{Push: true, Pull: true, AllowMerge: true, Git: fakeForgejoGit{f},
		Rules: []forgejotest.Rule{{Name: "main", StatusCheck: true, Contexts: []string{fjtCheck}, BlockOutdated: true}}}
	w := &fjtWalk{t: t, f: f, srv: srv, rng: rand.New(rand.NewPCG(seed, 2026)), ls: map[string]*fjtLander{}, seen: map[string]bool{}, windows: true}
	c, err := forgejo.New(forgejo.Config{API: fjtAPI, Token: "tok-trace", TokenName: "FORGEJO_TOKEN_FORGE_TEST", Transport: srv, Now: func() int64 { return 1000 }, BeforeLock: w.beforeLock})
	if err != nil {
		t.Fatal(err)
	}
	w.c = c
	for _, l := range fjtLanders {
		card := w.commit(root, l)
		f.SetOriginRef("sprint/"+l+"/c1", card)
		w.ls[l] = &fjtLander{card: card, cur: card, ver: 1, ci: "none"}
	}
	srv.Before = w.mergeCall
	w.record("Init", "-", "-", "none")
	return w
}

// commit is a new commit on parent changing lander l's own file.
func (w *fjtWalk) commit(parent, l string) string {
	w.files++
	return w.f.AddCommit(parent, map[string]string{l + ".txt": strconv.Itoa(w.files)}, "")
}

// pull is lander l's current pull in the fake (nil: not opened yet).
func (w *fjtWalk) pull(l string) *forgejotest.Pull {
	head := "sprint/" + l + "/c1"
	if w.ls[l].rung2 {
		head = GroupBranch(l)
	}
	for _, pr := range w.srv.Repos["o/r"].Pulls {
		if pr.Open && pr.Head == head && pr.Base == "main" {
			return pr
		}
	}
	return nil
}

func (w *fjtWalk) record(action, lander, arg, said string) {
	st := fjtStep{action: action, lander: lander, arg: arg, base: w.base, outside: w.outside, on: map[string]int{}, ver: map[string]int{}, gver: map[string]int{},
		ci: map[string]string{}, rung2: map[string]bool{}, stale: map[string]bool{}, gated: map[string]bool{}, locked: map[string]bool{}, done: map[string]bool{},
		merged: slices.Clone(w.merged), said: said}
	for _, l := range fjtLanders {
		x := w.ls[l]
		if pr := w.pull(l); pr != nil && !x.done && pr.Behind != x.stale {
			w.t.Fatalf("after %s %s: the fake's stored behind-count of %s's pull is %v, the walk's %v", action, lander, l, pr.Behind, x.stale)
		}
		st.on[l], st.ver[l], st.gver[l], st.ci[l] = x.on, x.ver, x.gver, x.ci
		st.rung2[l], st.stale[l], st.gated[l], st.locked[l], st.done[l] = x.rung2, x.stale, x.gated, x.locked, x.done
	}
	w.steps = append(w.steps, st)
}

// push moves l's card branch to a new head on the same base (rung 1 only:
// a rung 2 head is the landing's own group branch).
func (w *fjtWalk) push(l string) {
	x := w.ls[l]
	x.card = w.commit(x.card, l)
	w.f.SetOriginRef("sprint/"+l+"/c1", x.card)
	x.cur, x.ver, x.ci = x.card, x.ver+1, "none"
	w.record("Push", l, "-", "pushed")
}

func (w *fjtWalk) canPush(l string) bool { x := w.ls[l]; return !x.done && !x.rung2 && x.ver < fjtMax }

// ci posts r on l's current head, as Actions does.
func (w *fjtWalk) ci(l, r string) {
	x := w.ls[l]
	state := map[string]string{"pending": "pending", "green": "success", "red": "failure"}[r]
	w.srv.Post("o/r", x.cur, forgejotest.Status{State: state, Context: fjtCheck, Description: "walk", TargetURL: "https://forge.test/o/r/actions/runs/1/jobs/0"})
	x.ci = r
	w.record("CI", l, r, "ci")
}

func (w *fjtWalk) ciArgs(l string) []string {
	x := w.ls[l]
	if x.done || (x.ci != "none" && x.ci != "pending") {
		return nil
	}
	return slices.DeleteFunc([]string{"pending", "green", "red"}, func(r string) bool { return r == x.ci })
}

// recheck is Forgejo's background task recomputing l's pull's count.
func (w *fjtWalk) recheck(l string) {
	x := w.ls[l]
	pr := w.pull(l)
	w.srv.Recheck("o/r", pr.Head)
	x.stale = x.on != w.base
	w.seen["a recheck"] = true
	w.record("Recheck", l, "-", "rechecked")
}

func (w *fjtWalk) canRecheck(l string) bool { return !w.ls[l].done && w.pull(l) != nil }

// outsideMerge is a merge onto main from outside this process.
func (w *fjtWalk) outsideMerge() {
	w.f.AddCommit(w.f.OriginRef("main"), map[string]string{"outside.txt": "o"}, "main")
	w.base++
	w.outside++
	w.record("Outside", "-", "-", "outside")
}

// canPass is whether the model allows l's pass now.
func (w *fjtWalk) canPass(l string) bool {
	x := w.ls[l]
	return !x.done && !x.gated && (x.on == w.base || x.ver < fjtMax)
}

// interleave runs up to two steps; passes only before the lock.
func (w *fjtWalk) interleave(l string, passes bool) {
	for range w.rng.IntN(3) {
		var steps []func()
		if w.canPush(l) {
			steps = append(steps, func() { w.push(l); w.seen["a push in a window"] = true })
		}
		if w.outside < fjtOut && w.rng.IntN(2) == 0 {
			steps = append(steps, func() { w.outsideMerge(); w.seen["an outside merge in a window"] = true })
		}
		for _, o := range fjtLanders {
			for _, r := range w.ciArgs(o) {
				steps = append(steps, func() { w.ci(o, r) })
			}
			if w.canRecheck(o) {
				steps = append(steps, func() { w.recheck(o) })
			}
			if passes && o != l && w.canPass(o) {
				steps = append(steps, func() { w.pass(o); w.seen["a pass before the lock"] = true })
			}
		}
		if len(steps) > 0 {
			steps[w.rng.IntN(len(steps))]()
		}
	}
}

// beforeLock is the client's BeforeLock: the innermost pass gated its
// head; record it, then the window before the lock.
func (w *fjtWalk) beforeLock() {
	l := w.passing[len(w.passing)-1]
	x := w.ls[l]
	x.gated, x.gver = true, x.ver
	w.record("Pass", l, "-", "gated")
	if w.windows && len(w.passing) == 1 {
		w.interleave(l, true)
	}
}

// mergeCall is the fake's Before hook: on the merge call, the pass holds
// the lock and its live read passed; record it, then the window before
// Forgejo answers.
func (w *fjtWalk) mergeCall(method, p string) (int, string, bool) {
	if method != "POST" || !strings.HasSuffix(p, "/merge") {
		return 0, "", false
	}
	l := w.passing[len(w.passing)-1]
	w.ls[l].locked = true
	w.record("Lock", l, "-", "locked")
	if w.windows {
		w.interleave(l, false)
	}
	return 0, "", false
}

// pass is one LandPass of l's head and its records.
func (w *fjtWalk) pass(l string) {
	x := w.ls[l]
	w.passing = append(w.passing, l)
	defer func() { w.passing = w.passing[:len(w.passing)-1] }()
	before := len(w.steps)
	res, err := LandPass(context.Background(), w.f, w.c, LandRequest{Repo: fjtRepo, Stream: l, Base: "main", Heads: []string{x.card}, Branches: []string{"sprint/" + l + "/c1"}})
	if err != nil {
		w.t.Fatalf("LandPass %s: %v", l, err)
	}
	switch {
	case x.locked:
		x.locked, x.gated = false, false
		said := ""
		switch {
		case res.Outcome == OutcomeLanded:
			said = "ok"
			if res.Incident != "" {
				said = "incident"
			}
			w.merged = append(w.merged, fjtMerge{l: l, on: x.on, at: w.base, ver: x.ver, gv: x.gver, ci: x.ci, reported: res.Incident != ""})
			w.base++
			x.done = true
		case res.Outcome == OutcomeBaseMoved && strings.Contains(res.Reason, "behind the base branch"):
			said = "behind"
		case res.Outcome == OutcomeRefused && strings.Contains(res.Reason, "Not all required status checks successful"):
			said = "checks"
		case res.Outcome == OutcomeRefused && strings.Contains(res.Reason, "head out of date"):
			said = "head"
		default:
			w.t.Fatalf("a merge answered %s (%s), which the model does not name", res.Outcome, res.Reason)
		}
		w.seen["commit "+said] = true
		w.record("Commit", l, "-", said)
	case x.gated:
		x.gated = false
		if res.Outcome != OutcomeBaseMoved || res.Stale {
			w.t.Fatalf("a pass refused at its live read answered %s (%s)", res.Outcome, res.Reason)
		}
		w.seen["moved"] = true
		w.record("Lock", l, "-", "moved")
	case len(w.steps) != before:
		w.t.Fatalf("a pass that made no merge call recorded steps")
	case res.GatedSHA != "" && res.GatedSHA != x.cur: // rung 2: the group branch built on the base's tip
		if !x.rung2 {
			x.stale = false // the group branch's pull is opened now: its count computed then
		}
		x.cur, x.rung2, x.on, x.ver, x.ci = res.GatedSHA, true, w.base, x.ver+1, "none"
		w.seen["a rebuild"] = true
		w.record("Pass", l, "-", "rebuilt")
	default:
		said := map[LandOutcome]string{OutcomeAbsent: "absent", OutcomePending: "pending", OutcomeRed: "red"}[res.Outcome]
		if said == "" {
			w.t.Fatalf("a pass of %s answered %s (%s), which the model does not name", l, res.Outcome, res.Reason)
		}
		w.record("Pass", l, "-", said)
	}
}

func (w *fjtWalk) tla() string {
	fn := func(f func(l string) string) string {
		p := make([]string, len(fjtLanders))
		for i, l := range fjtLanders {
			p[i] = l + " |-> " + f(l)
		}
		return "[" + strings.Join(p, ", ") + "]"
	}
	b2s := func(b bool) string { return strings.ToUpper(strconv.FormatBool(b)) }
	var b strings.Builder
	b.WriteString("------------------------- MODULE ForgejoLandTraceLog -------------------------\n")
	b.WriteString("\\* Generated by modules/edge/git/forgejo_trace_test.go; do not edit.\n")
	b.WriteString("EXTENDS Naturals, Sequences\nTraceLog == <<\n")
	for i, s := range w.steps {
		ms := make([]string, len(s.merged))
		for j, m := range s.merged {
			ms[j] = fmt.Sprintf("[l |-> %q, on |-> %d, at |-> %d, ver |-> %d, gver |-> %d, ci |-> %q, reported |-> %s]", m.l, m.on, m.at, m.ver, m.gv, m.ci, b2s(m.reported))
		}
		comma := ","
		if i == len(w.steps)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "  [i |-> %d, action |-> %q, lander |-> %q, arg |-> %q, base |-> %d, outside |-> %d, on |-> %s, ver |-> %s, ci |-> %s, rung2 |-> %s, stale |-> %s, gated |-> %s, gver |-> %s, locked |-> %s, done |-> %s, merged |-> {%s}, said |-> %q]%s\n",
			i+1, s.action, s.lander, s.arg, s.base, s.outside,
			fn(func(l string) string { return strconv.Itoa(s.on[l]) }), fn(func(l string) string { return strconv.Itoa(s.ver[l]) }),
			fn(func(l string) string { return strconv.Quote(s.ci[l]) }), fn(func(l string) string { return b2s(s.rung2[l]) }),
			fn(func(l string) string { return b2s(s.stale[l]) }), fn(func(l string) string { return b2s(s.gated[l]) }),
			fn(func(l string) string { return strconv.Itoa(s.gver[l]) }), fn(func(l string) string { return b2s(s.locked[l]) }),
			fn(func(l string) string { return b2s(s.done[l]) }), strings.Join(ms, ", "), s.said, comma)
	}
	b.WriteString(">>\n=============================================================================\n")
	return b.String()
}

// write puts the trace under NOVA_TRACE_DIR/<name> when that is set; with
// cfg "" it is checked with tla/ForgejoLandTrace.cfg.
func (w *fjtWalk) write(name, cfg string) {
	w.t.Helper()
	dir := os.Getenv("NOVA_TRACE_DIR")
	if dir == "" {
		return
	}
	sub := filepath.Join(dir, name)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "ForgejoLandTraceLog.tla"), []byte(w.tla()), 0o644); err != nil {
		w.t.Fatal(err)
	}
	if cfg != "" {
		if err := os.WriteFile(filepath.Join(sub, "ForgejoLandTrace.cfg"), []byte(cfg), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
}

const fjtWalkSteps = 40

// TestForgejoLandTraceWalk walks two streams landing onto one Forgejo base
// at random and writes each walk's trace for TLC (per commit, -short, a
// quarter of the seeds; a walk takes milliseconds). Together the seeds see
// every answer: a merge, a move at the live read, Forgejo's stale count
// refusing, a check not green, a head moved, an incident (an outside merge
// between the live read and the merge), a rebuild, rechecks, and steps in
// both windows.
func TestForgejoLandTraceWalk(t *testing.T) {
	t.Parallel()
	seeds := 512
	if testing.Short() {
		seeds = 128
	}
	seen := map[string]bool{}
	for seed := 1; seed <= seeds; seed++ {
		w := newFJTWalk(t, uint64(seed))
		for range fjtWalkSteps {
			var steps []func()
			for _, l := range fjtLanders {
				if w.canPush(l) && w.rng.IntN(3) == 0 {
					steps = append(steps, func() { w.push(l) })
				}
				for _, r := range w.ciArgs(l) {
					steps = append(steps, func() { w.ci(l, r) })
				}
				if w.canRecheck(l) && w.rng.IntN(2) == 0 {
					steps = append(steps, func() { w.recheck(l) })
				}
				if w.canPass(l) {
					steps = append(steps, func() { w.pass(l) }, func() { w.pass(l) })
				}
			}
			if w.outside < fjtOut && w.rng.IntN(6) == 0 {
				steps = append(steps, w.outsideMerge)
			}
			if len(steps) == 0 {
				break
			}
			steps[w.rng.IntN(len(steps))]()
		}
		for k := range w.seen {
			seen[k] = true
		}
		w.write(fmt.Sprintf("forgejoland-walk-%d", seed), "")
	}
	for _, s := range []string{"commit ok", "commit incident", "commit behind", "commit checks", "commit head", "moved", "a rebuild", "a recheck",
		"a push in a window", "a pass before the lock", "an outside merge in a window"} {
		if !seen[s] {
			t.Errorf("no walk had %s", s)
		}
	}
}

// forgejoLandTraceCfg is tla/ForgejoLandTrace.cfg after its expect line.
const forgejoLandTraceCfg = `CONSTANTS
  Landers = {"a", "b"}
  MaxVer = 4
  MaxOutside = 1
  Hand = {}
  Break = "none"

SPECIFICATION TraceSpec
CHECK_DEADLOCK FALSE

INVARIANTS
  TypeOK
  NeverMergedRed
  NeverMergedUngated
  NeverUnreported

PROPERTY TraceMatched
`

// TestForgejoLandTraceRefusesDivergence holds the breaker: a and b gated
// on one tip, b lands in a's window before the lock, Forgejo's stored count
// still says a is not behind, and MergeOnto's live read refuses a ("moved");
// the same trace with a's lock forged as passing, as the code before the
// lock and the live read would have let a merge onto a base its CI never
// saw. The model must refuse the forged record; the trace is the fixture
// tla/traces/forgejoland-breaker, checked by tla/make-traces.sh.
func TestForgejoLandTraceRefusesDivergence(t *testing.T) {
	t.Parallel()
	w := newFJTWalk(t, 1)
	w.windows = false
	w.ci("a", "green")
	w.ci("b", "green")
	w.c, _ = forgejo.New(forgejo.Config{API: fjtAPI, Token: "tok-trace", Transport: w.srv, Now: func() int64 { return 1000 }, BeforeLock: func() {
		w.beforeLock()
		if w.passing[len(w.passing)-1] == "a" {
			w.pass("b")
		}
	}})
	w.pass("a")
	last := w.steps[len(w.steps)-1]
	if last.action != "Lock" || last.lander != "a" || last.said != "moved" || last.stale["a"] {
		t.Fatalf("a's lock after b merged: %+v; want moved, Forgejo's count not yet behind", last)
	}
	forged := &w.steps[len(w.steps)-1]
	forged.said = "locked"
	forged.gated = map[string]bool{"a": true, "b": false}
	forged.locked = map[string]bool{"a": true, "b": false}
	cfg := fmt.Sprintf("\\* Generated by modules/edge/git/forgejo_trace_test.go; do not edit.\n\\* expect: forbidden at %d\n", len(w.steps)) + forgejoLandTraceCfg
	w.write("forgejoland-breaker", cfg)
	for name, got := range map[string]string{"ForgejoLandTraceLog.tla": w.tla(), "ForgejoLandTrace.cfg": cfg} {
		want, err := os.ReadFile(filepath.Join("..", "..", "..", "tla", "traces", "forgejoland-breaker", name))
		if err != nil || string(want) != got {
			t.Fatalf("tla/traces/forgejoland-breaker/%s is stale (%v): run this test with NOVA_TRACE_DIR=tla/traces and commit it", name, err)
		}
	}
	if own, err := os.ReadFile(filepath.Join("..", "..", "..", "tla", "ForgejoLandTrace.cfg")); err != nil || string(own) != "\\* expect: matched\n"+forgejoLandTraceCfg {
		t.Fatalf("tla/ForgejoLandTrace.cfg is not the cfg the breaker is written with (%v)", err)
	}
}
