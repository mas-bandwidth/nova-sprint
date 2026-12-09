package card

import "testing"

// TestPinnedAIAndEffort: the brief's AI and EFFORT lines are read from the
// metadata only (after the tier line, before the blank line); a brief
// without them names neither.
func TestPinnedAIAndEffort(t *testing.T) {
	t.Parallel()
	brief := "tier: pro\nPATHS: a.go\nAI: carol\nEFFORT: xhigh\n\nAI: not this one\nEFFORT: low\n"
	if got := PinnedAI(brief); got != "carol" {
		t.Fatalf("PinnedAI = %q", got)
	}
	if got := Effort(brief); got != "xhigh" {
		t.Fatalf("Effort = %q", got)
	}
	if PinnedAI("tier: pro\nPATHS: a.go\n\nAI: carol\n") != "" || Effort("tier: pro\n\nEFFORT: max\n") != "" {
		t.Fatal("a line in the prose was read as metadata")
	}
}
