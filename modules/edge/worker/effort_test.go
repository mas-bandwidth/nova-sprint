package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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

// TestEffortTheRowCannotRun: a work job whose effort its harness does not
// take (opencode: none; codex: no max) is refused before it runs, and a
// provider's refusal of the effort after it ran is a fault, never a fail;
// both are missing-route faults (route effort-<level>), so the card waits
// for the coordinator instead of returning to its pinned row.
func TestEffortTheRowCannotRun(t *testing.T) {
	t.Parallel()
	j := Job{Consumer: "p1.w1", Kind: "work", Model: "openai/gpt-5", Effort: "max"}
	if why := effortRefusal_internal("codex", j); !strings.HasPrefix(why, "missing-route: effort-max the codex harness takes no effort max (it takes: low, medium, high, xhigh)") {
		t.Fatalf("codex max: %q", why)
	}
	j.Effort = "low"
	if why := effortRefusal_internal("opencode", j); !strings.Contains(why, "the opencode harness takes no effort low (it takes: none)") {
		t.Fatalf("opencode: %q", why)
	}
	for _, ok := range []Job{{Kind: "work", Effort: "max"}, {Kind: "read", Effort: "max"}, {Kind: "work"}} {
		h := "claude"
		if ok.Kind == "read" || ok.Effort == "" {
			h = "opencode"
		}
		if why := effortRefusal_internal(h, ok); why != "" {
			t.Fatalf("%s %+v refused: %s", h, ok, why)
		}
	}
	j = Job{Consumer: "p1.w1", Kind: "work", Model: "openai/gpt-5", Effort: "xhigh", JobDir: t.TempDir()}
	tail := []byte(`ERROR: 400 Bad Request: {"error":{"message":"Unsupported value: 'xhigh' is not supported with this model for reasoning.effort"}}`)
	out := ClassifyJob(&CodexHarness{}, j, 1, time.Second, 0, tail)
	if out.Result != "fault" || !strings.HasPrefix(out.Reason, "missing-route: effort-xhigh the provider refused effort xhigh for openai/gpt-5") {
		t.Fatalf("provider refusal: %+v", out)
	}
	j.Effort = ""
	if out := ClassifyJob(&CodexHarness{}, j, 1, time.Second, 0, tail); out.Result == "fault" && strings.HasPrefix(out.Reason, "missing-route:") {
		t.Fatalf("no effort asked, yet an effort fault: %+v", out)
	}
}

// TestRunStepRefusesAnEffortBeforeTheHarness: the runner never starts a
// harness for an effort it cannot take; the refusal is the run's error, as
// the harvest reports it (a missing-route fault).
func TestRunStepRefusesAnEffortBeforeTheHarness(t *testing.T) {
	t.Parallel()
	ex := &wallExec{}
	r := crRunner_internal(t, &crSprint{}, &OSReserveWall{Exec: ex})
	r.Harnesses = map[string]Harness{"opencode": &OpenCodeHarness{}}
	dir := t.TempDir()
	job := Job{Consumer: "p1.w1", Kind: "work", Row: "b1", JobDir: dir, WorktreeDir: dir, HarnessName: "opencode", Model: "deepseek/deepseek-flash", Effort: "high"}
	var rec JobRecord
	_, err := r.runStep_internal(context.Background(), job, &rec)
	var er *effortRefusedError
	if !errors.As(err, &er) || !strings.HasPrefix(er.why, "missing-route: effort-high the opencode harness takes no effort high") {
		t.Fatalf("runStep: %v", err)
	}
	if len(ex.argvs) != 0 {
		t.Fatalf("the harness ran: %q", ex.argvs)
	}
}
