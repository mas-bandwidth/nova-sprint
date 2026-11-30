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

const refDir = "/opt/nova/schema-referee"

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

func TestStreamIsolationRefusals(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "unknown isolation", as: "carol", args: []string{"stream", "set", "s", "--isolation", "strict"}, exit: 2, want: []string{"--isolation is trial, or none"}},
		{name: "referee off trial", as: "carol", args: []string{"stream", "set", "s", "--referee", "./dispatch", "--referee-dir", refDir}, exit: 2, want: []string{"a referee runs only on a trial stream"}},
		{name: "referee no dir", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch"}, exit: 2, want: []string{"a referee needs its directory"}},
		{name: "relative dir", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "referee"}, exit: 2, want: []string{"--referee-dir is the referee's directory on every bench"}},
		{name: "referee a pipe", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./a | tee b", "--referee-dir", refDir}, exit: 1, want: []string{"referee ./a | tee b is not one command"}},
		{name: "home-relative escape", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee", "./dispatch", "--referee-dir", "/opt/r:~/../x"}, exit: 2, want: []string{"--referee-dir is the referee's directory on every bench"}},
		{name: "trial read off trial", as: "carol", args: []string{"stream", "set", "s", "--trial-read", "~/sdk/bin"}, exit: 2, want: []string{"--trial-read is a trial stream's"}},
		{name: "trial read the home", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--trial-read", "~/sdk/bin:~/"}, exit: 2, want: []string{"--trial-read is the toolchain directories"}},
		{name: "base red no referee", as: "carol", args: []string{"stream", "set", "s", "--isolation", "trial", "--referee-base-red", "yes"}, exit: 2, want: []string{"go with a referee"}},
	})
}

// Reversed: a trial stream's work card is refused to a taker that does not
// isolate (a friend row, an older bench worker), before the acknowledgement;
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
	if out := w.ok(t, "bob", "take", "p2.r1@1", "--json"); strings.Contains(out, "referee") || strings.Contains(out, "isolation") {
		t.Fatalf("a read's receipt carries the trial: %s", out)
	}
	plain := newWorld(t)
	if out := plain.ok(t, "alice", "take", "p1.w1@1", "--json"); strings.Contains(out, "isolation") {
		t.Fatalf("an ordinary stream's receipt carries isolation: %s", out)
	}
}
