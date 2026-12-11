package verbs

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// The walk tla/StreamMoveTrace.tla checks against tla/StreamMove.tla
// (tla/make-traces.sh, group verbs): `stream set --repo` on store.Fake and
// the fake origin, and the sprint around it (takes, pushes, finishes,
// withdrawals, landings, branches copied to the new repository, the new
// repository made readable, the old one deleted) written to the same store
// and origin. Each record carries the state read back after the step.

var moveCards = []string{"p1", "p2"}

// moveStep is one record: the step, its card ("-" for none), ok (Move:
// the code moved the stream; Settle: landed), and the state after it.
type moveStep struct {
	action, card string
	ok           bool
	repo         string
	phase, pin   map[string]string
	headed       map[string]bool
	at           map[string][]string // "old", "new" -> the cards whose branch is there
	readable     bool
	said         string
}

// moveWalk is stream s with producers p1 and p2 ready at o/r (no head, no
// consumer); the new repository is newRepo, empty. pin is the address
// each attempt or landing in flight holds: the stream's repository when it
// was taken or merged, as the take receipt and the land request name it.
type moveWalk struct {
	t       *testing.T
	w       *world
	pin     map[string]string
	attempt map[string]int
	steps   []moveStep
	n       int
}

func newMoveWalk(t *testing.T) *moveWalk {
	t.Helper()
	s := sprint()
	s.Cards = map[string]store.Card{}
	for _, c := range moveCards {
		s.Cards[c] = store.Card{ID: c, Kind: "producer", Stream: "s", State: "ready", Gen: 1, Tier: "pro", Priority: "normal", Brief: "tier: pro", Branch: "sprint/s/" + c}
	}
	m := &moveWalk{t: t, w: worldFrom(t, s), pin: map[string]string{}, attempt: map[string]int{}}
	m.w.origin.tips = map[string]string{"o/r main": base} // no card branch anywhere yet
	m.record("Init", "-", false, "none")
	return m
}

// url is the clone address of repository r ("old" or "new").
func (m *moveWalk) url(r string) string {
	if r == "new" {
		return newRepo
	}
	return "o/r"
}

// sha is card c's pushed head: one per card, so a branch's tip is its head.
func moveSHA(c string) string { return strings.Repeat(c[1:], 40) }

func (m *moveWalk) apply(ws ...store.Write) {
	m.t.Helper()
	m.n++
	applyTest(m.t, m.w.f, store.Op{ID: "walk." + strconv.Itoa(m.n), Epoch: 1, Actor: "carol", Kind: "walk", At: t0, Writes: ws})
}

func (m *moveWalk) record(action, card string, ok bool, said string) {
	m.t.Helper()
	snap := m.w.snap(m.t)
	st := moveStep{action: action, card: card, ok: ok, repo: "old", phase: map[string]string{}, pin: map[string]string{}, headed: map[string]bool{},
		at: map[string][]string{}, said: said}
	if snap.Streams["s"].Repo == newRepo {
		st.repo = "new"
	}
	for _, c := range moveCards {
		k := snap.Cards[c]
		st.phase[c] = map[string]string{"ready": "rest", "working": "working", "merging": "merging", "landed": "landed"}[k.State]
		if st.phase[c] == "" {
			m.t.Fatalf("producer %s is %s, a state the walk never makes", c, k.State)
		}
		st.headed[c] = k.Head != ""
		st.pin[c] = "none"
		if st.phase[c] == "working" || st.phase[c] == "merging" {
			st.pin[c] = m.pin[c]
		}
		for _, r := range []string{"old", "new"} {
			if _, ok := m.w.origin.tips[m.url(r)+" sprint/s/"+c]; ok {
				st.at[r] = append(st.at[r], c)
			}
		}
	}
	_, st.readable = m.w.origin.tips[newRepo+" main"]
	m.steps = append(m.steps, st)
}

func (m *moveWalk) last() moveStep { return m.steps[len(m.steps)-1] }

func (m *moveWalk) has(r, c string) bool {
	_, ok := m.w.origin.tips[m.url(r)+" sprint/s/"+c]
	return ok
}

func (m *moveWalk) take(c string) {
	m.attempt[c]++
	id := fmt.Sprintf("%s.w%d", c, m.attempt[c])
	m.pin[c] = m.last().repo
	holder := map[string]string{"p1": "alice", "p2": "bob"}[c]
	m.apply(store.PutCard{ID: id, Kind: "work", Of: c, Stream: "s", Attempt: m.attempt[c], Holder: holder, Tier: "pro", Brief: "do " + c},
		store.SetCardState{Card: c, State: "working"}, store.SetCardBranch{Card: id, Branch: "sprint/s/" + c})
	m.apply(store.SetCardState{Card: id, State: "working"})
	m.record("Take", c, false, "none")
}

func (m *moveWalk) consumer(c string) string { return fmt.Sprintf("%s.w%d", c, m.attempt[c]) }

func (m *moveWalk) push(c string) {
	m.w.origin.tips[m.url(m.pin[c])+" sprint/s/"+c] = moveSHA(c)
	m.record("Push", c, false, "none")
}

// finish is admitted only with the head at the stream's repository, as
// finish reads it (headReady): the walk finishes only then.
func (m *moveWalk) finish(c string) {
	ws := []store.Write{store.SetCardState{Card: m.consumer(c), State: "done"}, store.SetCardState{Card: c, State: "ready"}}
	if !m.last().headed[c] { // a card's pushed head is one sha: a second finish records it again
		ws = append(ws, store.SetCardHead{Card: c, Head: moveSHA(c)})
	}
	m.apply(ws...)
	m.record("Finish", c, false, "none")
}

func (m *moveWalk) withdraw(c string) {
	m.apply(store.SetCardState{Card: m.consumer(c), State: "fail"}, store.SetCardState{Card: c, State: "ready"})
	m.record("Withdraw", c, false, "none")
}

func (m *moveWalk) merge(c string) {
	m.pin[c] = m.last().repo
	m.apply(store.SetCardState{Card: c, State: "merging"})
	m.record("Merge", c, false, "none")
}

func (m *moveWalk) settle(c string, landed bool) {
	m.apply(store.SetCardState{Card: c, State: map[bool]string{true: "landed", false: "ready"}[landed]})
	m.record("Settle", c, landed, "none")
}

func (m *moveWalk) mirror(c string) {
	m.w.origin.tips[newRepo+" sprint/s/"+c] = m.w.origin.tips["o/r sprint/s/"+c]
	m.record("Mirror", c, false, "none")
}

func (m *moveWalk) ready() {
	m.w.origin.tips[newRepo+" main"] = base
	m.record("Ready", "-", false, "none")
}

func (m *moveWalk) lose() {
	for _, c := range moveCards {
		delete(m.w.origin.tips, "o/r sprint/s/"+c)
	}
	m.record("Lose", "-", false, "none")
}

// moveAnswer is the move's answer as tla/StreamMove.tla's Answer gives it,
// read from the verb's output.
func moveAnswer(t *testing.T, r Result) string {
	t.Helper()
	switch {
	case r.Exit == 0 && strings.Contains(r.Output, "STREAM s repo="+newRepo+" (was o/r)"):
		return "ok"
	case strings.Contains(r.Output, "has work in flight at its repository"), strings.Contains(r.Output, "has cards merging"):
		return "pinned"
	case strings.Contains(r.Output, "branch main is not at "+newRepo+"'s origin"):
		return "unreadable"
	case strings.Contains(r.Output, "recorded heads of stream s's cards are not at "+newRepo):
		return "unreachable"
	}
	t.Fatalf("stream set --repo answered what the model does not name (exit %d):\n%s", r.Exit, r.Output)
	return ""
}

func (m *moveWalk) move() bool {
	m.t.Helper()
	r := m.w.do("carol", "stream", "set", "s", "--repo", newRepo)
	said := moveAnswer(m.t, r)
	m.record("Move", "-", said == "ok", said)
	return said == "ok"
}

func (m *moveWalk) tla() string {
	fn := func(f func(c string) string) string {
		parts := make([]string, len(moveCards))
		for i, c := range moveCards {
			parts[i] = c + " |-> " + f(c)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	set := func(cs []string) string {
		q := make([]string, len(cs))
		for i, c := range cs {
			q[i] = strconv.Quote(c)
		}
		return "{" + strings.Join(q, ", ") + "}"
	}
	var b strings.Builder
	b.WriteString("------------------------- MODULE StreamMoveTraceLog -------------------------\n")
	b.WriteString("\\* Generated by modules/verbs/streammove_trace_test.go; do not edit.\n")
	b.WriteString("EXTENDS Naturals, Sequences\nTraceLog == <<\n")
	for i, s := range m.steps {
		comma := ","
		if i == len(m.steps)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "  [i |-> %d, action |-> %q, card |-> %q, ok |-> %s, repo |-> %q, phase |-> %s, pin |-> %s, headed |-> %s, at |-> [old |-> %s, new |-> %s], readable |-> %s, said |-> %q]%s\n",
			i+1, s.action, s.card, strings.ToUpper(strconv.FormatBool(s.ok)), s.repo,
			fn(func(c string) string { return strconv.Quote(s.phase[c]) }), fn(func(c string) string { return strconv.Quote(s.pin[c]) }),
			fn(func(c string) string { return strings.ToUpper(strconv.FormatBool(s.headed[c])) }),
			set(s.at["old"]), set(s.at["new"]), strings.ToUpper(strconv.FormatBool(s.readable)), s.said, comma)
	}
	b.WriteString(">>\n=============================================================================\n")
	return b.String()
}

// write puts the trace under NOVA_TRACE_DIR/<name>, when that is set; with
// cfg "" the trace is checked with tla/StreamMoveTrace.cfg.
func (m *moveWalk) write(name, cfg string) {
	m.t.Helper()
	dir := os.Getenv("NOVA_TRACE_DIR")
	if dir == "" {
		return
	}
	sub := filepath.Join(dir, name)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "StreamMoveTraceLog.tla"), []byte(m.tla()), 0o644); err != nil {
		m.t.Fatal(err)
	}
	if cfg == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(sub, "StreamMoveTrace.cfg"), []byte(cfg), 0o644); err != nil {
		m.t.Fatal(err)
	}
}

// moveWalkSteps is each walk's length.
const moveWalkSteps = 40

// TestStreamMoveTraceWalk walks a move and the sprint around it at random
// and writes each walk's trace for TLC (per commit, -short, a quarter of
// the seeds: a walk takes milliseconds). Together the seeds walk every answer of the move, and work
// taken, finished and landed at the new repository after it.
func TestStreamMoveTraceWalk(t *testing.T) {
	t.Parallel()
	seeds := 32
	if testing.Short() {
		seeds = 8
	}
	seen := map[string]bool{}
	for seed := 1; seed <= seeds; seed++ {
		m := newMoveWalk(t)
		rng := rand.New(rand.NewPCG(uint64(seed), 2026))
		for range moveWalkSteps {
			now := m.last()
			// the steps enabled now, each once (the move once in four rounds,
			// so the work around it builds heads first); one is taken
			var steps []func()
			if now.repo == "old" && rng.IntN(4) == 0 {
				steps = append(steps, func() {
					if m.move() {
						seen["a move"] = true
						seen["a move carrying a head"] = seen["a move carrying a head"] || now.headed["p1"] || now.headed["p2"]
					} else {
						seen["refused "+m.last().said] = true
					}
				})
			}
			for _, c := range moveCards {
				switch now.phase[c] {
				case "rest":
					steps = append(steps, func() {
						m.take(c)
						seen["work taken after a move"] = seen["work taken after a move"] || now.repo == "new"
					})
					if now.headed[c] {
						steps = append(steps, func() { m.merge(c) })
					}
				case "working":
					steps = append(steps, func() { m.push(c) }, func() { m.withdraw(c) })
					if m.has(now.repo, c) {
						steps = append(steps, func() {
							m.finish(c)
							seen["work finished after a move"] = seen["work finished after a move"] || now.repo == "new"
						})
					}
				case "merging":
					steps = append(steps, func() { m.settle(c, rng.IntN(2) == 0) })
				}
				if m.has("old", c) && !m.has("new", c) && rng.IntN(3) == 0 { // rarer, so a move meets a head not copied yet
					steps = append(steps, func() { m.mirror(c) })
				}
			}
			if !now.readable && rng.IntN(3) == 0 { // rarer, so a move meets the new repository unready
				steps = append(steps, m.ready)
			}
			if len(now.at["old"]) > 0 && rng.IntN(8) == 0 {
				steps = append(steps, m.lose)
			}
			if len(steps) > 0 {
				steps[rng.IntN(len(steps))]()
			}
		}
		m.write(fmt.Sprintf("streammove-walk-%d", seed), "")
	}
	for _, s := range []string{"a move", "a move carrying a head", "refused pinned", "refused unreadable", "refused unreachable", "work taken after a move", "work finished after a move"} {
		if !seen[s] {
			t.Fatalf("no walk had %s", s)
		}
	}
}

// streamMoveTraceCfg is tla/StreamMoveTrace.cfg after its expect line.
const streamMoveTraceCfg = `CONSTANTS
  Cards = {"p1", "p2"}
  Break = "none"

SPECIFICATION TraceSpec
CHECK_DEADLOCK FALSE

INVARIANTS
  TypeOK
  InFlightAtStream
  HeadsAtStream

PROPERTY TraceMatched
`

// TestStreamMoveTraceRefusesDivergence holds the breaker: p1 taken at the
// old repository and the move refused on the code, then the same trace
// with that move accepted, as a move with no check of work in flight
// would. The model must refuse the forged record; the trace is the
// fixture tla/traces/streammove-breaker, checked by tla/make-traces.sh.
func TestStreamMoveTraceRefusesDivergence(t *testing.T) {
	t.Parallel()
	m := newMoveWalk(t)
	m.ready()
	m.take("p1")
	if m.move() {
		t.Fatal("a move was accepted with p1's attempt in flight at the old repository")
	}
	forged := &m.steps[len(m.steps)-1]
	forged.ok, forged.repo, forged.said = true, "new", "ok" // a move with no check of work in flight
	cfg := fmt.Sprintf("\\* Generated by modules/verbs/streammove_trace_test.go; do not edit.\n\\* expect: forbidden at %d\n", len(m.steps)) + streamMoveTraceCfg
	m.write("streammove-breaker", cfg)
	for name, got := range map[string]string{"StreamMoveTraceLog.tla": m.tla(), "StreamMoveTrace.cfg": cfg} {
		want, err := os.ReadFile(filepath.Join("..", "..", "tla", "traces", "streammove-breaker", name))
		if err != nil || string(want) != got {
			t.Fatalf("tla/traces/streammove-breaker/%s is stale (%v): run this test with NOVA_TRACE_DIR=tla/traces and commit it", name, err)
		}
	}
	if own, err := os.ReadFile(filepath.Join("..", "..", "tla", "StreamMoveTrace.cfg")); err != nil || string(own) != "\\* expect: matched\n"+streamMoveTraceCfg {
		t.Fatalf("tla/StreamMoveTrace.cfg is not the cfg the breaker is written with (%v)", err)
	}
}
