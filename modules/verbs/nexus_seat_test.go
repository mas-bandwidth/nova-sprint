package verbs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/bus"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/policy"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/roster"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/run"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// Nexus shows its AIs to everything outside it as nexus/<name> (Glenn,
// 2026-11-30), and nexus/<name> is the seat of <name>: the same row, the
// same friend. The sprint normalises it on input (store.Seat) and keeps the
// bare name in the store and its output; any other '/' is refused.

// busExec is nova-bus as the real bus edge runs it: who prints its lines,
// and a send prints `<to> <id>` and is recorded.
type busExec struct {
	mu   sync.Mutex
	who  []string // name<TAB>uptime<TAB>session
	sent [][]string
}

func (b *busExec) Run(_ context.Context, c edge.Cmd) (edge.Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch c.Argv[1] {
	case "who":
		return edge.Result{Stdout: fmt.Sprintf("WHO OK present=%d\n%s\n", len(b.who), strings.Join(b.who, "\n"))}, nil
	case "send":
		b.sent = append(b.sent, slices.Clone(c.Argv))
		return edge.Result{Stdout: c.Argv[5] + " m-" + fmt.Sprint(len(b.sent)) + "\n"}, nil
	}
	return edge.Result{ExitCode: 2, Stderr: "unknown verb"}, nil
}

// sentTo is the --to of each send.
func (b *busExec) sentTo() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, a := range b.sent {
		out = append(out, a[5])
	}
	return out
}

// --as nexus/<name> (and NOVA_SPRINT_AS, and a row a verb names) is <name>;
// any other '/' is refused before anything is read or written.
func TestNexusPrefixIsTheSeat(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("nexus/carol", "hold", "nexus/alice", "--reason", "r"), 0, "row alice held=true")
	if s := w.snap(t); !s.Rows["alice"].Held {
		t.Fatalf("alice not held: %+v", s.Rows["alice"])
	}
	want(t, w.do("carol", "unhold", "alice", "--reason", "r", "--as", "nexus/carol"), 0, "row alice held=false")
	want(t, w.do("", "show", "nexus/alice", "--as", "nexus/carol"), 0, `"name": "alice"`)
	for _, bad := range []string{"other/carol", "nexus/", "nexus/a/b", "/carol", "carol/", "nexus//carol", "Nexus/carol", "nexus/../carol"} {
		r := w.do(bad, "hold", "alice", "--reason", "r")
		want(t, r, 1, "is not a name the sprint takes: a name holds no '/', and nexus/<name>")
		r = w.do("carol", "hold", bad, "--reason", "r")
		want(t, r, 1, "(hold) is not a name the sprint takes")
	}
	want(t, w.do("other/carol", "help"), 0) // a verb that acts as no one runs whatever NOVA_SPRINT_AS holds
	want(t, w.do("other/carol", "hold", "alice", "--reason", "r"), 1, "(NOVA_SPRINT_AS) is not a name")
	want(t, w.do("carol", "hold", "alice", "--reason", "r", "--as", "other/carol"), 1, "(--as) is not a name")
	want(t, w.do("nexus/carol", "friend", "set", "nexus/dave", "--width", "2"), 0, "FRIEND dave ")
	before := w.snap(t)
	for n := range before.Rows {
		if strings.Contains(n, "/") {
			t.Fatalf("a row holds '/': %q", n)
		}
	}
	if s := w.snap(t); s.Rows["alice"].Held {
		t.Fatalf("a refused verb wrote: %+v", s.Rows["alice"])
	}
}

// End to end, as Nexus will run it: friend rowan's Nexus session hooks the
// bus as nexus/rowan and the sprint as nexus/rowan; the row is rowan, the
// run deals it a card and wakes it at its bus name, nexus/rowan, and the
// session takes and finishes the card as nexus/rowan. No row, card or
// output line holds nexus/.
func TestNexusSessionIsDealtAndFinishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all := []string{"flash", "pro", "heavy", "frontier"}
	s := store.Snapshot{Seq: 10, Epoch: 1, Identity: testIdentity,
		Streams: map[string]store.Stream{"s": {Name: "s", Repo: "o/r", Base: "main", Mode: "auto"}},
		Rows:    map[string]store.Row{"carol": {Name: "carol", State: "up", Session: "s-carol", Role: "coordinator", Gen: 1}},
		Cards: map[string]store.Card{
			"p9": {ID: "p9", Kind: "producer", Stream: "s", State: "ready", Gen: 1, Tier: "pro", Priority: "normal", Brief: "tier: pro", Branch: "sprint/s/p9"},
		},
		Judgements: map[string]store.Judgement{}, Cursors: map[string]int64{},
	}
	w := worldFrom(t, s)
	if r, err := w.f.Apply(ctx, store.Op{ID: "policy", Epoch: 1, Actor: "test", Kind: "test", At: t0,
		Writes: []store.Write{store.PutPolicy{Kind: "script", Name: "test.star", Body: "# test"}, store.SetActivePolicy{Version: 1}}}); err != nil || !r.Accepted {
		t.Fatalf("policy: %+v %v", r, err)
	}
	w.roster.ro = roster.Roster{Kin: map[string]roster.Kin{"rowan": {Name: "rowan", Model: "m-rowan", Width: 1, Tiers: all, Harness: "claude"}}, Friends: map[string]bool{"rowan": true}}
	nb := &busExec{who: []string{"carol\t1m\ts-carol", "nexus/rowan\t1m\tnx-1"}}
	edgeBus := bus.New(bus.Config{Exec: nb})
	w.e.Bus = edgeBus

	want(t, w.do("nexus/rowan", "hook", "--role", "worker"), 0, "HOOKED rowan role=worker", "next: nova-sprint next --as rowan")
	if r := w.snap(t).Rows["rowan"]; r.Session != "nx-1" || r.Role != "worker" {
		t.Fatalf("row rowan: %+v", r)
	}

	tk, err := run.NewTicker(ctx, w.f, okHealth{}, dealTo{"rowan"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	who, err := edgeBus.Who(ctx)
	if err != nil {
		t.Fatal(err)
	}
	present := slices.Sorted(maps.Keys(who))
	if !slices.Equal(present, []string{"carol", "rowan"}) {
		t.Fatalf("who by seat: %v", present)
	}
	for i := range 3 {
		if _, err := tk.Tick(ctx, run.Observed{Now: t0.Add(time.Duration(i+1) * time.Second), Present: present, Roster: w.roster.ro, Heads: map[string]string{"s": base}}); err != nil {
			t.Fatal(err)
		}
	}
	var dealt store.Card
	for _, c := range tk.Snapshot().Cards {
		if c.Kind == "work" && c.Holder == "rowan" && c.State == "working" {
			dealt = c
		}
	}
	if dealt.ID == "" {
		t.Fatalf("nothing dealt to rowan: %+v", tk.Snapshot().Cards)
	}
	if failed := tk.Push(ctx, edgeBus, t0); len(failed) != 0 {
		t.Fatalf("push: %+v", failed)
	}
	if got := nb.sentTo(); !slices.Contains(got, "nexus/rowan") || slices.Contains(got, "rowan") {
		t.Fatalf("the deal's wake went to %v, want the hook's bus name nexus/rowan", got)
	}

	ref := fmt.Sprintf("%s@%d", dealt.ID, dealt.Gen)
	want(t, w.do("nexus/rowan", "take", ref), 0, "TAKEN "+dealt.ID+" ", "--as rowan ")
	w.origin.tips["o/r sprint/s/p9"], w.origin.tips[gh+" sprint/s/p9"] = head, head
	out := w.ok(t, "nexus/rowan", "finish", ref, "--head", head)
	if c := w.snap(t).Cards[dealt.ID]; c.State != "done" || c.Holder != "rowan" || c.Head != head {
		t.Fatalf("after finish: %+v\n%s", c, out)
	}
	for n := range w.snap(t).Rows {
		if strings.Contains(n, "/") {
			t.Fatalf("a row holds '/': %q", n)
		}
	}
}

type okHealth struct{}

func (okHealth) Check(context.Context) error { return nil }

// dealTo is a policy that deals every producer to its rows, in id order.
type dealTo []string

func (d dealTo) AnswerContext(_ context.Context, _ policy.Versions, snap store.Snapshot, _ roster.Roster, q policy.Questions) (policy.Answers, []policy.Failure) {
	a, _ := fakeAnswers{}.AnswerContext(context.Background(), policy.Versions{}, snap, roster.Roster{}, q)
	a.Version, a.Order, a.Rows, a.Width = snap.Policy, map[string][]any{}, map[policy.RowsQuestion][]string{}, map[string]policy.Width{}
	a.Limits = policy.Limits{Bounces: 3, Faults: 3, SameFinding: 3, ReportsPerTick: 100, FleetWidthCap: 4, FlapLimit: 3, EscalateAfter: 2, FrontierAfter: 3}
	a.Timeouts = policy.Timeouts{RowSilentGone: 600, RowSilentWithdraw: 1800, LandingStall: 60, Judgement: 3600, RouteRestFor: 1800, Tick: 1, ReadyNag: 10, ReadyTake: 180, BaseRegate: []int{120},
		Consumer: map[string]int{"flash": 600, "pro": 1800, "heavy": 3600, "frontier": 7200}}
	for _, id := range q.Order {
		a.Order[id] = []any{int64(0), id}
	}
	for _, r := range q.Rows {
		a.Rows[r] = d
	}
	for _, n := range d {
		a.Width[n] = policy.Width{Work: 1, Ahead: 1}
	}
	return a, nil
}
