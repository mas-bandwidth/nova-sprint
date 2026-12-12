package verbs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/roster"
)

// TestBriefAIEffortLint: a brief may name one AI row and one EFFORT level;
// a bad name, a level outside the five, a repeat or a lower-case key is
// refused at the line, naming the rule.
func TestBriefAIEffortLint(t *testing.T) {
	t.Parallel()
	good := "tier: pro\nPATHS: a.go\nTEST: go test ./...\nDONE-WHEN: go test ./...\n\nDo it.\n"
	with := func(meta string) string { return strings.Replace(good, "PATHS: a.go", "PATHS: a.go\n"+meta, 1) }
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		if _, err := parseBrief("b1", with("AI: carol\nEFFORT: "+level)); err != nil {
			t.Fatalf("EFFORT %s: %v", level, err)
		}
	}
	for rule, text := range map[string]string{
		"line 3 must contain a valid AI section (once: one row name":                              with("AI: two words"),
		"line 4 must contain a valid AI section":                                                  with("AI: carol\nAI: dave"),
		"line 3 must contain a valid EFFORT section (once: one of low, medium, high, xhigh, max)": with("EFFORT: extreme"),
		"line 4 must contain a valid EFFORT section":                                              with("EFFORT: low\nEFFORT: high"),
		"line 3 must contain a valid AI section ":                                                 with("ai: carol"),
	} {
		_, err := parseBrief("b1", text)
		if err == nil || !strings.Contains(err.Error(), rule) {
			t.Fatalf("%q: %v", rule, err)
		}
	}
}

// TestCardAdmissionAI: add refuses a card whose AI names no row nova-config
// lists, or a row that does not serve the card's tier, each with its fix; a
// pinned card whose AI serves the tier is added though no other row does.
func TestCardAdmissionAI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := func(id, meta string) []string {
		text := "tier: pro\nPATHS: a.go\nTEST: go test ./...\nDONE-WHEN: go test ./...\n" + meta + "\nDo it.\n"
		return []string{"add", "--stream", "s", "--brief-file", briefFile(t, dir, id, text)}
	}
	onlyCarolFlash := func(_ *testing.T, w *world) {
		c := w.roster.ro.Kin["carol"]
		c.Tiers = []string{"flash"}
		w.roster.ro.Kin["carol"] = c
	}
	onlyDavePro := func(_ *testing.T, w *world) {
		w.roster.ro = roster.Roster{
			Workers: map[string]roster.Worker{"alice": {Name: "alice", Width: 1, Tiers: []string{"flash"}, Harness: roster.WorkerHarness}},
			Kin:     map[string]roster.Kin{"carol": {Name: "carol", Width: 1, Tiers: []string{"flash"}}, "dave": {Name: "dave", Width: 1, Tiers: []string{"pro"}}},
			Friends: map[string]bool{"carol": true, "dave": true},
		}
	}
	runCases(t, []tcase{
		{name: "an unknown AI", as: "carol", args: b("a1", "AI: zed\nEFFORT: high\n"), exit: 1,
			want: []string{"card a1: AI zed is no row in nova-config", "nova-config friend list", "drop the AI line"}},
		{name: "an AI not serving the tier", as: "carol", args: b("a2", "AI: carol\n"), exit: 1, prep: onlyCarolFlash,
			want: []string{"card a2: AI carol does not serve tier pro", "nova-sprint friend set carol --tiers ...,pro"}},
		{name: "an AI serving the tier", as: "carol", args: b("a3", "AI: dave\nEFFORT: max\n"), exit: 0, prep: onlyDavePro, want: []string{"ADDED 1 cards"}},
		{name: "a bench AI", as: "carol", args: b("a4", "AI: alice\n"), exit: 0, want: []string{"ADDED 1 cards"}},
		{name: "an effort the friend's harness lacks", as: "carol", args: b("a5", "AI: dave\nEFFORT: max\n"), exit: 1,
			want: []string{"card a5: AI dave runs codex, which takes no EFFORT max (it takes: low, medium, high, xhigh)", "drop the EFFORT line"}},
		{name: "an effort the friend's harness takes", as: "carol", args: b("a6", "AI: carol\nEFFORT: max\n"), exit: 0, want: []string{"ADDED 1 cards"}},
		{name: "a bench's harness is its worker's to check", as: "carol", args: b("a7", "AI: alice\nEFFORT: max\n"), exit: 0, want: []string{"ADDED 1 cards"}},
	})
}

// TestTakeAndShowCarryAIEffort: a pinned work card's take receipt and text
// and its show carry the brief's AI and EFFORT; a read's receipt carries
// neither (reads are not pinned).
func TestTakeAndShowCarryAIEffort(t *testing.T) {
	t.Parallel()
	pin := "\nAI: alice\nEFFORT: xhigh"
	s := sprint()
	for _, id := range []string{"p1", "p1.w1", "p2.r1"} {
		c := s.Cards[id]
		c.Brief += pin
		s.Cards[id] = c
	}
	w := worldFrom(t, s)
	var got takeReceipt
	if err := json.Unmarshal([]byte(w.ok(t, "alice", "take", "p1.w1@1", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	if got.AI != "alice" || got.Effort != "xhigh" {
		t.Fatalf("work receipt ai=%q effort=%q", got.AI, got.Effort)
	}
	want(t, w.do("alice", "take", "p1.w1@1"), 0, "ai=alice effort=xhigh (run this attempt at effort xhigh)")
	var read takeReceipt
	if err := json.Unmarshal([]byte(w.ok(t, "bob", "take", "p2.r1@1", "--json")), &read); err != nil {
		t.Fatal(err)
	}
	if read.AI != "" || read.Effort != "" {
		t.Fatalf("read receipt ai=%q effort=%q", read.AI, read.Effort)
	}
	want(t, w.do("alice", "show", "p1"), 0, `"ai": "alice"`, `"effort": "xhigh"`)
	if out := worldFrom(t, sprint()).do("alice", "show", "p1").Output; strings.Contains(out, `"ai"`) || strings.Contains(out, `"effort"`) {
		t.Fatalf("an unpinned card shows ai or effort:\n%s", out)
	}
}
