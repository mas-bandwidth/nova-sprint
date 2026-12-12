package verbs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// The exact verb list (LAYER-6 section 3); clear is kept beside restore.
func TestTheVerbsAreExactlyTheList(t *testing.T) {
	t.Parallel()
	want := []string{"next", "check", "up", "hook", "wake", "unhook", "help", "version",
		"take", "finish", "read", "report", "release", "beat", "show", "queue",
		"stream add", "stream set", "stream remove", "add", "judge", "land", "hold", "unhold", "retire", "friend set", "priority", "drop", "relink", "replace",
		"policy set", "policy activate", "policy show", "policy check",
		"run", "worker", "dash", "stop", "start", "stats reset", "identity", "backup", "restore", "clear"}
	var got []string
	for _, v := range table {
		got = append(got, v.name)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("verbs:\n%v\nwant\n%v", got, want)
	}
}

// The role matrix: who may run each verb.
func TestRoleMatrix(t *testing.T) {
	t.Parallel()
	coordinator := map[string]bool{"stream add": true, "stream set": true, "stream remove": true, "add": true, "judge": true, "land": true, "hold": true, "unhold": true, "retire": true, "friend set": true,
		"priority": true, "drop": true, "relink": true, "replace": true, "policy set": true, "policy activate": true,
		"stop": true, "start": true, "stats reset": true, "identity": true, "backup": true, "clear": true}
	worker := map[string]bool{"beat": true, "take": true, "finish": true, "read": true, "report": true, "release": true,
		"policy show": true, "policy check": true}
	for _, v := range table {
		want := roleCold
		if coordinator[v.name] {
			want = roleCoordinator
		} else if worker[v.name] {
			want = roleWorker
		}
		if v.role != want {
			t.Errorf("%s is %v, want %v", v.name, v.role, want)
		}
	}
}

func TestEveryVerbHasHelp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, v := range table {
		r := w.do("", append([]string{"help"}, strings.Fields(v.name)...)...)
		want(t, r, 0, "nova-sprint "+v.name, "who: ")
		if v.about == "" {
			t.Errorf("%s has no about", v.name)
		}
	}
	want(t, w.do("", "help"), 0, "coordinate:", "take", "help playbook")
	want(t, w.do("", "help", "policy"), 0, "policy set", "policy check")
	want(t, w.do("", "help", "playbook", "worker"), 0)
	want(t, w.do("", "-h"), 0, "coordinate:")
}

func TestCoreRefusals(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "unknown verb", args: []string{"edit"}, exit: 2, want: []string{"SPRINT REFUSED nova-sprint: unknown verb edit: nova-sprint help"}},
		{name: "help of no verb", args: []string{"help", "edit"}, exit: 2, want: []string{"no verb edit"}},
		{name: "help of no playbook", args: []string{"help", "playbook", "owner"}, exit: 2, want: []string{"worker and coordinator"}},
		{name: "unknown flag", as: "alice", args: []string{"queue", "--bogus"}, exit: 2, want: []string{"unknown flag --bogus"}},
		{name: "a switch given a value", as: "alice", args: []string{"next", "--json=yes"}, exit: 2, want: []string{"--json takes no value"}},
		{name: "a flag with no value", as: "alice", args: []string{"queue", "--stream"}, exit: 2, want: []string{"--stream needs a value"}},
		{name: "a flag twice", as: "alice", args: []string{"queue", "--stream", "s", "--stream", "s"}, exit: 2, want: []string{"needs one non-empty value"}},
		{name: "too many arguments", as: "alice", args: []string{"queue", "x"}, exit: 2, want: []string{"queue takes"}},
		{name: "a dash argument", as: "carol", args: []string{"hold", "-x", "--reason", "r"}, exit: 2, want: []string{"unknown argument -x"}},
		{name: "no name", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 1, want: []string{"no name given", "--as <you>"}},
		{name: "a bad name", as: "a b", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 1, want: []string{"is not a name the sprint takes"}},
		{name: "not on the bus", as: "erin", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 1, want: []string{"erin is not on the bus", "nova-bus hook --as erin"}},
		{name: "on the bus, unhooked", as: "dave", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 1, want: []string{"not hooked in: dave unhooked", "nova-sprint hook --as dave --role worker or --role coordinator"}},
		{name: "a worker on a coordinator verb", as: "alice", args: []string{"stop", "--reason", "r"}, exit: 1, want: []string{"stop is the coordinator's, and alice is a worker", "ask carol"}},
		{name: "a coordinator verb with no coordinator", as: "alice", args: []string{"stop", "--reason", "r"}, exit: 1,
			snap: setRow("carol", func(r *store.Row) { r.Session, r.Role = "", "" }), want: []string{"the sprint has none"}},
		{name: "the bus fails", as: "alice", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 2, prep: func(_ *testing.T, w *world) { w.bus.err = errBroken }, want: []string{"nova-bus who failed"}},
		// nova-bus that cannot run is named first, and the fix still hooks in
		{name: "nova-bus missing", as: "alice", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 2, prep: func(_ *testing.T, w *world) {
			w.bus.err = fmt.Errorf("bus who: %w", &edge.ExecError{Program: "nova-bus", Kind: edge.ErrMissingBinary, Reason: `binary "nova-bus" not found`, Fix: "install nova-tools on PATH"})
		}, want: []string{`cannot run nova-bus: binary "nova-bus" not found: install nova-tools on PATH, then hook in to the bus first`, "nova-bus hook --as alice"}},
		// the acting name is checked before the usage, an unknown verb before both
		{name: "no name before the usage", args: []string{"take"}, exit: 1, want: []string{"SPRINT REFUSED take: no name given"}},
		{name: "off the bus before the usage", as: "erin", args: []string{"stream", "add"}, exit: 1, want: []string{"SPRINT REFUSED stream add: erin is not on the bus"}},
		{name: "an unknown verb before the bus", as: "alice", args: []string{"bogusverb"}, exit: 2, prep: func(_ *testing.T, w *world) { w.bus.err = errBroken }, want: []string{"unknown verb bogusverb: nova-sprint help"}},
		{name: "own unhook off the bus", as: "erin", args: []string{"unhook"}, exit: 1, want: []string{"erin is not on the bus"}},
		{name: "no bus", as: "alice", args: []string{"release", "p1.w1@1", "--reason", "r", "--dry-run"}, exit: 2, prep: func(_ *testing.T, w *world) { w.e.Bus = nil }, want: []string{"nova-bus is not configured"}},
		{name: "no store", as: "alice", args: []string{"queue"}, exit: 2, prep: func(_ *testing.T, w *world) { w.e.Store = nil }, want: []string{"the store is not configured"}},
		{name: "the store fails", as: "alice", args: []string{"queue"}, exit: 2, prep: func(_ *testing.T, w *world) { w.e.Store = failingStore{w.f} }, want: []string{"the store did not answer"}},
	})
}

// failingStore is a store whose reads fail.
type failingStore struct{ *store.Fake }

func (failingStore) Snapshot(context.Context) (store.Snapshot, error) {
	return store.Snapshot{}, errBroken
}

func (s failingStore) Read(ctx context.Context, _ store.Scope) (store.Snapshot, error) {
	return s.Snapshot(ctx)
}

func TestVersion(t *testing.T) {
	t.Parallel()
	want(t, newWorld(t).do("", "version"), 0, "nova-sprint v2.0.0-test")
}

func TestHook(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("dave", "hook", "--role", "worker"), 0, "HOOKED dave role=worker", "next: nova-sprint next --as dave")
	if r := w.snap(t).Rows["dave"]; r.Session != "s-dave" || r.Role != "worker" { // the bus's id for dave's hook (fakeBus)
		t.Fatalf("row %+v", r)
	}
}

func TestHookRefusals(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "no role", as: "dave", args: []string{"hook"}, exit: 2, want: []string{"--role is worker or coordinator"}},
		{name: "a bad role", as: "dave", args: []string{"hook", "--role", "owner"}, exit: 2, want: []string{"--role is worker or coordinator"}},
		{name: "not on the bus", as: "erin", args: []string{"hook", "--role", "worker"}, exit: 1, want: []string{"erin is not on the bus"}},
		{name: "a second hook", as: "alice", args: []string{"hook", "--role", "worker"}, exit: 1, want: []string{"alice is already hooked in as worker: nova-sprint next --as alice"}},
		{name: "a second coordinator", as: "dave", args: []string{"hook", "--role", "coordinator"}, exit: 1, want: []string{"the sprint's coordinator is carol", "nova-sprint unhook --as carol"}},
		{name: "a bus hook with no session id", as: "dave", args: []string{"hook", "--role", "worker"}, exit: 1,
			prep: func(_ *testing.T, w *world) { w.bus.noSession = true },
			want: []string{"dave's bus hook shows no session id in nova-bus who", "start it again with nova-tools v2.0.2 or later", "nova-bus hook --as dave"}},
		{name: "the store without its schema", as: "dave", args: []string{"hook", "--role", "worker"}, exit: 1,
			prep: func(_ *testing.T, w *world) { w.e.Store = failingStore{w.f}; w.doctor.schema = false },
			want: []string{"SPRINT REFUSED hook: the sprint is not set up: nova-sprint up --as dave"}},
		{name: "no sprint credential", as: "dave", args: []string{"hook", "--role", "worker"}, exit: 1,
			prep: func(_ *testing.T, w *world) { w.e.Store = notSetUpStore{w.f} },
			want: []string{"SPRINT REFUSED hook: the sprint is not set up: nova-sprint up --as dave"}},
		{name: "no sprint credential in the process", as: "dave", args: []string{"hook", "--role", "worker"}, exit: 1,
			prep: func(_ *testing.T, w *world) { w.e.Store = credentiallessStore{w.f} },
			want: []string{"SPRINT REFUSED hook: this process has no sprint credential: " + CredentialFix}},
		{name: "no sprint credential, next", as: "dave", args: []string{"next"},
			prep: func(_ *testing.T, w *world) { w.e.Store = notSetUpStore{w.f} },
			want: []string{"NEXT the sprint is not set up", "next: nova-sprint up --as dave"}},
	})
}

// TestHookSkipsHeldStreams: a held stream deals nothing, so hook does not
// read its origin; one this process cannot reach never refuses the hook.
func TestHookSkipsHeldStreams(t *testing.T) {
	t.Parallel()
	s := sprint()
	s.Streams["s"] = store.Stream{Name: "s", Repo: "o/r", Base: "main", Mode: "auto", Held: true}
	w := worldFrom(t, s)
	w.origin.err = errBroken
	want(t, w.do("dave", "hook", "--role", "worker"), 0, "HOOKED dave role=worker")
}

// TestHookWarnsOnAnUnreachableStream: a stream's origin this process
// cannot read (a branch gone, or the repository deleted: nova-stella,
// 2026-12-11) is one WARN line naming hold and stream set, and the hook
// goes on, as coordinator or worker, so the coordinator can hold and
// repoint it and the workers work the live streams.
func TestHookWarnsOnAnUnreachableStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, as, role string
		prep           func(w *world)
		warn           string
	}{
		{"a worker, the base branch gone", "dave", "worker", func(w *world) { delete(w.origin.tips, "o/r main") }, "branch main is not at o/r's origin"},
		{"a worker, the repository deleted", "dave", "worker", func(w *world) { w.origin.err = errBroken }, "git ls-remote of o/r failed"},
		{"a coordinator, the repository deleted", "dave", "coordinator", func(w *world) { w.origin.err = errBroken }, "git ls-remote of o/r failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := sprint()
			if tc.role == "coordinator" {
				delete(s.Rows, "carol") // the seat empty, so dave may take it
			}
			w := worldFrom(t, s)
			tc.prep(w)
			r := w.do(tc.as, "hook", "--role", tc.role)
			want(t, r, 0, "WARN finish and read could not reach stream s from this process: "+tc.warn,
				"to stop dealing it, nova-sprint hold s --reason <why>; to repoint it, nova-sprint stream set s --repo <url>",
				"HOOKED "+tc.as+" role="+tc.role)
			if row := w.snap(t).Rows[tc.as]; row.Role != tc.role {
				t.Fatalf("row %+v", row)
			}
		})
	}
}

// TestCoordinatorHooksHoldsAndRepointsADeadStream: the nova-stella case end
// to end on the verbs: the stream's repository is deleted, the coordinator
// hooks (a warning), holds the stream and moves it to a repository it can
// read; the next hook warns of nothing.
func TestCoordinatorHooksHoldsAndRepointsADeadStream(t *testing.T) {
	t.Parallel()
	s := sprint()
	delete(s.Rows, "carol")
	w := worldFrom(t, s)
	delete(w.origin.tips, "o/r main")
	delete(w.origin.tips, "o/r sprint/s/p1")
	want(t, w.do("dave", "hook", "--role", "coordinator"), 0, "WARN finish and read could not reach stream s", "HOOKED dave role=coordinator")
	want(t, w.do("dave", "hold", "s", "p1", "p2", "--reason", "its repository was deleted"), 0)
	w.origin.tips["git@robot:o/r.git main"] = base
	w.origin.tips["git@robot:o/r.git sprint/s/p1"] = head
	w.origin.tips["git@robot:o/r.git sprint/s/p2"] = strings.Repeat("c", 40) // the stream-move child mirrored every branch
	r := w.do("dave", "stream", "set", "s", "--repo", "git@robot:o/r.git", "--forge", "none")
	want(t, r, 0, "STREAM s repo=git@robot:o/r.git (was o/r)")
	if got := w.snap(t).Streams["s"]; got.Repo != "git@robot:o/r.git" || got.Forge != "" || !got.Held {
		t.Fatalf("stream %+v", got)
	}
}

// TestWorkerWithoutGitHubTokenSkipsGitHubStreams: a worker whose process
// has no GH_GATE_TOKEN does not read a github stream's origin (it is dealt
// none of its cards), says so in one line, reads the rest, and hooks.
func TestWorkerWithoutGitHubTokenSkipsGitHubStreams(t *testing.T) {
	t.Parallel()
	s := sprint()
	s.Streams["g"] = store.Stream{Name: "g", Repo: "o/g", Base: "main", Mode: "auto", Forge: "github", Pos: 1}
	w := worldFrom(t, s)
	w.e.Getenv = func(string) string { return "" }
	r := w.do("dave", "hook", "--role", "worker")
	want(t, r, 0, "WARN GH_GATE_TOKEN is not in this process's environment: this worker is dealt no card of stream(s) g (forge github), and works the rest", "HOOKED dave role=worker")
	if strings.Contains(r.Output, "could not reach") {
		t.Fatalf("a github stream's origin was read without the token: %s", r.Output)
	}
}

// credentiallessStore is the store as a process without
// NOVA_SPRINT_PG_PASSWORD reads it (cmd/nova-sprint: NoCredential).
type credentiallessStore struct{ *store.Fake }

func (credentiallessStore) Snapshot(context.Context) (store.Snapshot, error) {
	return store.Snapshot{}, NoCredential()
}

func (s credentiallessStore) Read(ctx context.Context, _ store.Scope) (store.Snapshot, error) {
	return s.Snapshot(ctx)
}

type notSetUpStore struct{ *store.Fake }

func (notSetUpStore) Snapshot(context.Context) (store.Snapshot, error) {
	return store.Snapshot{}, ErrNotSetUp
}

func (s notSetUpStore) Read(ctx context.Context, _ store.Scope) (store.Snapshot, error) {
	return s.Snapshot(ctx)
}

func TestUnhook(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("alice", "unhook"), 0, "UNHOOKED alice", "next: nova-sprint hook --as alice --role worker")
	want(t, w.do("alice", "unhook"), 0, "nothing to unhook")
	want(t, w.do("carol", "unhook", "bob"), 0, "UNHOOKED bob")
	if s := w.snap(t); s.Rows["alice"].Session != "" || s.Rows["bob"].Session != "" {
		t.Fatalf("rows %+v", s.Rows)
	}
}

func TestUnhookRefusals(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "no name", args: []string{"unhook"}, exit: 1, want: []string{"no name given"}},
		{name: "another row as a worker", as: "alice", args: []string{"unhook", "bob"}, exit: 1, want: []string{"unhook is the coordinator's"}},
		{name: "another row not hooked", as: "carol", args: []string{"unhook", "dave"}, exit: 1, want: []string{"dave is not hooked in", "nova-sprint show dave"}},
	})
}

func TestNextGuides(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "no name", args: []string{"next"}, want: []string{"choose the name", "next: nova-sprint next --as <name>"}},
		{name: "not on the bus", as: "erin", args: []string{"next"}, want: []string{"erin is not on the bus", "next: hook in to the bus first"}},
		{name: "not hooked", as: "dave", args: []string{"next"}, want: []string{"not hooked in", "next: nova-sprint hook --as dave --role worker"}},
		{name: "a dealt card", as: "alice", args: []string{"next"}, want: []string{"work p1.w1 is in hand with alice", "next: nova-sprint take p1.w1@1 --as alice --epoch 1"}},
		{name: "a card acknowledged", as: "alice", args: []string{"next"}, snap: acked("p1.w1"),
			want: []string{"in hand", "next: nova-sprint finish p1.w1@1 --head <sha> --as alice --epoch 1"}},
		{name: "a read acknowledged", as: "bob", args: []string{"next"}, snap: acked("p2.r1"),
			want: []string{"next: nova-sprint read p2.r1@1 yes|fix --as bob --epoch 1"}},
		{name: "a card dealt before the deal was the take", as: "alice", args: []string{"next"}, snap: setCard("p1.w1", func(c *store.Card) { c.State = "ready" }),
			want: []string{"dealt before the deal became the take", "next: " + waitNext}},
		{name: "nothing owed", as: "carol", args: []string{"next"}, prep: activePolicy, want: []string{"nothing needs you", "next: " + waitNext}},
		{name: "a judgement owed", as: "carol", args: []string{"next"}, snap: withJudgement("held.p1.1", "", "held", "p1", "unhold | drop"),
			want: []string{"judgement held.p1.1 needs you", "next: nova-sprint judge held.p1.1"}},
		{name: "a red base before an older judgement", as: "carol", args: []string{"next"}, snap: func(s *store.Snapshot) {
			withJudgement("held.p1.1", "", "held", "p1", "unhold | drop")(s)
			withJudgement("base-red.o/r@main.1", "", "base-red", "o/r@main", "retry")(s)
			j := s.Judgements["base-red.o/r@main.1"]
			j.OpenedAt = t0.Add(time.Hour)
			s.Judgements[j.ID] = j
		}, want: []string{"judgement base-red.o/r@main.1 needs you (1 more", "next: nova-sprint judge base-red.o/r@main.1"}},
		{name: "no stream", as: "carol", args: []string{"next"}, prep: activePolicy, snap: func(s *store.Snapshot) { s.Streams = map[string]store.Stream{}; s.Cards = map[string]store.Card{} },
			want: []string{"no stream exists", "next: nova-sprint stream add"}},
		{name: "an empty stream", as: "carol", args: []string{"next"}, prep: activePolicy, snap: func(s *store.Snapshot) { s.Cards = map[string]store.Card{} },
			want: []string{"stream s has no cards", "next: nova-sprint add --stream s"}},
		{name: "the bus fails", as: "alice", args: []string{"next"}, exit: 2, prep: func(_ *testing.T, w *world) { w.bus.err = errBroken }, want: []string{"nova-bus who failed"}},
		{name: "the store fails", as: "alice", args: []string{"next"}, exit: 2, prep: func(_ *testing.T, w *world) { w.e.Store = failingStore{w.f} }, want: []string{"the store did not answer"}},
		{name: "the store not set up", as: "carol", args: []string{"next"}, prep: func(_ *testing.T, w *world) { w.e.Store = failingStore{w.f}; w.doctor.schema = false },
			want: []string{"the sprint is not set up", "next: nova-sprint up --as carol"}},
		{name: "the fleet down", as: "carol", args: []string{"next"}, prep: func(_ *testing.T, w *world) {
			w.e.Store = failingStore{w.f}
			w.doctor.fleet = refuse("the fleet is down", "nova-fleet up")
		}, want: []string{"the fleet is down", "next: nova-fleet up"}},
	})
}

// acked is the snapshot with row's acknowledgement of consumer c (its take).
func acked(c string) func(*store.Snapshot) {
	return func(s *store.Snapshot) {
		if s.Cursors == nil {
			s.Cursors = map[string]int64{}
		}
		s.Cursors[steps.AckCursor(s.Epoch, c)] = 1
	}
}

func TestNextJSONIsTheInventory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.do("alice", "next", "--json")
	want(t, r, 0)
	var v nextView
	if err := json.Unmarshal([]byte(r.Output), &v); err != nil {
		t.Fatal(err)
	}
	if v.Width != 1 || len(v.Working) != 1 || v.Working[0].ID != "p1.w1" || v.Ready == nil || v.Final == nil || v.Judgements == nil {
		t.Fatalf("%+v", v)
	}
	// A bench's model by tier is the one the deal names, the catalog's bench
	// model in provider/model form (the probe's input); a friend's, its own.
	if got := v.TierModels["pro"]; !slices.Equal(got, []string{"inception/mercury-3"}) || len(v.TierModels) != 4 || !slices.Equal(v.TierModels["heavy"], []string{"deepseek/deepseek-flash"}) {
		t.Fatalf("tier_models %v", v.TierModels)
	}
	want(t, w.do("carol", "next", "--json"), 0, `"tier_models":{"flash":["m-carol"]`)
	w.roster.err = errors.New("nova-config down")
	want(t, w.do("alice", "next", "--json"), 0, `"width":0`, "roster_error", `"tier_models":{}`)
}

func withJudgement(id, group, kind, about, choices string) func(*store.Snapshot) {
	return func(s *store.Snapshot) {
		s.Judgements[id] = store.Judgement{ID: id, Kind: kind, About: about, Group: group, State: "open", OpenedAt: t0,
			Question: "what now?", Command: "nova-sprint judge " + id + " <choice> --reason <why>   choices: " + choices}
	}
}
