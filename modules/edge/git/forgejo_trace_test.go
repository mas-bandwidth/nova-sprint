package git

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/modules/edge/forgejo/forgejotest"
)

// The walk tla/ForgejoLandTrace.tla checks against tla/ForgejoLand.tla
// (tla/make-traces.sh, group edge): LandPass for streams a and b, one head
// each, onto one base main, through forgejo.Client against forgejotest
// (Forgejo in memory: required check, block-on-outdated-branch,
// head_commit_id) over the git fake. Inside the window between a pass's
// last read and Forgejo's answer to its merge (the fake's Before hook on
// the merge call) the walk pushes the head, posts its checks, or runs the
// other stream's whole pass. Each record is read back from the walk: the
// base's merges, each head's base, version and checks, the gate, the merges
// made, and the code's answer.

const (
	fjtRepo  = "https://forge.test/o/r.git"
	fjtAPI   = "https://forge.test/api/v1"
	fjtCheck = "ci / test (pull_request)"
	fjtMax   = 4 // tla/ForgejoLand*.cfg MaxVer
)

var fjtLanders = []string{"a", "b"}

// fjtMerge is one merge as the model records it.
type fjtMerge struct {
	l               string
	on, at, ver, gv int
	ci              string
}

// fjtStep is one record: the step, its lander and argument, and the state.
type fjtStep struct {
	action, lander, arg string
	base                int
	on, ver, gver       map[string]int
	ci                  map[string]string
	gated, done         map[string]bool
	merged              []fjtMerge
	said                string
}

// fjtLander is a stream's landing as the walk keeps it: its card branch's
// tip, the head CI checks (the card's head on rung 1, the group branch's
// on rung 2), the base merges that head contains, its version and checks.
type fjtLander struct {
	card, cur string
	rung2     bool
	on, ver   int
	gver      int
	ci        string
	gated     bool
	done      bool
}

type fjtWalk struct {
	t       *testing.T
	f       *Fake
	srv     *forgejotest.Server
	c       *forgejo.Client
	rng     *rand.Rand
	base    int
	ls      map[string]*fjtLander
	merged  []fjtMerge
	steps   []fjtStep
	files   int
	depth   int      // a pass run inside another's window runs no window of its own
	passing []string // the landers whose passes are running, innermost last
	seen    map[string]bool
}

// fakeForgejoGit is the git fake as forgejotest's Git: a merge is a merge
// commit of the head and the base's tip (Forgejo's "merge" style).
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
	m, err := g.f.MergeGroup(context.Background(), "", head, []string{tip})
	if err != nil || m.Kind != MergeOK {
		return "", fmt.Errorf("merge of %s onto %s: %v %s", head, tip, err, m.Reason)
	}
	g.f.SetOriginRef(base, m.SHA)
	return m.SHA, nil
}
func (g fakeForgejoGit) Tree(sha string) string {
	g.f.world.mu.Lock()
	defer g.f.world.mu.Unlock()
	return g.f.world.commits[sha].Tree
}

func newFJTWalk(t *testing.T, seed uint64) *fjtWalk {
	t.Helper()
	f := NewFake(nil)
	root := f.AddCommit("", map[string]string{"README": "r"}, "main")
	srv := forgejotest.New("tok-trace")
	srv.Repos["o/r"] = &forgejotest.Repo{Push: true, Pull: true, AllowMerge: true, Git: fakeForgejoGit{f},
		Rules: []forgejotest.Rule{{Name: "main", StatusCheck: true, Contexts: []string{fjtCheck}, BlockOutdated: true}}}
	c, err := forgejo.New(forgejo.Config{API: fjtAPI, Token: "tok-trace", TokenName: "FORGEJO_TOKEN_FORGE_TEST", Transport: srv, Now: func() int64 { return 1000 }})
	if err != nil {
		t.Fatal(err)
	}
	w := &fjtWalk{t: t, f: f, srv: srv, c: c, rng: rand.New(rand.NewPCG(seed, 2026)), ls: map[string]*fjtLander{}, seen: map[string]bool{}}
	for _, l := range fjtLanders {
		card := w.commit(root, l)
		f.SetOriginRef("sprint/"+l+"/c1", card)
		w.ls[l] = &fjtLander{card: card, cur: card, ver: 1, ci: "none"}
	}
	srv.Before = w.window
	w.record("Init", "-", "-", "none")
	return w
}

// commit is a new commit on parent changing lander l's own file.
func (w *fjtWalk) commit(parent, l string) string {
	w.files++
	return w.f.AddCommit(parent, map[string]string{l + ".txt": strconv.Itoa(w.files)}, "")
}

func (w *fjtWalk) record(action, lander, arg, said string) {
	st := fjtStep{action: action, lander: lander, arg: arg, base: w.base, on: map[string]int{}, ver: map[string]int{}, gver: map[string]int{},
		ci: map[string]string{}, gated: map[string]bool{}, done: map[string]bool{}, merged: slices.Clone(w.merged), said: said}
	for _, l := range fjtLanders {
		x := w.ls[l]
		st.on[l], st.ver[l], st.gver[l], st.ci[l], st.gated[l], st.done[l] = x.on, x.ver, x.gver, x.ci, x.gated, x.done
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

// canPass is whether the model allows l's pass now: not merged, not in a
// window, and a rebuild only below MaxVer.
func (w *fjtWalk) canPass(l string) bool {
	x := w.ls[l]
	return !x.done && !x.gated && (x.on == w.base || x.ver < fjtMax)
}

// window is the fake's Before hook: on a merge call, l's pass has gated
// its head; record it, then perhaps push l, post checks, or run the other
// stream's pass, before Forgejo answers.
func (w *fjtWalk) window(method, p string) (int, string, bool) {
	if method != "POST" || !strings.HasSuffix(p, "/merge") {
		return 0, "", false
	}
	l := w.gate()
	if w.depth > 1 {
		return 0, "", false
	}
	for range w.rng.IntN(3) {
		var steps []func()
		if w.canPush(l) {
			steps = append(steps, func() { w.push(l); w.seen["a push in the window"] = true })
		}
		for _, o := range fjtLanders {
			for _, r := range w.ciArgs(o) {
				steps = append(steps, func() { w.ci(o, r) })
			}
			if o != l && w.canPass(o) { // weighted: another landing in the window is the race the outdated block closes
				steps = append(steps, func() { w.pass(o); w.seen["a pass in the window"] = true })
			}
		}
		if len(steps) > 0 {
			steps[w.rng.IntN(len(steps))]()
		}
	}
	return 0, "", false
}

// gate records the innermost running pass as gated (its merge call).
func (w *fjtWalk) gate() string {
	l := w.passing[len(w.passing)-1]
	x := w.ls[l]
	x.gated, x.gver = true, x.ver
	w.record("Pass", l, "-", "gated")
	return l
}

// pass is one LandPass of l's head; the record is its outcome, or (when
// it reached the merge) the window's records and then Forgejo's answer.
func (w *fjtWalk) pass(l string) {
	x := w.ls[l]
	w.depth++
	w.passing = append(w.passing, l)
	defer func() { w.depth--; w.passing = w.passing[:len(w.passing)-1] }()
	before := len(w.steps)
	res, err := LandPass(context.Background(), w.f, w.c, LandRequest{Repo: fjtRepo, Stream: l, Base: "main", Heads: []string{x.card}, Branches: []string{"sprint/" + l + "/c1"}})
	if err != nil {
		w.t.Fatalf("LandPass %s: %v", l, err)
	}
	merged := x.gated
	x.gated = false
	if merged {
		said := ""
		switch {
		case res.Outcome == OutcomeLanded:
			said = "ok"
			w.merged = append(w.merged, fjtMerge{l: l, on: x.on, at: w.base, ver: x.ver, gv: x.gver, ci: x.ci})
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
		w.seen["merge "+said] = true
		w.record("Merge", l, "-", said)
		return
	}
	if len(w.steps) != before {
		w.t.Fatalf("a pass that made no merge call recorded steps")
	}
	if res.GatedSHA != "" && res.GatedSHA != x.cur { // rung 2: the group branch built on the base's tip
		x.cur, x.rung2, x.on, x.ver, x.ci = res.GatedSHA, true, w.base, x.ver+1, "none"
		w.seen["a rebuild"] = true
		w.record("Pass", l, "-", "rebuilt")
		return
	}
	said := map[LandOutcome]string{OutcomeAbsent: "absent", OutcomePending: "pending", OutcomeRed: "red"}[res.Outcome]
	if said == "" {
		w.t.Fatalf("a pass of %s answered %s (%s), which the model does not name", l, res.Outcome, res.Reason)
	}
	w.record("Pass", l, "-", said)
}

func (w *fjtWalk) tla() string {
	fnI := func(m map[string]int) string {
		p := make([]string, len(fjtLanders))
		for i, l := range fjtLanders {
			p[i] = fmt.Sprintf("%s |-> %d", l, m[l])
		}
		return "[" + strings.Join(p, ", ") + "]"
	}
	fnS := func(m map[string]string) string {
		p := make([]string, len(fjtLanders))
		for i, l := range fjtLanders {
			p[i] = fmt.Sprintf("%s |-> %q", l, m[l])
		}
		return "[" + strings.Join(p, ", ") + "]"
	}
	fnB := func(m map[string]bool) string {
		p := make([]string, len(fjtLanders))
		for i, l := range fjtLanders {
			p[i] = fmt.Sprintf("%s |-> %s", l, strings.ToUpper(strconv.FormatBool(m[l])))
		}
		return "[" + strings.Join(p, ", ") + "]"
	}
	var b strings.Builder
	b.WriteString("------------------------- MODULE ForgejoLandTraceLog -------------------------\n")
	b.WriteString("\\* Generated by modules/edge/git/forgejo_trace_test.go; do not edit.\n")
	b.WriteString("EXTENDS Naturals, Sequences\nTraceLog == <<\n")
	for i, s := range w.steps {
		ms := make([]string, len(s.merged))
		for j, m := range s.merged {
			ms[j] = fmt.Sprintf("[l |-> %q, on |-> %d, at |-> %d, ver |-> %d, gver |-> %d, ci |-> %q]", m.l, m.on, m.at, m.ver, m.gv, m.ci)
		}
		comma := ","
		if i == len(w.steps)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "  [i |-> %d, action |-> %q, lander |-> %q, arg |-> %q, base |-> %d, on |-> %s, ver |-> %s, ci |-> %s, gated |-> %s, gver |-> %s, done |-> %s, merged |-> {%s}, said |-> %q]%s\n",
			i+1, s.action, s.lander, s.arg, s.base, fnI(s.on), fnI(s.ver), fnS(s.ci), fnB(s.gated), fnI(s.gver), fnB(s.done), strings.Join(ms, ", "), s.said, comma)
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
// quarter of the seeds; a walk takes milliseconds). Together the seeds see every answer of Forgejo's
// merge (merged, behind, a check not green, a head moved), a rebuild on a
// moved base, and pushes and passes in the window before a merge.
func TestForgejoLandTraceWalk(t *testing.T) {
	t.Parallel()
	seeds := 128
	if testing.Short() {
		seeds = 32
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
				if w.canPass(l) {
					steps = append(steps, func() { w.pass(l) }, func() { w.pass(l) })
				}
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
	for _, s := range []string{"merge ok", "merge behind", "merge checks", "merge head", "a rebuild", "a push in the window", "a pass in the window"} {
		if !seen[s] {
			t.Errorf("no walk had %s", s)
		}
	}
}

// forgejoLandTraceCfg is tla/ForgejoLandTrace.cfg after its expect line.
const forgejoLandTraceCfg = `CONSTANTS
  Landers = {"a", "b"}
  MaxVer = 4
  Break = "none"

SPECIFICATION TraceSpec
CHECK_DEADLOCK FALSE

INVARIANTS
  TypeOK
  NeverMergedRed
  NeverMergedUngated
  NeverMergedOutdated

PROPERTY TraceMatched
`

// TestForgejoLandTraceRefusesDivergence holds the breaker: a gated, then
// b merged in a's window, and Forgejo refused a's merge as behind the base;
// the same trace with that merge accepted, as a forge with no
// block-on-outdated-branch would. The model must refuse the forged record;
// the trace is the fixture tla/traces/forgejoland-breaker, checked by
// tla/make-traces.sh.
func TestForgejoLandTraceRefusesDivergence(t *testing.T) {
	t.Parallel()
	w := newFJTWalk(t, 1)
	w.srv.Before = nil
	w.ci("a", "green")
	w.ci("b", "green")
	// a's merge call: b lands in its window
	w.srv.Before = func(method, p string) (int, string, bool) {
		if method != "POST" || !strings.HasSuffix(p, "/merge") {
			return 0, "", false
		}
		if w.gate() == "a" {
			w.pass("b")
		}
		return 0, "", false
	}
	w.pass("a")
	last := w.steps[len(w.steps)-1]
	if last.action != "Merge" || last.lander != "a" || last.said != "behind" {
		t.Fatalf("a's merge after b's: %+v; want refused behind", last)
	}
	forged := &w.steps[len(w.steps)-1]
	forged.said, forged.base, forged.done = "ok", 2, map[string]bool{"a": true, "b": true}
	forged.merged = append(slices.Clone(forged.merged), fjtMerge{l: "a", on: 0, at: 1, ver: 1, gv: 1, ci: "green"})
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
