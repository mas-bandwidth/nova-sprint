package verbs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// A stream's gates (2026-11-10): commands every card of the stream passes
// at its finished head beside its own DONE-WHENs, declared on the stream so
// no brief has to remember them. stream add and stream set take --gate
// (repeatable, the whole list; --gate none clears it), each one command as
// a DONE-WHEN is; show, check and take carry them.

const genGate = "make generated-current"

func withGates(gates ...string) func(*store.Snapshot) {
	return func(s *store.Snapshot) {
		st := s.Streams["s"]
		st.Gates = gates
		s.Streams["s"] = st
	}
}

func TestStreamGatesSetAndCleared(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--gate", genGate, "--gate", "sh -c 'go vet ./... | tee vet.log'"), 0,
		"STREAM t repo=o/r base=main mode=auto forge=none applied at seq", "GATE "+genGate+"\nGATE sh -c 'go vet ./... | tee vet.log'\n")
	if got := w.snap(t).Streams["t"].Gates; !slices.Equal(got, []string{genGate, "sh -c 'go vet ./... | tee vet.log'"}) {
		t.Fatalf("gates %q", got)
	}
	want(t, w.do("carol", "stream", "set", "t", "--gate", "make check"), 0, "STREAM t mode=auto forge=none applied at seq", "GATE make check\n")
	want(t, w.do("carol", "stream", "set", "t", "--gate", "make check"), 0, "STREAM t mode=auto forge=none unchanged", "GATE make check\n")
	want(t, w.do("carol", "show", "t"), 0, "\"gates\": [\n    \"make check\"\n  ]")
	want(t, w.do("carol", "stream", "set", "t", "--mode", "hand"), 0, "STREAM t mode=hand forge=none applied", "GATE make check\n")
	want(t, w.do("carol", "stream", "set", "t", "--gate", "none"), 0, "STREAM t mode=hand forge=none applied", "GATES none\n")
	if got := w.snap(t).Streams["t"]; got.Gates != nil || got.Mode != "hand" {
		t.Fatalf("stream %+v, want no gates, mode kept", got)
	}
	if out := w.do("carol", "show", "t").Output; strings.Contains(out, "gates") {
		t.Fatalf("show of a stream with no gates names gates:\n%s", out)
	}
}

// A gate that is not one command is refused at stream add and stream set,
// in the words add refuses a bad DONE-WHEN with, and nothing is written.
func TestStreamGateRefusals(t *testing.T) {
	t.Parallel()
	runCases(t, []tcase{
		{name: "add a pipe", as: "carol", args: []string{"stream", "add", "t", "--repo", "o/r", "--gate", "make gen | tee out"}, exit: 1,
			want: []string{"stream t: gate make gen | tee out is not one command", "sh -c '...'", "nova-sprint stream add t --gate <command> again"}},
		{name: "set a sentence", as: "carol", args: []string{"stream", "set", "s", "--gate", "Verify the generated tree is current"}, exit: 1,
			want: []string{"stream s: gate Verify the generated tree is current is not one command", "nova-sprint stream set s --gate <command> again"}},
		{name: "none with another", as: "carol", args: []string{"stream", "set", "s", "--gate", "none", "--gate", genGate}, exit: 2,
			want: []string{"--gate none clears the gates and is given alone"}},
		{name: "set of nothing", as: "carol", args: []string{"stream", "set", "s"}, exit: 2, want: []string{"stream set changes --mode, --forge, --api, --gate"}},
	})
	w := newWorld(t)
	w.do("carol", "stream", "set", "s", "--gate", "make gen | tee out")
	if got := w.snap(t).Streams["s"].Gates; got != nil {
		t.Fatalf("a refused gate was written: %q", got)
	}
}

// check prints each gate of each stream, and a stored gate that does not
// parse (a restore, an older build) is red naming the fix.
func TestCheckPrintsTheStreamGates(t *testing.T) {
	t.Parallel()
	s := sprint()
	withGates(genGate)(&s)
	w := worldFrom(t, s)
	healthy(t, w)
	want(t, w.do("", "check"), 0, "CHECK stream s: o/r reachable, base main at bbbbbbbbbbbb\nCHECK stream s gate: "+genGate+" (every card of the stream passes it at its finished head)\n")
	s = sprint()
	withGates("make gen | tee out")(&s)
	w = worldFrom(t, s)
	healthy(t, w)
	want(t, w.do("", "check"), 1, "CHECK RED stream s: gate make gen | tee out is not one command", "nova-sprint stream set s --gate <command> again")
}

// A gate red at a base excuses the cards that met it there, each saying so
// in its reason (a bench worker's report, a friend's finish) or a read's
// finding. check counts them, one red line per gate and base, so a red
// base is not seen only one card's reason at a time.
func TestCheckNamesAStreamGateRedAtBase(t *testing.T) {
	t.Parallel()
	s := sprint()
	withGates(genGate)(&s)
	red := strings.Repeat("c", 40)
	for id, line := range map[string]string{
		"p1.w1": "stream gate " + genGate + " is red at base " + red,
		"p2.r1": "the work holds; stream gate " + genGate + " is red at base " + red + "; stream gate make lint is red at base " + red,
	} {
		c := s.Cards[id]
		c.Reason = line
		s.Cards[id] = c
	}
	w := worldFrom(t, s)
	healthy(t, w)
	want(t, w.do("", "check"), 1, "CHECK RED stream s: stream gate "+genGate+" is red at base cccccccccccc (2 cards excused)", "make the gate green at the stream's tip")
	if out := w.do("", "check").Output; strings.Contains(out, "make lint is red") {
		t.Fatalf("check names a red at base for a gate the stream does not have:\n%s", out)
	}
}

// A bench worker below the release that runs stream gates ignores the
// receipt's stream_gates and reports ok without them: stream add and
// stream set warn naming those hooked bench rows, and check warns per
// stream with gates. Neither refuses; a friend row (it never beats) is
// not a bench and runs its gates itself.
func TestStreamGatesWarnOfWorkersThatDoNotRunThem(t *testing.T) {
	t.Parallel()
	old := func(s *store.Snapshot) {
		for n, v := range map[string]string{"alice": "v2.0.36", "bob": streamGatesRelease} {
			r := s.Rows[n]
			r.Version = v
			s.Rows[n] = r
		}
	}
	s := sprint()
	old(&s)
	w := worldFrom(t, s)
	healthy(t, w)
	warn := "rows alice run a worker below " + streamGatesRelease + " that does not run stream gates"
	want(t, w.do("carol", "stream", "set", "s", "--gate", genGate), 0, "GATE "+genGate+"\nWARN stream s: "+warn)
	want(t, w.do("", "check"), 0, "CHECK WARN stream s: "+warn)
	want(t, w.do("carol", "stream", "add", "t", "--repo", "o/r", "--gate", genGate), 0, "WARN stream t: "+warn)
	if out := w.do("carol", "stream", "set", "s", "--gate", "none").Output; strings.Contains(out, "WARN") {
		t.Fatalf("clearing the gates warns:\n%s", out)
	}
	s = sprint()
	withGates(genGate)(&s)
	for _, n := range []string{"alice", "bob"} {
		r := s.Rows[n]
		r.Version = streamGatesRelease
		s.Rows[n] = r
	}
	w = worldFrom(t, s)
	healthy(t, w)
	if out := w.do("", "check").Output; strings.Contains(out, "does not run stream gates") {
		t.Fatalf("check warns with every bench at %s:\n%s", streamGatesRelease, out)
	}
}

// take's receipt carries the stream's gates for the bench worker, and its
// text gives a work card's friend row each as a STREAM GATE line and the
// rule for one red at the base too; a read never runs DONE-WHEN or stream
// gate commands, and a stream with none adds nothing.
func TestTakeCarriesTheStreamGates(t *testing.T) {
	t.Parallel()
	s := sprint()
	withGates(genGate)(&s)
	w := worldFrom(t, s)
	var got takeReceipt
	if err := json.Unmarshal([]byte(w.ok(t, "alice", "take", "p1.w1@1", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.StreamGates, []string{genGate}) {
		t.Fatalf("receipt stream_gates %q", got.StreamGates)
	}
	want(t, w.do("alice", "take", "p1.w1@1"), 0, "\nSTREAM GATE: "+genGate+"\n", "Run every stream gate", "--reason \"stream gate <command> is red at base")
	readOut := w.ok(t, "bob", "take", "p2.r1@1")
	if !strings.Contains(readOut, "Do not run done-when or stream gate commands") {
		t.Fatalf("read take does not forbid running gates:\n%s", readOut)
	}
	for _, bad := range []string{"STREAM GATE:", "Run every done-when", "Run every stream gate", "Name such a gate in the yes's --finding"} {
		if strings.Contains(readOut, bad) {
			t.Fatalf("read take carries %q:\n%s", bad, readOut)
		}
	}
	plain := newWorld(t)
	if err := json.Unmarshal([]byte(plain.ok(t, "alice", "take", "p1.w1@1", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	if got.StreamGates == nil || len(got.StreamGates) != 0 {
		t.Fatalf("receipt stream_gates %#v, want [] for a stream with none", got.StreamGates)
	}
	if out := plain.do("alice", "take", "p1.w1@1").Output; strings.Contains(out, "STREAM GATE") || strings.Contains(out, "stream gate") {
		t.Fatalf("take of a stream with no gates names them:\n%s", out)
	}
}
