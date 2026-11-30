package verbs

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"github.com/mas-bandwidth/nova-sprint/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// A trial stream (CARD-CONTRACT "Trial isolation"; Glenn, 2026-11-30: "I
// don't want to reward a cheater"): stream add and stream set take
// --isolation trial and the referee; take gives a trial stream's work card
// only to a caller that isolates it, with the referee in its receipt.

const refDir = "/srv/schema-referee"

func trialStream(s *store.Snapshot) {
	st := s.Streams["s"]
	st.Isolation, st.Referee, st.RefereeDir, st.TrialRead = store.StreamTrial, "./dispatch", refDir, "~/sdk/bin"
	s.Streams["s"] = st
}

func TestStreamIsolationSetAndCleared(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", refDir, "--referee-base-red", "yes"), 0,
		`ISOLATION trial referee="./dispatch" referee_dir=`+refDir+" referee_base_red=true")
	got := w.snap(t).Streams["t"]
	if got.Isolation != store.StreamTrial || got.Referee != "./dispatch" || got.RefereeDir != refDir || !got.RefereeBaseRed {
		t.Fatalf("stream %+v", got)
	}
	want(t, w.do("carol", "stream", "set", "t", "--referee-base-red", "no"), 0, "applied at seq", "referee_base_red=false")
	want(t, w.do("carol", "stream", "set", "t", "--referee-base-red", "no"), 0, "unchanged", "ISOLATION trial")
	want(t, w.do("carol", "show", "t"), 0, `"isolation": "trial"`, `"referee_dir": "`+refDir+`"`)
	want(t, w.do("carol", "stream", "set", "t", "--referee-dir", refDir+":~/sdk-referee"), 0, "applied at seq", "referee_dir="+refDir+":~/sdk-referee")
	want(t, w.do("carol", "stream", "set", "t", "--trial-read", "~/sdk/bin:~/sdk/zig-0.17.1"), 0, "applied at seq", "trial_read=~/sdk/bin:~/sdk/zig-0.17.1")
	want(t, w.do("carol", "stream", "set", "t", "--isolation", "none"), 0, "applied at seq", "ISOLATION none")
	if got := w.snap(t).Streams["t"]; got.Isolation != "" || got.Referee != "" || got.RefereeDir != "" {
		t.Fatalf("--isolation none left %+v", got)
	}
}

// A referee with no --referee-dir is in the bench worker's home,
// ~/schema-referee, under no system root.
func TestStreamRefereeDirDefault(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch"), 0, "referee_dir="+DefaultRefereeDir)
}

func TestStreamIsolationRefusals(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "unknown isolation", as: "carol", args: []string{"stream", "set", "s", "--isolation", "strict"}, exit: 2, want: []string{"--isolation is trial, or none"}},
		{name: "referee off trial", as: "carol", args: []string{"stream", "set", "s", "--referee", "./dispatch", "--referee-dir", refDir}, exit: 2, want: []string{"a referee runs only on a trial stream"}},
		{name: "referee under a minimal root", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "/usr/share/schema-referee"}, exit: 1, want: []string{"lies under /usr, a root every trial wall reads", "--referee-dir ~/schema-referee"}},
		{name: "trial read under a minimal root", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--trial-read", "/usr/local/go"}, exit: 1, want: []string{"lies under /usr"}},
		{name: "relative dir", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "referee"}, exit: 2, want: []string{"--referee-dir is the referee's directory on every bench"}},
		{name: "referee a pipe", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./a | tee b", "--referee-dir", refDir}, exit: 1, want: []string{"referee ./a | tee b is not one command"}},
		{name: "home-relative escape", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "/opt/r:~/../x"}, exit: 2, want: []string{"--referee-dir is the referee's directory on every bench"}},
		{name: "trial read off trial", as: "carol", args: []string{"stream", "set", "s", "--trial-read", "~/sdk/bin"}, exit: 2, want: []string{"--trial-read is a trial stream's"}},
		{name: "trial read the home", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--trial-read", "~/sdk/bin:~/"}, exit: 2, want: []string{"--trial-read is the toolchain directories"}},
		{name: "base red no referee", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee-base-red", "yes"}, exit: 2, want: []string{"go with a referee"}},
	})
}

// Reversed: a trial stream's work card is refused to a taker that does not
// isolate (an older bench worker), and to a kin row even when it says it
// does, before the acknowledgement;
// a bench worker that does gets the referee in its receipt. A read of the
// same stream is taken as ever, and carries no referee.
func TestTakeOfATrialCard(t *testing.T) {
	t.Parallel()
	s := sprint()
	trialStream(&s)
	w := worldFrom(t, s)
	want(t, w.do("alice", "take", "p1.w1@1", "--json"), 1, "stream s is a trial stream", "nova-sprint release p1.w1@1")
	if _, acked := w.snap(t).Cursors[steps.AckCursor(s.Epoch, "p1.w1")]; acked {
		t.Fatal("a refused take acknowledged the card")
	}
	var got takeReceipt
	if err := json.Unmarshal([]byte(w.ok(t, "alice", "take", "p1.w1@1", "--json", "--isolation", "trial")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Isolation != store.StreamTrial || got.Referee != "./dispatch" || got.RefereeDir != refDir || got.TrialRead != "~/sdk/bin" {
		t.Fatalf("receipt %+v, want the trial and its referee", got)
	}
	if got.PriorHead != "" || got.Finding != "" || got.PriorFinished {
		t.Fatalf("receipt %+v: a trial attempt starts from the pinned base with no finding", got)
	}
	if out := w.ok(t, "bob", "take", "p2.r1@1", "--json"); strings.Contains(out, "referee") || strings.Contains(out, "isolation") {
		t.Fatalf("a read's receipt carries the trial: %s", out)
	}
	d := sprint()
	trialStream(&d)
	dw := worldFrom(t, d)
	a := dw.roster.ro.Workers["alice"]
	a.OS = "darwin"
	dw.roster.ro.Workers["alice"] = a
	want(t, dw.do("alice", "take", "p1.w1@1", "--json", "--isolation", "trial"), 1, "only on Linux bench rows")
	k := sprint()
	trialStream(&k)
	c := k.Cards["p1.w1"]
	c.Holder = "carol"
	k.Cards["p1.w1"] = c
	kw := worldFrom(t, k)
	want(t, kw.do("carol", "take", "p1.w1@1", "--json", "--isolation", "trial"), 1, "its work cards run only on Linux bench rows, and carol is not one")
	plain := newWorld(t)
	if out := plain.ok(t, "alice", "take", "p1.w1@1", "--json"); strings.Contains(out, "isolation") {
		t.Fatalf("an ordinary stream's receipt carries isolation: %s", out)
	}
}

// A trial stream lands nothing: its mode is hand (another --mode with the
// trial is refused) and land refuses its cards.
func TestTrialStreamLandsNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "set", "s", "--isolation", "trial", "--mode", "auto"), 2, "a trial stream lands nothing")
	want(t, w.do("carol", "stream", "set", "s", "--isolation", "trial"), 0, "mode=hand")
	if got := w.snap(t).Streams["s"].Mode; got != "hand" {
		t.Fatalf("a trial stream's mode %q", got)
	}
}

// Finding 1 of the second review: a trial card's faults are capped. Its
// attempts may report TrialFaultCap faults, dealt again; the next is a
// route fault ("trial-faults") that holds the card for the coordinator,
// naming every fault's evidence. Reversed: an ordinary stream's third fault
// is reported as given.
func TestTrialFaultCap(t *testing.T) {
	t.Parallel()
	for _, trial := range []bool{true, false} {
		s := sprint()
		if trial {
			trialStream(&s)
		}
		for i, why := range []string{"provider HTTP 503 at the worker's key proxy", "wall execution fault: no slot"} {
			id := fmt.Sprintf("p1.w0%c", 'a'+i)
			s.Cards[id] = store.Card{ID: id, Kind: "work", Of: "p1", Stream: "s", State: "done", Gen: 1, Attempt: 0, Tier: "pro", Priority: "normal", Result: "fault", Reason: why, Branch: "sprint/s/p1"}
		}
		w := worldFrom(t, s)
		takeArgs := []string{"take", "p1.w1@1"}
		if trial {
			takeArgs = append(takeArgs, "--isolation", "trial")
		}
		w.ok(t, "alice", takeArgs...)
		want(t, w.do("alice", "report", "p1.w1@1", "--result", "fault", "--reason", "provider HTTP 502 at the worker's key proxy"), 0, "")
		got := w.snap(t).Cards["p1.w1"].Reason
		capped := strings.HasPrefix(got, card.MissingRoute+" trial-faults ")
		if trial && (!capped || !strings.Contains(got, "p1.w0a: provider HTTP 503") || !strings.Contains(got, "p1.w0b: wall execution fault") || !strings.Contains(got, "p1.w1: provider HTTP 502")) {
			t.Fatalf("a trial card's third fault: %q, want a route fault naming every fault", got)
		}
		if !trial && capped {
			t.Fatalf("reversed: an ordinary card's fault capped: %q", got)
		}
	}
}

// Finding 10: a trial card names its exact base commit; add refuses one
// that does not, and take hands the card's own pinned base, never the
// stream's head.
func TestTrialCardPinsItsBase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.ok(t, "carol", "stream", "set", "s", "--isolation", "trial")
	dir := t.TempDir()
	brief := "tier: pro\nPATHS: a.go\nTEST: go test ./...\nDONE-WHEN: go test ./...\n\nDo it.\n"
	want(t, w.do("carol", "add", "--stream", "s", "--brief-file", briefFile(t, dir, "t1", brief)), 1, "names no exact base commit", "BASE: <40-hex commit>")
	want(t, w.do("carol", "add", "--stream", "s", "--brief-file", briefFile(t, dir, "t2", strings.Replace(brief, "PATHS: a.go", "PATHS: a.go\nBASE: abc", 1))), 1, "must contain a valid BASE section")
	if got := card.PinnedBase("tier: pro\nBASE: " + strings.Repeat("c", 40) + "\n\nx"); got != strings.Repeat("c", 40) {
		t.Fatalf("PinnedBase %q", got)
	}
}

// Finding 5: a trial's head is never pushed, so its ok is taken without
// origin, and the card ends done, measured: no review, no read of a head
// no reader could fetch, no landing. Reversed: an ordinary card's ok of a
// head not at origin is refused.
func TestTrialOkEndsDoneWithoutOrigin(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("e", 40)
	s := sprint()
	trialStream(&s)
	w := worldFrom(t, s)
	w.ok(t, "alice", "take", "p1.w1@1", "--isolation", "trial")
	want(t, w.do("alice", "finish", "p1.w1@1", "--head", head), 0, "")
	if p := w.snap(t).Cards["p1"]; p.State != "done" || p.Head != head {
		t.Fatalf("a trial producer after its ok: %+v, want done at the collected head", p)
	}
	plain := newWorld(t)
	takeW1(t, plain)
	want(t, plain.do("alice", "finish", "p1.w1@1", "--head", head), 1, "is not the tip of")
}

// The operator's invalidation (Glenn's final design): the coordinator
// excludes the attempts of a trial stream scored in a window from scoring,
// with who, when and why recorded; trial show lists it and marks the
// attempts it covers. It changes no card and deals nothing again. A worker
// cannot run it; a stream that is no trial and an empty window are refused.
func TestTrialInvalidate(t *testing.T) {
	t.Parallel()
	s := sprint()
	trialStream(&s)
	w := worldFrom(t, s)
	w.ok(t, "alice", "take", "p1.w1@1", "--isolation", "trial")
	w.ok(t, "alice", "trial", "start", "p1.w1@1")
	want(t, w.do("alice", "report", "p1.w1@1", "--result", "fail", "--reason", "tests red"), 0, "")
	want(t, w.do("alice", "trial", "show", "--stream", "s"), 0, "ATTEMPT p1.w1 fail at", "(started ", "TRIAL s: 1 scored (0 ok, 1 fail), 0 excluded by 0 invalidations")
	before := w.snap(t).Cards
	want(t, w.do("alice", "trial", "invalidate", "--stream", "s", "--since", "2000-01-01", "--reason", "the provider was down"), 1, "coordinator")
	want(t, w.do("carol", "trial", "invalidate", "--stream", "s", "--since", "2000-01-01", "--until", "2000-01-02", "--reason", "a window before"), 0, "TRIAL INVALIDATED s", "by carol")
	want(t, w.do("carol", "trial", "invalidate", "--stream", "s", "--since", "2000-01-01", "--until", "2999-01-01", "--reason", "the provider was down all day"), 0, "TRIAL INVALIDATED s", "nothing is dealt again")
	out := w.ok(t, "alice", "trial", "show", "--stream", "s")
	for _, line := range []string{"INVALIDATION v", "started 2000-01-01T00:00:00Z to 2999-01-01T00:00:00Z by carol at", ": the provider was down all day", "ATTEMPT p1.w1 fail at", "EXCLUDED (invalidation v", "TRIAL s: 0 scored (0 ok, 0 fail), 1 excluded by 2 invalidations"} {
		if !strings.Contains(out, line) {
			t.Fatalf("trial show %s: want %q", out, line)
		}
	}
	after := w.snap(t).Cards
	for id, c := range before {
		if after[id].State != c.State || after[id].Result != c.Result || after[id].Gen != c.Gen || after[id].Bounces != c.Bounces {
			t.Fatalf("the invalidation moved %s: %+v, was %+v", id, after[id], c)
		}
	}
	// by name: --consumers excludes exactly the attempts it names
	w2 := worldFrom(t, s)
	w2.ok(t, "alice", "take", "p1.w1@1", "--isolation", "trial")
	w2.ok(t, "alice", "trial", "start", "p1.w1@1")
	want(t, w2.do("alice", "report", "p1.w1@1", "--result", "fail", "--reason", "tests red"), 0, "")
	want(t, w2.do("carol", "trial", "invalidate", "--stream", "s", "--consumers", "p9.w1", "--reason", "r"), 1, "is no work consumer of stream s")
	want(t, w2.do("carol", "trial", "invalidate", "--stream", "s", "--consumers", "p1.w1", "--reason", "its bench lost power"), 0, "attempts p1.w1")
	want(t, w2.do("alice", "trial", "show", "--stream", "s"), 0, "EXCLUDED (invalidation v", "1 excluded by 1 invalidations")
	plain := newWorld(t)
	want(t, plain.do("carol", "trial", "invalidate", "--stream", "s", "--since", "2000-01-01", "--reason", "r"), 1, "no trial stream")
	want(t, w.do("carol", "trial", "invalidate", "--stream", "s", "--since", "2999-01-01", "--until", "2000-01-01", "--reason", "r"), 1, "is empty")
	want(t, w.do("carol", "trial", "invalidate", "--stream", "s", "--since", "yesterday", "--reason", "r"), 2, "RFC 3339")
}

// A started trial attempt (its trial-start cursor written) is never dealt
// again free: a release of it, the coordinator's or its own worker's, scores
// it a fail with the note, one bounce spent, the producer back for its next
// attempt; its worker's own unhook keeps it in hand for the worker to
// score. Reversed: before the start a release gives it back with nothing
// spent and an unhook returns it; an ordinary card is released.
func TestTrialReleaseScoresAStartedAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		trial, start bool
		by           string
		scored       bool
	}{{"coordinator, started", true, true, "carol", true}, {"own worker, started", true, true, "alice", true}, {"own worker, not started", true, false, "alice", false}, {"ordinary", false, false, "carol", false}} {
		s := sprint()
		if tc.trial {
			trialStream(&s)
		}
		w := worldFrom(t, s)
		args := []string{"take", "p1.w1@1"}
		if tc.trial {
			args = append(args, "--isolation", "trial")
		}
		w.ok(t, "alice", args...)
		if tc.start {
			want(t, w.do("alice", "trial", "start", "p1.w1@1"), 0, "TRIAL STARTED p1.w1 at")
			want(t, w.do("alice", "trial", "start", "p1.w1@1"), 0, "TRIAL STARTED p1.w1 already")
		}
		want(t, w.do(tc.by, "release", "p1.w1@1", "--reason", "the bench is going away"), 0, "")
		c, p := w.snap(t).Cards["p1.w1"], w.snap(t).Cards["p1"]
		scored := c.Result == "fail" && c.Reason == card.TrialWithdrawnPrefix+" the bench is going away" && p.Bounces == s.Cards["p1"].Bounces+1
		if scored != tc.scored {
			t.Errorf("%s: consumer %s %q %q, producer bounces %d: want scored %v", tc.name, c.State, c.Result, c.Reason, p.Bounces, tc.scored)
		}
	}
	for _, start := range []bool{true, false} {
		s := sprint()
		trialStream(&s)
		w := worldFrom(t, s)
		w.ok(t, "alice", "take", "p1.w1@1", "--isolation", "trial")
		if start {
			w.ok(t, "alice", "trial", "start", "p1.w1@1")
		}
		out := w.ok(t, "alice", "unhook")
		c := w.snap(t).Cards["p1.w1"]
		if kept := c.State == "working" && c.Holder == "alice" && strings.Contains(out, "trial attempts kept for their worker to score"); kept != start {
			t.Fatalf("started %v: the unhook %q left %+v, want kept %v", start, out, c, start)
		}
	}
	// only its holder starts a trial attempt, only a trial's, only when taken
	s := sprint()
	trialStream(&s)
	w := worldFrom(t, s)
	want(t, w.do("alice", "trial", "start", "p1.w1@1"), 1, "is not taken")
	w.ok(t, "alice", "take", "p1.w1@1", "--isolation", "trial")
	want(t, w.do("bob", "trial", "start", "p1.w1@1"), 1, "held by alice")
	plain := newWorld(t)
	plain.ok(t, "alice", "take", "p1.w1@1")
	want(t, plain.do("alice", "trial", "start", "p1.w1@1"), 1, "no trial stream's work consumer")
}

// A trial stream lands nothing, so --land base (a stream that lands on its
// base, round 34) does not go with --isolation trial: refused on add and
// on set, either way round. Reversed: --land base alone is taken.
func TestTrialRefusesLandBase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--isolation", "trial", "--land", "base"), 2, "a trial stream lands nothing")
	want(t, w.do("carol", "stream", "set", "s", "--isolation", "trial"), 0, "applied at seq")
	want(t, w.do("carol", "stream", "set", "s", "--land", "base"), 2, "a trial stream lands nothing")
	want(t, w.do("carol", "stream", "set", "s", "--isolation", "none"), 0, "applied at seq")
	want(t, w.do("carol", "stream", "set", "s", "--land", "base"), 0, "applied at seq")
	want(t, w.do("carol", "stream", "set", "s", "--isolation", "trial"), 2, "a trial stream lands nothing")
}

// An invalidation's window covers an attempt by when it started, never by
// when its score was recorded (which the attempt can move): an attempt that
// started before the window and was scored in it is not covered, one that
// started in it and was scored after is; one never started (no cursor) is
// covered only by name.
func TestTrialInvalidationKeysOnStart(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2026, 11, 30, h, 0, 0, 0, time.UTC) }
	v := trialInvalidation{Since: at(10), Until: at(12)}
	for name, c := range map[string]struct {
		a    trialAttempt
		want bool
	}{
		"started before, scored in": {trialAttempt{Consumer: "a", Started: at(9), At: at(11)}, false},
		"started in, scored after":  {trialAttempt{Consumer: "b", Started: at(11), At: at(14)}, true},
		"no start":                  {trialAttempt{Consumer: "c", At: at(11)}, false},
	} {
		if got := v.covers(c.a); got != c.want {
			t.Errorf("%s: covered %v, want %v", name, got, c.want)
		}
	}
	if !(trialInvalidation{Consumers: []string{"c"}}).covers(trialAttempt{Consumer: "c"}) {
		t.Error("named: not covered")
	}
}

// /opt is no root a trial wall reads (minimal roots drop it): a toolchain
// in the SDK root (/opt/nova/sdk/<toolchain>) is granted by --trial-read,
// and a referee there is read by no attempt. The rehearsal's stream add.
func TestTrialReadUnderOpt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "/opt/nova/schema-referee",
		"--trial-read", "/opt/nova/sdk/go1.26.10:/opt/nova/sdk/zig-0.17.1:/opt/nova/sdk/gomodcache-schema"), 0, "trial_read=/opt/nova/sdk/go1.26.10:/opt/nova/sdk/zig-0.17.1:/opt/nova/sdk/gomodcache-schema", "referee_dir=/opt/nova/schema-referee")
}
