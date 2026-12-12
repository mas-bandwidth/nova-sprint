package verbs

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// newRepo is the repository the tests move stream s to: a clone address on
// another server (an scp-like address, as git takes it).
const newRepo = "git@git.example:o/r.git"

// settled is the fixtures' sprint held for a move, with no work in flight:
// p1's attempt was withdrawn (p1 ready, no head), and p2 waits in review at
// its head with its read dealt and not taken.
func settled(s *store.Snapshot) {
	held(s)
	p1, w1, r1 := s.Cards["p1"], s.Cards["p1.w1"], s.Cards["p2.r1"]
	p1.State, w1.State, r1.State = "ready", "fail", "ready"
	s.Cards["p1"], s.Cards["p1.w1"], s.Cards["p2.r1"] = p1, w1, r1
}

// held holds stream s, as a move needs.
func held(s *store.Snapshot) {
	st := s.Streams["s"]
	st.Held = true
	s.Streams["s"] = st
}

// movedWorld is a world from the fixtures' sprint changed by snap, whose
// new repository has main at base and, with branch, p2's branch at head.
func movedWorld(t *testing.T, snap func(*store.Snapshot), branch bool) *world {
	t.Helper()
	s := sprint()
	snap(&s)
	w := worldFrom(t, s)
	w.origin.tips[newRepo+" main"] = base
	if branch {
		w.origin.tips[newRepo+" sprint/s/p2"] = head
	}
	return w
}

// stream set --repo moves a stream to another repository: one write,
// recorded as the stream-set op with the old and new repository; the
// stream keeps its base, position, mode, hold and gates, and its cards
// keep their state, branches and heads.
func TestStreamSetRepoMovesTheStream(t *testing.T) {
	t.Parallel()
	w := movedWorld(t, func(s *store.Snapshot) {
		settled(s)
		st := s.Streams["s"]
		st.Gates = []string{"make check"}
		s.Streams["s"] = st
	}, true)
	before := w.snap(t)
	want(t, w.do("carol", "stream", "set", "s", "--repo", newRepo), 0,
		"STREAM s repo="+newRepo+" (was o/r) base=main mode=auto forge=none applied at seq",
		"NOTE every card of s is taken, finished, read and landed at "+newRepo+" from now on",
		"NOTE cards whose recorded heads were found at "+newRepo+" (p2) keep them")
	after := w.snap(t)
	st := after.Streams["s"]
	if st.Repo != newRepo || st.Base != "main" || st.Mode != "auto" || st.Forge != "" || st.Pos != before.Streams["s"].Pos || !st.Held || !reflect.DeepEqual(st.Gates, []string{"make check"}) {
		t.Fatalf("stream %+v, want only its repository changed", st)
	}
	if !reflect.DeepEqual(after.Cards, before.Cards) {
		t.Fatalf("the move changed cards:\n%+v\nwas\n%+v", after.Cards, before.Cards)
	}
	evs, err := w.f.Events(context.Background(), before.Seq, 10)
	if err != nil || len(evs) != 1 || evs[0].Kind != "stream-set" || evs[0].Actor != "carol" || !evs[0].Accepted || evs[0].Receipt.Note != "repo o/r -> "+newRepo {
		t.Fatalf("the move's event %+v %v, want one accepted stream-set by carol noting the repositories", evs, err)
	}
	want(t, w.do("carol", "stream", "set", "s", "--repo", newRepo), 0, "unchanged")
}

// A head that is not its branch's tip at the new repository moves when it
// is on that tip or on the base there (read in a clone); a stream with
// forge github moves to another <org>/<repo>, its group branch made there.
func TestStreamSetRepoHeadOnBaseAndGitHub(t *testing.T) {
	t.Parallel()
	t.Run("a head on the base", func(t *testing.T) {
		t.Parallel()
		w := movedWorld(t, settled, false)
		w.origin.contains = true
		want(t, w.do("carol", "stream", "set", "s", "--repo", newRepo), 0, "STREAM s repo="+newRepo+" (was o/r)", "(p2) keep them")
	})
	t.Run("github to another org", func(t *testing.T) {
		t.Parallel()
		w := movedWorld(t, func(s *store.Snapshot) {
			settled(s)
			st := s.Streams["s"]
			st.Forge = "github"
			s.Streams["s"] = st
		}, false)
		to := "https://github.com/o2/r2.git"
		w.origin.tips[to+" main"], w.origin.tips[to+" sprint/s/p2"] = base, head
		want(t, w.do("carol", "stream", "set", "s", "--repo", "o2/r2"), 0, "STREAM s repo=o2/r2 (was o/r) base=main mode=auto forge=github applied at seq", "at "+to+" from now on")
		if got := w.snap(t).Streams["s"]; got.Repo != "o2/r2" || got.Forge != "github" {
			t.Fatalf("stream %+v", got)
		}
	})
	t.Run("github to another server, forge none", func(t *testing.T) {
		t.Parallel()
		w := movedWorld(t, func(s *store.Snapshot) {
			settled(s)
			st := s.Streams["s"]
			st.Forge = "github"
			s.Streams["s"] = st
		}, true)
		want(t, w.do("carol", "stream", "set", "s", "--repo", newRepo, "--forge", "none"), 0, "STREAM s repo="+newRepo+" (was o/r) base=main mode=auto forge=none applied at seq")
		if got := w.snap(t).Streams["s"]; got.Repo != newRepo || got.Forge != "" {
			t.Fatalf("stream %+v", got)
		}
	})
}

// Every refusal of a move, each on store.Fake with the sprint's records,
// leaves the stream and its cards as they were.
func TestStreamSetRepoRefusals(t *testing.T) {
	t.Parallel()
	gitHub := func(s *store.Snapshot) {
		settled(s)
		st := s.Streams["s"]
		st.Forge = "github"
		s.Streams["s"] = st
	}
	merging := func(s *store.Snapshot) {
		settled(s)
		r1, p2 := s.Cards["p2.r1"], s.Cards["p2"]
		r1.State, p2.State = "done", "merging"
		s.Cards["p2.r1"], s.Cards["p2"] = r1, p2
	}
	for _, c := range []struct {
		name   string
		snap   func(*store.Snapshot)
		branch bool
		prep   func(*world)
		as     string
		args   []string
		exit   int
		want   []string
	}{
		{name: "an unheld stream", snap: func(s *store.Snapshot) {
			settled(s)
			st := s.Streams["s"]
			st.Held = false
			s.Streams["s"] = st
		}, branch: true, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			want: []string{"stream s is not held; a move needs it held, so no consumer starts at the old repository while it moves",
				"nova-sprint hold s --reason \"<why>\", then set --repo again, and unhold it after"}},
		{name: "work in flight at the old address", snap: held, branch: true, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			want: []string{"stream s has work in flight at its repository o/r (p1.w1, p2.r1), which would push to and read the old address",
				"nova-sprint hold p1 p2 --reason \"<why>\", then set --repo again and unhold them"}},
		{name: "a card merging", snap: merging, branch: true, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			want: []string{"stream s has cards merging (p2), whose landing would land them at the old address", "let the landing settle them"}},
		{name: "a clone URL on a github stream", snap: gitHub, branch: true, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			want: []string{"stream s lands through github, which names its repository <org>/<repo>, not " + newRepo,
				"for a repository on another server, give it with --forge none: nova-sprint stream set s --repo " + newRepo + " --forge none"}},
		{name: "a repository this host cannot read", snap: settled, as: "carol", args: []string{"--repo", newRepo}, exit: 2,
			prep: func(w *world) { w.origin.err = errBroken },
			want: []string{"git ls-remote of " + newRepo + " failed", "then set the stream again"}},
		{name: "a repository without the base", snap: settled, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			prep: func(w *world) { delete(w.origin.tips, newRepo+" main") },
			want: []string{"branch main is not at " + newRepo + "'s origin (" + newRepo + ")", "push it, or pass --base <branch>, then set the stream again"}},
		{name: "a recorded head not there", snap: settled, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			want: []string{"1 recorded heads of stream s's cards are not at " + newRepo + ": p2 (sprint/s/p2 at cccccccccccc)",
				"git push " + newRepo + " <head>:refs/heads/<branch>", "nova-sprint replace <card> --by <card>"}},
		{name: "a fetch that fails looking for a head", snap: settled, as: "carol", args: []string{"--repo", newRepo}, exit: 2,
			prep: func(w *world) { w.origin.containsE = errBroken },
			want: []string{"the clone of " + newRepo + " could not be fetched or read to look for p2's head cccccccccccc (connection refused)", "make " + newRepo + " readable from this host"}},
		{name: "a branch there at another commit", snap: settled, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			prep: func(w *world) { w.origin.tips[newRepo+" sprint/s/p2"] = tip },
			want: []string{"are not at " + newRepo + ": p2 (sprint/s/p2 at cccccccccccc)"}},
		{name: "a worker", snap: settled, branch: true, as: "alice", args: []string{"--repo", newRepo}, exit: 1,
			want: []string{"stream set is the coordinator's"}},
		{name: "an unknown stream", snap: settled, branch: true, as: "carol", args: []string{"--repo", newRepo}, exit: 1,
			prep: func(w *world) {}, want: []string{"no stream"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := movedWorld(t, c.snap, c.branch)
			if c.prep != nil {
				c.prep(w)
			}
			stream := "s"
			if c.name == "an unknown stream" {
				stream = "nope"
			}
			before := w.snap(t)
			want(t, w.do(c.as, append([]string{"stream", "set", stream}, c.args...)...), c.exit, c.want...)
			after := w.snap(t)
			if !reflect.DeepEqual(after.Streams, before.Streams) || !reflect.DeepEqual(after.Cards, before.Cards) || after.Seq != before.Seq {
				t.Fatalf("a refused move wrote: seq %d -> %d, stream %+v", before.Seq, after.Seq, after.Streams["s"])
			}
		})
	}
}

// A card that changes between the move's read and its commit refuses the
// op on its gen, and an unhold on the stream fence; the move reads again,
// and is refused on what it now reads (a take: work in flight; a head
// recorded: the heads changed; the unhold: not held) or commits (an
// unrelated write: a beat).
func TestStreamSetRepoFencedOnItsCards(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		between store.Write
		exit    int
		want    string
	}{
		{"a take between", store.SetCardState{Card: "p2.r1", State: "working"}, 1, "stream s has work in flight at its repository o/r (p2.r1)"},
		{"a head recorded between", store.SetCardHead{Card: "p1", Head: tip}, 1, "the recorded heads of stream s's cards changed since this verb read them"},
		{"an unhold between", store.SetStreamHeld{Stream: "s", Held: false}, 1, "stream s is not held; a move needs it held"},
		{"a beat between", aliceBeat, 0, "STREAM s repo=" + newRepo + " (was o/r)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := movedWorld(t, settled, true)
			w.e.Store = between(w, "stream-set", c.between)
			r := w.do("carol", "stream", "set", "s", "--repo", newRepo)
			want(t, r, c.exit, c.want)
			if got := w.snap(t).Streams["s"].Repo; (c.exit == 0) != (got == newRepo) {
				t.Fatalf("stream s's repository is %s after exit %d", got, c.exit)
			}
			if c.exit != 0 && !strings.Contains(r.Output, "nova-sprint ") {
				t.Fatalf("a refusal without its remedy:\n%s", r.Output)
			}
		})
	}
}
