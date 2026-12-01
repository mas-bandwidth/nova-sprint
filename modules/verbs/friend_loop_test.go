package verbs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// A held worker with nothing in hand is told it is held, and why: the run
// deals a held row nothing, so "nothing needs you" would leave a friend
// waiting on a bus that never brings it a deal (the 2026-11-30 audit: every
// friend row held by the Epoch 8 rule, each told only "wait for the bus").
func TestNextNamesAHeldRowsHold(t *testing.T) {
	t.Parallel()
	s := sprint()
	delete(s.Cards, "p2.r1") // bob's hand empty
	bob := s.Rows["bob"]
	bob.Held, bob.Reason = true, "friends write and read cards"
	s.Rows["bob"] = bob
	w := worldFrom(t, s)
	activePolicy(t, w)
	r := w.do("bob", "next")
	want(t, r, 0, "NEXT bob is held (friends write and read cards): the sprint deals it nothing until the coordinator unholds it")
	// a held row's cards in hand answer first: the hold returns them, but a
	// card it still holds is its step
	alice := s.Rows["alice"]
	alice.Held, alice.Reason = true, "r"
	s.Rows["alice"] = alice
	w = worldFrom(t, s)
	activePolicy(t, w)
	r = w.do("alice", "next")
	want(t, r, 0, "NEXT work p1.w1 is in hand with alice")
	if strings.Contains(r.Output, "is held") {
		t.Fatal(r.Output)
	}
}

// Inside Nexus the AI's bus hook is the Nexus server's: a refusal for a name
// not on the bus names that, never the Monitor recipe the AI cannot run
// (emma, 2026-11-30, after a Nexus restart left her out of its bus roster).
func TestNotOnTheBusInsideNexusNamesTheServer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.bus.present["alice"] = false
	r := w.do("alice", "take", "p1.w1@1")
	want(t, r, 1, "alice is not on the bus", "nova-bus hook --as alice under your session's Monitor tool")
	w.e.BusOwner = BusOwnerNexus
	r = w.do("alice", "take", "p1.w1@1")
	want(t, r, 1, "alice is not on the bus", "the Nexus server keeps alice's bus hook", "startup.bus_owner nexus-server")
	if strings.Contains(r.Output, "Monitor") {
		t.Fatal(r.Output)
	}
}

// A friend's beat with no flags is refused as a refusal (exit 1) that says
// beat is a bench's, never a parse failure of an empty load.
func TestBeatWithoutFlagsSaysItIsABenchs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.do("alice", "beat")
	want(t, r, 1, "beat is a bench's heartbeat", "a friend row sends none")
	if strings.Contains(r.Output, "byte -1") {
		t.Fatal(r.Output)
	}
	want(t, w.do("alice", "beat", "--load1", "x", "--cores", "1", "--slots-used", "0", "--slots-total", "1"), 2, "--load1 takes")
}

// A row with no hook at all is refused as not hooked in, never "hook in
// first": a wrapper that answers "hook in first" by hooking the caller
// (Nexus's nexus_sprint) made rowan a dealable worker on a looking verb
// (policy show, 2026-11-30). "hook in first" stays for a hook replaced by a
// new bus hook.
func TestNeverHookedIsNotHookInFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.do("dave", "policy", "show")
	want(t, r, 1, "SPRINT REFUSED policy show: dave is not hooked in to the sprint: nova-sprint hook --as dave --role worker")
	if strings.Contains(r.Output, "hook in first") {
		t.Fatal(r.Output)
	}
	w.bus.session = map[string]string{"alice": "bus-2"}
	want(t, w.do("alice", "policy", "show"), 1, "SPRINT REFUSED policy show: hook in first: nova-sprint hook --as alice --role worker")
}

// show with no name is an index a tool result holds (a live epoch's whole
// snapshot is a megabyte); --all is the whole snapshot.
func TestShowWithNoNameIsAnIndex(t *testing.T) {
	t.Parallel()
	s := sprint()
	st := s.Streams["s"]
	st.Held = true
	s.Streams["s"] = st
	w := worldFrom(t, s)
	r := w.do("alice", "show")
	want(t, r, 0, `"name": "s"`, `"held": true`, `"name": "alice"`, `"producers": {`, "show --all prints everything")
	if strings.Contains(r.Output, `"brief"`) || strings.Contains(r.Output, `"Cards"`) {
		t.Fatalf("the index carries card records:\n%s", r.Output)
	}
	want(t, w.do("alice", "show", "--all"), 0, `"Cards"`)
}

// queue --json is the same producers as one JSON array, and --state narrows
// either form to one state (Johnny, inside Nexus, 2026-11-30).
func TestQueueJSONAndState(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	text := w.do("alice", "queue")
	want(t, text, 0, "p1 stream=s")
	r := w.do("alice", "queue", "--json")
	want(t, r, 0, `"id":"p1"`)
	var got []queueEntry
	if err := json.Unmarshal([]byte(r.Output), &got); err != nil || len(got) == 0 {
		t.Fatalf("queue --json is not a JSON array of producers: %v\n%s", err, r.Output)
	}
	for _, q := range got {
		if q.Needs == nil || q.Holders == nil {
			t.Fatalf("null list in %+v", q)
		}
		other := map[string]bool{}
		for _, e := range got {
			if e.State != q.State {
				other[e.State] = true
			}
		}
		one := w.do("alice", "queue", "--state", q.State, "--json")
		var only []queueEntry
		if err := json.Unmarshal([]byte(one.Output), &only); err != nil || len(only) == 0 {
			t.Fatalf("--state %s: %v\n%s", q.State, err, one.Output)
		}
		for _, e := range only {
			if e.State != q.State {
				t.Fatalf("--state %s printed %+v", q.State, e)
			}
		}
	}
	want(t, w.do("alice", "queue", "--state", "nonesuch"), 0, "the queue is empty")
}

// A worker with nothing owed is told which streams are held: "nothing needs
// you" alone, while the stream it works is held, waits for ever (Johnny,
// friends-work held, 2026-11-30).
func TestNextNamesHeldStreams(t *testing.T) {
	t.Parallel()
	if msg, _ := streamsAnswer(heldSnap(false)); msg != "nothing needs you" {
		t.Fatal(msg)
	}
	msg, next := streamsAnswer(heldSnap(true))
	if !strings.Contains(msg, "stream s") || !strings.Contains(msg, "until the coordinator unholds them") || next != waitNext {
		t.Fatal(msg, next)
	}
}

func heldSnap(held bool) store.Snapshot {
	return store.Snapshot{
		Streams: map[string]store.Stream{"s": {Name: "s", Held: held}, "t": {Name: "t"}},
		Cards: map[string]store.Card{
			"p1": {ID: "p1", Kind: "producer", Stream: "s", State: "waiting"},
			"p2": {ID: "p2", Kind: "producer", Stream: "t", State: "waiting"},
		},
	}
}
