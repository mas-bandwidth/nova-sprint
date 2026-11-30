package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// ultraWall_internal is the wall for a whole ultracode job on the fakes:
// each attempt's harness (by its proxy key's suffix) answers or waits for
// its cancel, its seal writes a bundle, its settle names a head, and its
// DONE-WHEN is red or green by attempt; a reviewer answers review(round).
type ultraWall_internal struct {
	git       *fakeGit
	mu        sync.Mutex
	block     map[string]bool           // attempt suffix: its harness runs until cancelled
	red       map[string]bool           // attempt suffix: its DONE-WHEN is red
	review    func(round string) string // a reviewer's result.json
	cancelled []string
	prompts   map[string][]string // per job: every prompt its harness was given
	applied   []string            // the job directories a bundle was applied in
}

func suffix_internal(consumer string) string {
	_, s, _ := strings.Cut(consumer, "~")
	return s
}

func (w *ultraWall_internal) RunHarness(ctx context.Context, j Job, argv, _ []string, _ time.Duration) (WallRunResult, error) {
	s := suffix_internal(j.Consumer)
	w.mu.Lock()
	if w.prompts == nil {
		w.prompts = map[string][]string{}
	}
	w.prompts[s] = append(w.prompts[s], strings.Join(argv, " "))
	block := w.block[s]
	w.mu.Unlock()
	if block {
		<-ctx.Done()
		w.mu.Lock()
		w.cancelled = append(w.cancelled, s)
		w.mu.Unlock()
		return WallRunResult{ExitCode: -1}, ctx.Err()
	}
	result := `{"result":"ok"}`
	if j.Kind == "read" {
		_, round, _ := strings.Cut(s, "r")
		result = w.review(round)
	}
	_ = os.WriteFile(filepath.Join(j.JobDir, "result.json"), []byte(result), 0o600)
	return WallRunResult{ExitCode: 0, Elapsed: time.Second}, nil
}

func (w *ultraWall_internal) RunStep(_ context.Context, j Job, argv []string, _ time.Duration) (WallRunResult, error) {
	switch {
	case len(argv) > 5 && argv[3] == "seal" && strings.Contains(j.Consumer, "~"):
		_ = os.WriteFile(argv[5], []byte("bundle of "+j.Consumer), 0o600)
	case len(argv) == 3 && argv[2] == settleScript_internal:
		return WallRunResult{Stdout: []byte(testWorkSHA + "\n")}, nil
	case len(argv) > 3 && argv[3] == "apply":
		w.mu.Lock()
		w.applied = append(w.applied, j.JobDir)
		w.mu.Unlock()
		if !strings.Contains(j.Consumer, "~") { // the job's own tree now holds the winner's head
			w.git.mu.Lock()
			w.git.dirtyByWT[j.WorktreeDir] = true
			w.git.mu.Unlock()
		}
	}
	return WallRunResult{}, nil
}

func (w *ultraWall_internal) RunTest(_ context.Context, j Job, _ string, _ time.Duration) (WallRunResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.red[suffix_internal(j.Consumer)] {
		return WallRunResult{ExitCode: 1, Output: []byte("--- FAIL: TestX")}, nil
	}
	return WallRunResult{ExitCode: 0}, nil
}

// Three attempts: one red at its gate, one still running, one green. The
// green one's head is the job's one push and report; the running one is
// cancelled; nothing of the group is left on disk.
func TestUltracodeFirstGreenAttemptIsTheJobsOnePush(t *testing.T) {
	t.Parallel()
	clock := testClock_internal()
	st, row := seedFakeStore_internal(t, clock)
	git := newFakeGit_internal()
	wall := &ultraWall_internal{git: git, block: map[string]bool{"a3": true}, red: map[string]bool{"a1": true}}
	sc := &StoreSprintClient{Store: st, Origin: git, Now: clock}
	root := t.TempDir()
	r, _ := NewRunner(Runner{Sleep: noSleep_internal, Host: "b1", RootDir: root, StateDir: root, Sprint: sc, Git: git, Wall: wall, Now: clock,
		Ultra: Ultra{Attempts: 3}})
	if err := r.StepRow(context.Background(), row); err != nil {
		t.Fatalf("StepRow: %v", err)
	}
	snap, _ := st.Snapshot(context.Background())
	if p := snap.Cards["p1"]; p.Head != testCommitSHA {
		t.Fatalf("want the winner's head reported, got %+v", p)
	}
	if pushes := git.pushes(); len(pushes) != 1 || pushes[0].sha != testCommitSHA {
		t.Fatalf("want one push, the winner's, got %+v", pushes)
	}
	if !slices.Equal(wall.cancelled, []string{"a3"}) {
		t.Fatalf("want the running attempt cancelled, got %v", wall.cancelled)
	}
	if !slices.Contains(wall.applied, filepath.Join(root, "jobs", "p1.w1")) {
		t.Fatalf("the winner's head was not applied in the job's tree: %v", wall.applied)
	}
	if _, err := os.Stat(filepath.Join(root, AttemptsDir, "p1.w1")); !os.IsNotExist(err) {
		t.Fatalf("the group left its attempts: %v", err)
	}
	if !strings.Contains(wall.prompts["a2"][0], attemptAngles[1]) || strings.Contains(wall.prompts["a1"][0], "Approach for this attempt") {
		t.Fatalf("want the first attempt's prompt as today's and the second with its angle")
	}
}

// One attempt and one reviewer: the reviewer's finding sends the attempt
// back for its fix round with the finding in its prompt, and the second
// review clears it.
func TestUltracodeReviewFindingIsFixedThenSubmitted(t *testing.T) {
	t.Parallel()
	clock := testClock_internal()
	st, row := seedFakeStore_internal(t, clock)
	git := newFakeGit_internal()
	wall := &ultraWall_internal{git: git, review: func(round string) string {
		if strings.HasPrefix(round, "1") {
			return `{"result":"fix","finding":"edge/worker/runner.go:12: the error is dropped"}`
		}
		return `{"result":"ok"}`
	}}
	sc := &StoreSprintClient{Store: st, Origin: git, Now: clock}
	root := t.TempDir()
	r, _ := NewRunner(Runner{Sleep: noSleep_internal, Host: "b1", RootDir: root, StateDir: root, Sprint: sc, Git: git, Wall: wall, Now: clock,
		Ultra: Ultra{Attempts: 1, Reviews: 1}})
	if err := r.StepRow(context.Background(), row); err != nil {
		t.Fatalf("StepRow: %v", err)
	}
	snap, _ := st.Snapshot(context.Background())
	if p := snap.Cards["p1"]; p.Head != testCommitSHA {
		t.Fatalf("want the fixed head reported, got %+v", p)
	}
	if ps := wall.prompts["a1"]; len(ps) != 2 || !strings.Contains(ps[1], "the error is dropped") {
		t.Fatalf("want a fix round carrying the finding, got %d runs", len(ps))
	}
	if len(wall.prompts["a1r1s1"]) != 1 || len(wall.prompts["a1r2s1"]) != 1 {
		t.Fatalf("want one reviewer in each of two rounds, got %v", wall.prompts)
	}
	if _, err := os.Stat(filepath.Join(root, AttemptsDir, "p1.w1")); !os.IsNotExist(err) {
		t.Fatalf("the group left its attempts or reviewers: %v", err)
	}
}

// With the flags left out the job runs exactly as before: no attempts root.
func TestUltracodeOffRunsTheJobAsBefore(t *testing.T) {
	t.Parallel()
	clock := testClock_internal()
	st, row := seedFakeStore_internal(t, clock)
	git := newFakeGit_internal()
	wall := &ultraWall_internal{git: git}
	sc := &StoreSprintClient{Store: st, Origin: git, Now: clock}
	root := t.TempDir()
	r, _ := NewRunner(Runner{Sleep: noSleep_internal, Host: "b1", RootDir: root, StateDir: root, Sprint: sc, Git: git, Wall: wall, Now: clock,
		Ultra: Ultra{Attempts: 1}})
	if err := r.StepRow(context.Background(), row); err != nil {
		t.Fatalf("StepRow: %v", err)
	}
	if len(wall.prompts[""]) != 1 || len(wall.prompts) != 1 {
		t.Fatalf("want one harness run under the job's own key, got %v", wall.prompts)
	}
}
