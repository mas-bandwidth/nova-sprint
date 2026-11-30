package verbs

import (
	"encoding/json"
	"strings"
	"testing"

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
		{name: "referee under a system root", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "/opt/nova/schema-referee"}, exit: 1, want: []string{"lies under /opt, a nova-sandbox system root", "--referee-dir ~/schema-referee"}},
		{name: "referee under macOS's", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "/Library/referee"}, exit: 1, want: []string{"lies under /Library"}},
		{name: "trial read under a system root", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--trial-read", "/usr/local/go"}, exit: 1, want: []string{"lies under /usr"}},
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
