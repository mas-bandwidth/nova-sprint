package worker

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// TestEffortFlags: the take receipt's effort reaches claude as --effort and
// codex as its model_reasoning_effort config; opencode, which has no effort
// flag, and a job with no effort get none.
func TestEffortFlags(t *testing.T) {
	t.Parallel()
	j := Job{Consumer: "p1.w1", Kind: "work", Model: "anthropic/claude-opus", Effort: "xhigh", JobDir: t.TempDir()}
	argv, _ := (&ClaudeHarness{}).Command(j)
	if i := slices.Index(argv, "--effort"); i < 0 || argv[i+1] != "xhigh" || i > slices.Index(argv, "--") {
		t.Fatalf("claude argv %q", argv)
	}
	argv, _ = (&CodexHarness{}).Command(j)
	if i := slices.Index(argv, "-c"); i < 0 || argv[i+1] != `model_reasoning_effort="xhigh"` {
		t.Fatalf("codex argv %q", argv)
	}
	if argv, _ = (&OpenCodeHarness{}).Command(j); slices.Contains(argv, "--effort") {
		t.Fatalf("opencode argv %q", argv)
	}
	j.Effort = ""
	for _, h := range []Harness{&ClaudeHarness{}, &CodexHarness{}} {
		if argv, _ := h.Command(j); slices.Contains(argv, "--effort") || slices.Contains(argv, "-c") {
			t.Fatalf("%s with no effort: %q", h.Name(), argv)
		}
	}
}

// TestTakeReceiptEffortReachesTheJob: take --json's effort (and ai) decode
// into TakeInfo, and the job built from it carries the effort.
func TestTakeReceiptEffortReachesTheJob(t *testing.T) {
	t.Parallel()
	var info TakeInfo
	if err := json.Unmarshal([]byte(`{"consumer":"p1.w1","kind":"work","ai":"alice","effort":"high"}`), &info); err != nil {
		t.Fatal(err)
	}
	if info.AI != "alice" || info.Effort != "high" {
		t.Fatalf("%+v", info)
	}
	if job, _ := buildJob_internal(NextResponse{Row: "alice"}, info, t.TempDir(), "", time.Time{}); job.Effort != "high" {
		t.Fatalf("job effort %q", job.Effort)
	}
}
