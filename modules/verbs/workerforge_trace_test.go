package verbs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/worker"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/policy"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/roster"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/run"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// The walk tla/WorkerForgeTrace.tla checks against tla/WorkerForge.tla
// (tla/make-traces.sh, group verbs): the run's ticker deals (run.Ticker over
// steps, on store.Fake), each bench's pass is the worker's own
// (worker.Runner.StepRow, a fresh runner per pass, its sprint verbs this
// package's Engine through CLISprintClient.Run), its heartbeat the beat
// verb with the runner's forges, a restart its unhook and hook on a new bus
// session with the token granted or taken, and a forge change stream set
// --forge, also between a pass's next and its take. Each record is one of
// the model's steps and the state after it, read back from the store (the
// stream's forge, each card's holder and whether its take acknowledged it,
// each row's advertised forges) and the walk's own (each worker's
// environment; the forge a pass read and the forge at a take, which the
// worker's job keeps). Read, a pass's look at a card it will take, has no
// store state of its own: its record is the step before the take's.

var wfWorkers = []string{"b1", "b2"}

// wfCards are the producers, each on a stream of its own.
var wfCards = map[string]string{"c1": "gh", "c2": "rb"}

type wfState struct {
	token, adv map[string]string // adv: the TLA set literal
	forge      map[string]string
	holder     map[string]string
	phase      map[string]string
	seen       map[string]string
	takenAt    map[string]string
}

type wfStep struct {
	action, card, row string
	ok                bool
	said              string
	st                wfState
}

type wfWalk struct {
	t       *testing.T
	w       *world
	tk      *run.Ticker
	tokens  map[string]bool
	session map[string]int
	now     time.Time
	takenAt map[string]string // the forge each taken card had at its take
	steps   []wfStep
	// race, when set, is the forge the next take's card's stream is set
	// to between the pass's next and its take.
	race  string
	calls []wfCall        // the sprint verbs the pass running now ran
	raced map[string]bool // the cards whose Read the race recorded, this pass
}

// wfAnswers is a policy that deals every producer to any row, one each.
type wfAnswers struct{}

func (wfAnswers) AnswerContext(_ context.Context, _ policy.Versions, snap store.Snapshot, ro roster.Roster, q policy.Questions) (policy.Answers, []policy.Failure) {
	out := policy.Answers{Version: snap.Policy, Catalog: policy.Catalog{Bench: map[string]string{"pro": "test/pro"}}, Order: map[string][]any{}, Rows: map[policy.RowsQuestion][]string{}, Width: map[string]policy.Width{},
		Limits:   policy.Limits{Bounces: 3, Faults: 3, SameFinding: 3, ReportsPerTick: 100, FleetWidthCap: 4, FlapLimit: 3, EscalateAfter: 2, FrontierAfter: 3, ChainLimit: 3},
		Timeouts: policy.Timeouts{RowSilentGone: 600, RowSilentWithdraw: 1800, LandingStall: 60, Judgement: 3600, RouteRestFor: 1800, Tick: 1, ReadyNag: 1000, ReadyTake: 1000, BaseRegate: []int{120}, Consumer: map[string]int{"pro": 1800}}}
	for _, id := range q.Order {
		out.Order[id] = []any{int64(0), id}
	}
	for _, n := range slices.Sorted(maps.Keys(ro.Workers)) {
		out.Width[n] = policy.Width{Work: 1, Ahead: 1}
	}
	return out, nil
}

type wfHealthy struct{}

func (wfHealthy) Check(context.Context) error { return nil }

// wfGit is the worker's git for a pass the walk ends at its take: every
// call is the pass's stop (the context the take cancelled).
type wfGit struct{ worker.GitOps }

func (wfGit) Fetch(ctx context.Context, _ ...worker.Job) error {
	if ctx.Err() == nil {
		return fmt.Errorf("the walk stages nothing")
	}
	return ctx.Err()
}

func newWFWalk(t *testing.T, tokens map[string]bool, forges map[string]string) *wfWalk {
	t.Helper()
	s := sprint()
	s.Cards = map[string]store.Card{}
	s.Streams = map[string]store.Stream{}
	for i, c := range slices.Sorted(maps.Keys(wfCards)) {
		st := wfCards[c]
		s.Streams[st] = store.Stream{Name: st, Repo: "o/" + st, Base: "main", Mode: "auto", Forge: forges[c], Pos: i + 1}
	}
	s.Rows = map[string]store.Row{"carol": {Name: "carol", State: "up", Session: "s-carol", Role: "coordinator", Gen: 1}}
	h := &wfWalk{t: t, w: worldFrom(t, s), tokens: tokens, session: map[string]int{}, now: t0, takenAt: map[string]string{}}
	w := h.w
	if w.bus.session == nil {
		w.bus.session = map[string]string{}
	}
	w.roster.ro = roster.Roster{Workers: map[string]roster.Worker{}, Kin: map[string]roster.Kin{}, Friends: map[string]bool{}}
	for _, n := range wfWorkers {
		w.roster.ro.Workers[n] = roster.Worker{Name: n, Width: 1, Tiers: []string{"pro"}, Harness: roster.WorkerHarness}
		w.bus.present[n] = true
	}
	w.e.Getenv = func(k string) string {
		if k == store.GitHubCredentialEnv && h.tokens[w.e.Actor] {
			return "walk-token"
		}
		return ""
	}
	for _, st := range wfCards {
		for _, u := range []string{"o/" + st, "https://github.com/o/" + st + ".git"} {
			w.origin.tips[u+" main"] = base
		}
	}
	ws := []store.Write{store.PutPolicy{Kind: "script", Name: "walk.star", Body: "# walk"}, store.SetActivePolicy{Version: 1}}
	for _, c := range slices.Sorted(maps.Keys(wfCards)) {
		ws = append(ws, store.PutCard{ID: c, Kind: "producer", Stream: wfCards[c], Tier: "pro", Brief: "do " + c, Paths: []string{c + ".go"}})
	}
	h.apply("seed", ws...)
	for _, n := range wfWorkers {
		h.hookIn(n)
	}
	tk, err := run.NewTicker(context.Background(), w.f, wfHealthy{}, wfAnswers{}, h.now)
	if err != nil {
		t.Fatal(err)
	}
	h.tk = tk
	h.record("Init", "-", "-", true, "none", nil)
	return h
}

func (h *wfWalk) apply(id string, ws ...store.Write) {
	h.t.Helper()
	r, err := h.w.f.Apply(context.Background(), store.Op{ID: fmt.Sprintf("%s.%d", id, len(h.steps)), Epoch: 1, Actor: "walk", Kind: "test", At: h.now, Writes: ws})
	if err != nil || !r.Accepted {
		h.t.Fatalf("%s: %+v %v", id, r, err)
	}
}

// do is one verb as name; any exit but 0 and 1 fails the walk.
func (h *wfWalk) do(name string, args ...string) Result {
	h.t.Helper()
	r := h.w.do(name, args...)
	if r.Exit != 0 && r.Exit != 1 {
		h.t.Fatalf("%s %v: exit %d:\n%s", name, args, r.Exit, r.Output)
	}
	return r
}

// hookIn is name's hook on a new bus session, then up.
func (h *wfWalk) hookIn(n string) {
	h.t.Helper()
	h.session[n]++
	h.w.bus.session[n] = fmt.Sprintf("s-%s-%d", n, h.session[n])
	if r := h.do(n, "hook", "--role", "worker"); r.Exit != 0 {
		h.t.Fatalf("hook %s:\n%s", n, r.Output)
	}
	if r := h.w.snap(h.t).Rows[n]; r.State != "up" {
		h.apply("up-"+n, store.SetRowState{Row: n, State: "up"})
	}
}

// state reads the model's variables back.
func (h *wfWalk) state(seen map[string]string) wfState {
	snap := h.w.snap(h.t)
	st := wfState{token: map[string]string{}, adv: map[string]string{}, forge: map[string]string{}, holder: map[string]string{}, phase: map[string]string{}, seen: map[string]string{}, takenAt: map[string]string{}}
	for _, n := range wfWorkers {
		st.token[n] = strings.ToUpper(fmt.Sprint(h.tokens[n]))
		var set []string
		for _, f := range []string{"github", "none"} {
			if snap.Rows[n].Forges != "" && store.WorksForge(snap.Rows[n], f) && slices.Contains(strings.Split(snap.Rows[n].Forges, ","), f) {
				set = append(set, fmt.Sprintf("%q", f))
			}
		}
		st.adv[n] = "{" + strings.Join(set, ", ") + "}"
	}
	for c, s := range wfCards {
		st.forge[c] = store.ForgeName(snap.Streams[s].Forge)
		if st.forge[c] == "forgejo" {
			st.forge[c] = "none"
		}
		st.holder[c], st.phase[c], st.seen[c], st.takenAt[c] = "none", "free", "none", "none"
		for _, x := range snap.Cards {
			if x.Of == c && x.Kind == "work" && x.State == card.Working {
				st.holder[c], st.phase[c] = x.Holder, "dealt"
				if _, acked := snap.Cursors[steps.AckCursor(snap.Epoch, x.ID)]; acked {
					st.phase[c], st.takenAt[c] = "taken", h.takenAt[x.ID]
				}
			}
		}
		if f, ok := seen[c]; ok {
			st.phase[c], st.seen[c] = "reading", f
		}
	}
	return st
}

func (h *wfWalk) record(action, c, r string, ok bool, said string, seen map[string]string) {
	h.steps = append(h.steps, wfStep{action: action, card: c, row: r, ok: ok, said: said, st: h.state(seen)})
}

// tick is one run tick: each card it dealt is a Deal record, in id order.
func (h *wfWalk) tick() {
	h.t.Helper()
	h.now = h.now.Add(time.Second)
	before := h.steps[len(h.steps)-1].st
	present := append(slices.Clone(wfWorkers), "carol")
	heads := map[string]string{}
	for _, s := range wfCards {
		heads[s] = base
	}
	if _, err := h.tk.Tick(context.Background(), run.Observed{Now: h.now, Present: present, Roster: h.w.roster.ro, Heads: heads}); err != nil {
		h.t.Fatalf("tick: %v", err)
	}
	after := h.state(nil)
	for _, c := range slices.Sorted(maps.Keys(wfCards)) {
		if before.holder[c] == "none" && after.holder[c] != "none" {
			// the tick's one op deals each card in turn: this record moves c alone
			st := h.steps[len(h.steps)-1].st.clone()
			st.holder[c], st.phase[c] = after.holder[c], after.phase[c]
			h.steps = append(h.steps, wfStep{action: "Deal", card: c, row: after.holder[c], ok: true, said: "dealt", st: st})
		}
	}
	if got := h.steps[len(h.steps)-1].st; fmt.Sprint(got) != fmt.Sprint(after) && len(h.steps) > 0 {
		h.t.Fatalf("the tick did more than deal: %+v, the store has %+v", got, after)
	}
}

func (s wfState) clone() wfState {
	return wfState{token: maps.Clone(s.token), adv: maps.Clone(s.adv), forge: maps.Clone(s.forge), holder: maps.Clone(s.holder), phase: maps.Clone(s.phase), seen: maps.Clone(s.seen), takenAt: maps.Clone(s.takenAt)}
}

// beat is n's heartbeat with its runner's forges, as beat_internal sends it.
func (h *wfWalk) beat(n string) {
	h.t.Helper()
	before := h.steps[len(h.steps)-1].st.adv[n]
	if err := h.client(n, nil).Beat(context.Background(), n, worker.Heartbeat{Cores: 1, Forges: h.forges(n)}); err != nil {
		h.t.Fatalf("beat %s: %v", n, err)
	}
	if h.state(nil).adv[n] != before {
		h.record("Beat", "-", n, true, "none", nil)
	}
}

func (h *wfWalk) forges(n string) string {
	return store.WorkerForges(func(k string) string {
		if k == store.GitHubCredentialEnv && h.tokens[n] {
			return "walk-token"
		}
		return ""
	})
}

// restart is n's worker restarting with the token granted or taken: its
// unhook gives back its hand, its hook is a new session, advertising none.
func (h *wfWalk) restart(n string, tok bool) {
	h.t.Helper()
	if r := h.do(n, "unhook"); r.Exit != 0 {
		h.t.Fatalf("unhook %s:\n%s", n, r.Output)
	}
	h.tokens[n] = tok
	h.hookIn(n)
	h.record("Restart", "-", n, tok, "none", nil)
}

// setForge is stream set --forge on c's stream as the coordinator.
func (h *wfWalk) setForge(c, f string) {
	h.t.Helper()
	if h.steps[len(h.steps)-1].st.forge[c] == f {
		return
	}
	if r := h.do("carol", "stream", "set", wfCards[c], "--forge", f); r.Exit != 0 {
		h.t.Fatalf("stream set %s --forge %s:\n%s", wfCards[c], f, r.Output)
	}
}

// wfCall is one sprint verb a pass ran: the verb, the card, its exit.
type wfCall struct {
	verb, card string
	exit       int
}

// client is n's sprint client: this Engine, as n; a take that succeeds
// ends the pass (cancel), before anything is staged.
func (h *wfWalk) client(n string, cancel func()) *worker.CLISprintClient {
	var mu sync.Mutex
	c := &worker.CLISprintClient{Epoch: 1}
	c.Run = func(ctx context.Context, argv []string) ([]byte, int, error) {
		mu.Lock()
		defer mu.Unlock()
		verb, id := argv[1], ""
		if len(argv) > 2 {
			id, _, _ = strings.Cut(argv[2], "@")
		}
		if c := strings.Split(id, ".")[0]; verb == "take" && h.race != "" && h.state(nil).forge[c] != h.race {
			read := h.state(nil).forge[c] // what next showed: nothing has moved since
			h.recordRead(c, n, read)
			h.setForge(c, h.race)
			h.record("SetForge", c, "-", true, "none", map[string]string{c: read})
			h.race, h.raced[c] = "", true
		}
		h.w.e.Actor = n
		r := h.w.e.Execute(ctx, argv[1:])
		if verb == "next" && r.Exit == 0 {
			r.Output = h.withoutTaken(n, r.Output)
		}
		h.calls = append(h.calls, wfCall{verb: verb, card: id, exit: r.Exit})
		if verb == "take" && r.Exit == 0 && cancel != nil {
			cancel()
		}
		return []byte(r.Output), r.Exit, nil
	}
	return c
}

// withoutTaken is next --json's answer to n without the cards n's worker
// already took: a fresh runner per pass has no job directory for them, and
// a real worker's pass skips a card it has one for (planPass_internal).
func (h *wfWalk) withoutTaken(n, out string) string {
	h.t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		h.t.Fatalf("next --json: %v", err)
	}
	snap := h.w.snap(h.t)
	working, _ := v["working"].([]any)
	kept := []any{}
	for _, x := range working {
		id, _ := x.(map[string]any)["id"].(string)
		if _, acked := snap.Cursors[steps.AckCursor(snap.Epoch, id)]; acked && snap.Cards[id].Holder == n {
			continue
		}
		kept = append(kept, x)
	}
	v["working"] = kept
	b, err := json.Marshal(v)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b) + "\n"
}

// pass is one pass of n's worker, a fresh runner with its environment's
// forges; its sprint calls become the model's steps.
func (h *wfWalk) pass(n string) {
	h.t.Helper()
	before := h.steps[len(h.steps)-1].st
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := h.t.TempDir()
	h.calls, h.raced = nil, map[string]bool{}
	r, err := worker.NewRunner(worker.Runner{Host: n, RootDir: root, StateDir: root, Sprint: h.client(n, cancel), Git: wfGit{}, DefaultHarness: &worker.OpenCodeHarness{},
		Now: func() time.Time { return h.now }, Sleep: func(time.Duration) {}, Forges: h.forges(n), Warn: func(string) {}})
	if err != nil {
		h.t.Fatal(err)
	}
	_ = r.StepRow(ctx, n) // a taken card's pass ends at its take: the error is the stop's
	calls := h.calls
	for i, call := range calls {
		if call.verb != "take" && call.verb != "release" {
			continue
		}
		c := strings.Split(call.card, ".")[0]
		switch {
		case call.verb == "release" && (i == 0 || calls[i-1].verb != "take" || calls[i-1].card != call.card):
			h.record("Read", c, n, true, "given back", nil)
		case call.verb == "release":
			h.record("ReceiptBack", c, n, true, "given back", nil)
		case call.verb == "take" && before.phase[c] == "taken":
			h.t.Fatalf("%s's pass took %s again", n, call.card)
		case call.verb == "take":
			if !h.raced[c] {
				h.recordRead(c, n, before.forge[c])
			}
			if call.exit == 0 {
				h.takenAt[call.card] = h.state(nil).forge[c]
				h.record("Take", c, n, true, "taken", nil)
			} else {
				h.record("Take", c, n, false, "refused", nil)
			}
		}
	}
}

// recordRead is the pass's Read of c: the store as it was, with c read.
// The store has nothing of a read (the pass's look at next): the record is
// the one before it with c read.
func (h *wfWalk) recordRead(c, n, f string) {
	st := h.steps[len(h.steps)-1].st.clone()
	st.phase[c], st.seen[c] = "reading", f
	h.steps = append(h.steps, wfStep{action: "Read", card: c, row: n, ok: true, said: "none", st: st})
}

func (h *wfWalk) tla() string {
	fn := func(keys []string, m map[string]string, quote bool) string {
		parts := make([]string, len(keys))
		for i, k := range keys {
			v := m[k]
			if quote {
				v = fmt.Sprintf("%q", v)
			}
			parts[i] = k + " |-> " + v
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	cards := slices.Sorted(maps.Keys(wfCards))
	var b strings.Builder
	b.WriteString("------------------------- MODULE WorkerForgeTraceLog -------------------------\n")
	b.WriteString("\\* Generated by modules/verbs/workerforge_trace_test.go; do not edit.\n")
	b.WriteString("EXTENDS Naturals, Sequences\nTraceLog == <<\n")
	for i, s := range h.steps {
		comma := ","
		if i == len(h.steps)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "  [i |-> %d, action |-> %q, card |-> %q, row |-> %q, ok |-> %s, said |-> %q, token |-> %s, adv |-> %s, forge |-> %s, holder |-> %s, phase |-> %s, seen |-> %s, takenAt |-> %s]%s\n",
			i+1, s.action, s.card, s.row, strings.ToUpper(fmt.Sprint(s.ok)), s.said,
			fn(wfWorkers, s.st.token, false), fn(wfWorkers, s.st.adv, false), fn(cards, s.st.forge, true), fn(cards, s.st.holder, true),
			fn(cards, s.st.phase, true), fn(cards, s.st.seen, true), fn(cards, s.st.takenAt, true), comma)
	}
	b.WriteString(">>\n=============================================================================\n")
	return b.String()
}

// write puts the trace under NOVA_TRACE_DIR/<name>, when that is set; with
// cfg "" the trace is checked with tla/WorkerForgeTrace.cfg.
func (h *wfWalk) write(name, cfg string) {
	h.t.Helper()
	dir := os.Getenv("NOVA_TRACE_DIR")
	if dir == "" {
		return
	}
	sub := filepath.Join(dir, name)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "WorkerForgeTraceLog.tla"), []byte(h.tla()), 0o644); err != nil {
		h.t.Fatal(err)
	}
	if cfg != "" {
		if err := os.WriteFile(filepath.Join(sub, "WorkerForgeTrace.cfg"), []byte(cfg), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
}

// TestWorkerForgeTraceWalk walks the deal, the passes, the beats, the
// restarts and the forge changes at random and writes each walk's trace for
// TLC. Together the seeds walk what the model checks the code on: a github
// card given back by a worker without the token, a take refused when the
// forge became github between a pass's next and its take, a github card
// taken by a worker with the token, and a card of no forge taken by a
// worker without it; and no walk has a worker without the token take a
// github card.
func TestWorkerForgeTraceWalk(t *testing.T) {
	t.Parallel()
	seeds := 12
	if testing.Short() {
		// Seed 5 is the first walk with a successful take on a GitHub card.
		seeds = 5
	}
	seen := map[string]bool{}
	for seed := 1; seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed), 1211))
		h := newWFWalk(t, map[string]bool{"b1": false, "b2": rng.IntN(2) == 0}, map[string]string{"c1": "github", "c2": ""})
		for range 40 {
			n := wfWorkers[rng.IntN(len(wfWorkers))]
			c := []string{"c1", "c2"}[rng.IntN(2)]
			switch k := rng.IntN(14); {
			case k < 4:
				h.tick()
			case k < 8:
				if rng.IntN(4) == 0 {
					h.race = "github"
				}
				h.pass(n)
				h.race = ""
			case k < 10:
				h.beat(n)
			case k < 11:
				h.restart(n, rng.IntN(2) == 0)
			default:
				before := len(h.steps)
				h.setForge(c, []string{"github", "none"}[rng.IntN(2)])
				if after := h.state(nil); after.forge[c] != h.steps[before-1].st.forge[c] {
					h.record("SetForge", c, "-", true, "none", nil)
				}
			}
		}
		for i, s := range h.steps {
			for _, c := range []string{"c1", "c2"} {
				w := s.st.holder[c]
				if s.st.phase[c] == "taken" && s.st.takenAt[c] == "github" && s.st.token[w] == "FALSE" {
					t.Fatalf("seed %d step %d: %s took github card %s without the token", seed, i+1, w, c)
				}
			}
			if s.action == "Read" && s.said == "given back" && s.st.forge[s.card] == "github" {
				seen["a github card given back by a worker without the token"] = true
			}
			if s.action == "Take" && !s.ok && i > 0 && h.steps[i-1].action == "SetForge" {
				seen["a take refused when the forge became github after next"] = true
			}
			if s.action == "Take" && s.ok && s.st.takenAt[s.card] == "github" {
				seen["a github card taken by a worker with the token"] = true
			}
			if s.action == "Take" && s.ok && s.st.takenAt[s.card] == "none" && s.st.token[s.row] == "FALSE" {
				seen["a card of no forge taken by a worker without the token"] = true
			}
		}
		h.write(fmt.Sprintf("workerforge-walk-%d", seed), "")
	}
	for _, s := range []string{"a github card given back by a worker without the token", "a take refused when the forge became github after next", "a github card taken by a worker with the token", "a card of no forge taken by a worker without the token"} {
		if !seen[s] {
			t.Fatalf("no walk had %s", s)
		}
	}
}

// wfTraceCfg is tla/WorkerForgeTrace.cfg after its expect line.
const wfTraceCfg = `CONSTANTS
  Workers = {"b1", "b2"}
  Friends = {}
  Cards = {"c1", "c2"}
  Break = "none"

SPECIFICATION TraceSpec
CHECK_DEADLOCK FALSE

INVARIANTS
  TypeOK
  TakenOnlyWithToken
  DealtOnlyEligible

PROPERTY TraceMatched
`

// TestWorkerForgeTraceRefusesDivergence holds the breaker: on the code, a
// worker without the token is dealt a card of a stream with no forge, its
// pass reads it, the stream is set to github before the take, and the take
// is refused; then the same trace with that take accepted, as it was with no
// take guard: a worker without the token takes a github card. The model
// must refuse the forged record; the trace is the fixture
// tla/traces/workerforge-breaker, checked by tla/make-traces.sh.
func TestWorkerForgeTraceRefusesDivergence(t *testing.T) {
	t.Parallel()
	h := newWFWalk(t, map[string]bool{"b1": false, "b2": false}, map[string]string{"c1": "github", "c2": ""})
	h.beat("b1")
	h.beat("b2")
	for i := 0; i < 5 && h.steps[len(h.steps)-1].st.holder["c2"] == "none"; i++ {
		h.tick()
	}
	w := h.steps[len(h.steps)-1].st.holder["c2"]
	if w == "none" || h.steps[len(h.steps)-1].st.holder["c1"] != "none" {
		t.Fatalf("the deal: %+v", h.steps[len(h.steps)-1].st)
	}
	h.race = "github"
	h.pass(w)
	last := &h.steps[len(h.steps)-1]
	if last.action != "Take" || last.ok || h.steps[len(h.steps)-2].action != "SetForge" {
		t.Fatalf("the race did not end in a refused take: %+v", h.steps[len(h.steps)-3:])
	}
	last.ok, last.said = true, "taken" // the take before the guard
	last.st = last.st.clone()
	last.st.phase["c2"], last.st.seen["c2"], last.st.takenAt["c2"] = "taken", "none", "github"
	cfg := fmt.Sprintf("\\* Generated by modules/verbs/workerforge_trace_test.go; do not edit.\n\\* expect: forbidden at %d\n", len(h.steps)) + wfTraceCfg
	h.write("workerforge-breaker", cfg)
	for name, got := range map[string]string{"WorkerForgeTraceLog.tla": h.tla(), "WorkerForgeTrace.cfg": cfg} {
		want, err := os.ReadFile(filepath.Join("..", "..", "tla", "traces", "workerforge-breaker", name))
		if err != nil || string(want) != got {
			t.Fatalf("tla/traces/workerforge-breaker/%s is stale (%v): run this test with NOVA_TRACE_DIR=tla/traces and commit it", name, err)
		}
	}
	if own, err := os.ReadFile(filepath.Join("..", "..", "tla", "WorkerForgeTrace.cfg")); err != nil || string(own) != "\\* expect: matched\n"+wfTraceCfg {
		t.Fatalf("tla/WorkerForgeTrace.cfg is not the cfg the breaker is written with (%v)", err)
	}
}
