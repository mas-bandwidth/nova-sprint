package worker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

type runnerJobDirState_internal struct {
	exists  bool
	creates int
	pid     int
	resID   int
	pushed  bool
	outcome string
	bounced bool
	stopped bool
	sealed  bool
	// keepsPrior: the job's head still descends from the head it
	// started from; a Rebase step sets it from the git the stream step runs.
	keepsPrior bool
	// The deal's prior head (none, unfinished, finished); atPrior: the
	// harvest found no new head; nothingNew: failed as
	// "committed nothing over the prior head" (Runner.tla, 2026-11-11).
	prior      string
	atPrior    bool
	nothingNew bool
	// tree: a process the job started is still running; read back from
	// the walk's job process table, which only the worker's KillJob empties.
	tree bool
	// stale: the job was staged on a prior head with no merge of the
	// stream's tip; read from the record the worker's stage step left.
	stale bool
	// notRun: the stream-and-test step met a gate it could not run (a
	// missing toolchain or network); its outcome is the code's.
	notRun bool
}

type runnerAppliedOp_internal struct {
	id  int
	c   string
	res string
}

type runnerEnvState_internal struct {
	crashes   int
	storeDown bool
	crashed   bool
	returned  [2]bool // c1, c2: the hand a restart's self-unhook gave back
	restarted bool
	tries     int // the start's refused unhooks, this start
	refusals  int // all of them
}

// runnerBranch_internal is Runner.tla's branch[c]: who wrote the card
// branch's tip on origin (none, job, holder), whether the next holder did,
// and the job's pushes after its consumer was final (defect 78); the head
// the store learned (known) and the one the next holder's take started it
// from (from: unset before that take), each by its writer.
type runnerBranch_internal struct {
	tip         string
	holderWrote bool
	finalPushes int
	known, from string
}

type runnerTraceStep_internal struct {
	action       string
	arg          string
	storeState   map[string]string
	jobState     map[string]string
	slotsInUse   int
	width        int
	jobDir       map[string]runnerJobDirState_internal
	harnessAlive map[string]int
	appliedOps   []runnerAppliedOp_internal
	env          runnerEnvState_internal
	pass         string
	branch       map[string]runnerBranch_internal
}

type runnerWalkHarness_internal struct {
	st         *store.Fake
	rootDir    string
	t0         time.Time
	stepN      int
	jobState   map[string]string
	creates    map[string]int
	pushed     map[string]bool
	bounced    map[string]bool
	alive      map[string]int
	slotsInUse int
	applied    map[int]runnerAppliedOp_internal
	env        runnerEnvState_internal
	pass       string                // the wake loop's pass: idle or planning
	stopped    map[string]bool       // kept by the worker's stop, unreported
	gone       map[string]*JobRecord // the record a retire left, its directory gone
	takes      map[string]int
	runner     *Runner            // its stopped_internal, pushBranch_internal, finalJob_internal and busHook_internal are the walk's
	sc         *StoreSprintClient // the runner's sprint: its unhook is the start's
	procs      *fakeProcTable     // the runner's process table: a live harness, and the kills
	git        *fakeGit           // origin: the card branches, and every push the runner made
	finalAt    map[string]int
	holder     map[string]bool
	wall       *stepWall_internal // the runner's wall: every seal step it ran
	sealedAt   map[string]int     // the seal steps the wall had run on c's tree at c's last Run
	dropped    map[string]bool    // a Rebase step whose git did not keep c's history
	known      map[string]string  // the head a re-deal's store prior carries: a release reports its own
	from       map[string]string  // the next holder's start, once it took c's card: StartHead is the code bound here; take's origin read is TestTakeHandsOverTheBranchTip's
	took       map[string]bool
	prior      map[string]string // the deal: each consumer's prior head by kind, chosen by the walk's seed
	atPrior    map[string]bool   // the harvest found no new head
	nothingNew map[string]bool
	stale      map[string]bool        // staged on a prior head with no merge of the stream tip
	notRun     map[string]bool        // a gate of the stream-and-test step did not run
	trees      *walkJobTrees_internal // the processes each job left running
	rng        *rand.Rand             // the walk's: a harvest at the prior head, red done-whens there
	// atPriorAlways: every harvest of a job with a prior head finds no new
	// head (the scripted walk's).
	atPriorAlways bool
}

func newRunnerWalkHarness_internal(t *testing.T) *runnerWalkHarness_internal {
	t.Helper()
	st := store.NewFake()
	t0 := time.Unix(1000, 0).UTC()
	rec, err := st.Apply(context.Background(), store.Op{
		ID:    "op-seed",
		Epoch: 1,
		Actor: "sprint",
		Kind:  "deal",
		At:    t0,
		Writes: []store.Write{
			store.PutStream{Name: "s1", Repo: "repo", Base: "main", Pos: 1},
			store.PutRow{Name: "vision.ds"},
			store.SetRowState{Row: "vision.ds", State: "up"},
			store.PutCard{ID: "p1", Kind: "producer", Stream: "s1", Tier: "pro"},
			store.PutCard{ID: "p2", Kind: "producer", Stream: "s1", Tier: "pro"},
			store.SetCardState{Card: "p1", State: "working"}, // its consumer is working: an unhook's withdraw releases it
			store.SetCardState{Card: "p2", State: "working"},
			store.PutCard{ID: "c1", Kind: "work", Of: "p1", Stream: "s1", Holder: "vision.ds", Tier: "pro", Attempt: 1},
			store.SetCardState{Card: "c1", State: "working"}, // the deal is the take (defect 52)
			store.PutCard{ID: "c2", Kind: "work", Of: "p2", Stream: "s1", Holder: "vision.ds", Tier: "pro", Attempt: 1},
			store.SetCardState{Card: "c2", State: "working"},
		},
	})
	if err != nil || !rec.Accepted {
		t.Fatalf("seed runner walk: err=%v rec=%+v", err, rec)
	}
	root, git := t.TempDir(), newFakeGit_internal()
	git.baseTip = testRebSHA // the stream moved on since every prior head: a retry's stage merges it in
	wall := &stepWall_internal{fakeWall: &fakeWall{}, steps: &[][]string{}}
	procs := &fakeProcTable{alive: map[string]bool{}}
	sc := &StoreSprintClient{Store: st, Hooked: map[string]string{"vision.ds": "worker"}, Now: func() time.Time { return t0 }}
	trees := &walkJobTrees_internal{running: map[string]bool{}}
	return &runnerWalkHarness_internal{
		sc:       sc,
		trees:    trees,
		procs:    procs,
		st:       st,
		rootDir:  root,
		t0:       t0,
		jobState: map[string]string{"c1": JobNone, "c2": JobNone},
		creates:  map[string]int{"c1": 0, "c2": 0},
		pushed:   map[string]bool{"c1": false, "c2": false},
		bounced:  map[string]bool{"c1": false, "c2": false},
		alive:    map[string]int{"c1": 0, "c2": 0},
		applied:  map[int]runnerAppliedOp_internal{},
		pass:     "idle",
		stopped:  map[string]bool{"c1": false, "c2": false},
		gone:     map[string]*JobRecord{},
		takes:    map[string]int{"c1": 0, "c2": 0},
		runner:   runnerForWalk_internal(t, root, git, wall, procs, sc, trees),
		wall:     wall,
		git:      git,
		finalAt:  map[string]int{},
		holder:   map[string]bool{"c1": false, "c2": false},
		sealedAt: map[string]int{"c1": 0, "c2": 0},
		dropped:  map[string]bool{},
		known:    map[string]string{},
		from:     map[string]string{},
		took:     map[string]bool{},
		prior:    map[string]string{"c1": "none", "c2": "none"},
		atPrior:  map[string]bool{}, nothingNew: map[string]bool{}, stale: map[string]bool{}, notRun: map[string]bool{},
	}
}

func runnerForWalk_internal(t *testing.T, root string, git *fakeGit, wall ReserveWall, procs *fakeProcTable, sc *StoreSprintClient, trees *walkJobTrees_internal) *Runner {
	t.Helper()
	r, err := NewRunner(Runner{Host: "vision", RootDir: root, Git: git, Wall: wall, Procs: procs, Sprint: sc, KillJob: trees.kill_internal,
		BusHook: func(context.Context, string) (WakeHook, error) { return newFakeWakeHook(), nil },
		Now:     func() time.Time { return time.Unix(1000, 0) }, Sleep: func(time.Duration) {}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// walkJobTrees_internal is the walk's processes a job left running (a
// Spawn step starts one), by job directory; kill_internal, the worker's
// KillJob, is the only thing that ends them.
type walkJobTrees_internal struct {
	mu      sync.Mutex
	running map[string]bool
}

func (w *walkJobTrees_internal) kill_internal(jobDir string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.running[jobDir] {
		return 0, nil
	}
	delete(w.running, jobDir)
	return 1, nil
}

func (w *walkJobTrees_internal) has_internal(jobDir string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running[jobDir]
}

// harnessEnds_internal is the end of c's harness command as the worker's
// wall runs it (OSReserveWall.RunHarness on a fake exec, its KillJob the
// walk's): what the job left running ends there or not at all.
func (h *runnerWalkHarness_internal) harnessEnds_internal(t *testing.T, c string) {
	t.Helper()
	dir := h.jobDirPath_internal(c)
	w := &OSReserveWall{Exec: cr2OKExec_internal(), Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}, KillJob: h.trees.kill_internal}
	if _, err := w.RunHarness(context.Background(), Job{Consumer: c, JobDir: dir, WorktreeDir: filepath.Join(dir, "repo")}, []string{"harness"}, nil, time.Minute); err != nil {
		t.Fatalf("the harness of %s ends: %v", c, err)
	}
}

func runnerResID_internal(c string) int {
	if c == "c1" {
		return 1
	}
	return 2
}

func runnerPID_internal(c string) int {
	if c == "c1" {
		return 101
	}
	return 102
}

func (h *runnerWalkHarness_internal) jobDirPath_internal(c string) string {
	return filepath.Join(h.rootDir, "jobs", c)
}

func runnerBranchName_internal(c string) string { return "sprint/s1/" + c }

// projectBranch_internal reads branch[c] off the fake origin: the tip's
// writer by its sha, and the pushes of c's branch since c went final.
func (h *runnerWalkHarness_internal) projectBranch_internal(c string) runnerBranch_internal {
	b := runnerBranch_internal{holderWrote: h.holder[c], known: runnerWriter_internal(h.known[c]), from: "unset"}
	h.git.mu.Lock()
	b.tip = runnerWriter_internal(h.git.originHeads[runnerBranchName_internal(c)])
	h.git.mu.Unlock()
	if h.took[c] {
		b.from = runnerWriter_internal(h.from[c])
	}
	if at, final := h.finalAt[c]; final {
		for _, p := range h.git.pushes()[at:] {
			if p.branch == runnerBranchName_internal(c) {
				b.finalPushes++
			}
		}
	}
	return b
}

// runnerWriter_internal names a head of the walk's branch by who wrote it:
// none (no branch, or the base: nothing past it), the next holder, or the
// job.
func runnerWriter_internal(sha string) string {
	switch sha {
	case "", testBaseSHA, testPriorSHA: // the prior head is where the job started: nothing past it is the job's
		return "none"
	case testHolderSHA:
		return "holder"
	}
	return "job"
}

// refinementRunnerState_internal projects the real store.Fake + on-disk JobRecord state
// onto Runner.tla variables <<storeState, jobState, slotsInUse, width, jobDir, harnessAlive, appliedOps, env>>.
func refinementRunnerState_internal(t *testing.T, h *runnerWalkHarness_internal, action, arg string) runnerTraceStep_internal {
	t.Helper()
	snap, err := h.st.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stMap := make(map[string]string, 2)
	jsMap := make(map[string]string, 2)
	jdMap := make(map[string]runnerJobDirState_internal, 2)
	alMap := make(map[string]int, 2)
	brMap := make(map[string]runnerBranch_internal, 2)
	for _, c := range []string{"c1", "c2"} {
		brMap[c] = h.projectBranch_internal(c)
		stMap[c] = snap.Cards[c].State
		jsMap[c] = h.jobState[c]
		alMap[c] = h.alive[c]
		jdMap[c] = h.projectJobDir_internal(t, c)
	}
	var ops []runnerAppliedOp_internal
	for _, id := range []int{1, 2} {
		if op, ok := h.applied[id]; ok {
			ops = append(ops, op)
		}
	}
	return runnerTraceStep_internal{
		action:       action,
		arg:          arg,
		storeState:   stMap,
		jobState:     jsMap,
		slotsInUse:   h.slotsInUse,
		width:        2,
		jobDir:       jdMap,
		harnessAlive: alMap,
		appliedOps:   ops,
		env:          h.env,
		pass:         h.pass,
		branch:       brMap,
	}
}

func (h *runnerWalkHarness_internal) projectJobDir_internal(t *testing.T, c string) runnerJobDirState_internal {
	t.Helper()
	dir := h.jobDirPath_internal(c)
	_, statErr := os.Stat(filepath.Join(dir, "job.json"))
	exists := statErr == nil
	var rec JobRecord
	if exists {
		var rErr error
		rec, rErr = ReadJobRecord(dir)
		if rErr != nil {
			t.Fatalf("ReadJobRecord %s: %v", c, rErr)
		}
	} else if h.creates[c] > 0 {
		rec = h.shadowRec_internal(c)
	}
	out := rec.Outcome.Result
	if out == "" {
		out = "none"
	}
	resID := 0
	if rec.ResultID != "" {
		resID = runnerResID_internal(c)
	}
	return runnerJobDirState_internal{
		exists:  exists,
		creates: h.creates[c],
		pid:     rec.PID,
		resID:   resID,
		pushed:  h.pushed[c],
		outcome: out,
		bounced: h.bounced[c],
		stopped: h.stopped[c],
		sealed:  h.seals_internal(c) > h.sealedAt[c],

		keepsPrior: !h.dropped[c],
		prior:      h.prior[c], atPrior: h.atPrior[c], nothingNew: h.nothingNew[c],
		tree:   h.trees.has_internal(dir),
		stale:  h.stale[c],
		notRun: h.notRun[c],
	}
}

func (h *runnerWalkHarness_internal) shadowRec_internal(c string) JobRecord {
	if rec := h.gone[c]; rec != nil {
		return *rec
	}
	var resID string
	if h.pushed[c] {
		resID = resultID_internal(1, c, 1)
	}
	out := "ok"
	if h.bounced[c] {
		out = "fail"
	} else if op, ok := h.applied[runnerResID_internal(c)]; ok {
		out = op.res
	}
	return JobRecord{Consumer: c, ResultID: resID, Outcome: Outcome{Result: out}}
}

func (h *runnerWalkHarness_internal) applyStep_internal(t *testing.T, act, c string) {
	t.Helper()
	h.stepN++
	ctx := context.Background()
	dir := h.jobDirPath_internal(c)
	switch act {
	case "Take":
		h.takes[c]++
		rec, err := h.st.Apply(ctx, store.Op{
			ID:     store.ConsumerOpID("take", 1, c, h.takes[c]),
			Epoch:  1,
			Actor:  "vision.ds",
			Kind:   "take",
			At:     h.t0.Add(time.Duration(h.stepN) * time.Second),
			Writes: []store.Write{store.SetCursor{Name: steps.AckCursor(1, c), Seq: 1}}, // the acknowledgement
		})
		if err != nil || !rec.Accepted {
			t.Fatalf("Take %s: err=%v rec=%+v", c, err, rec)
		}
		h.jobState[c] = JobTaken
	case "Stage":
		if _, err := os.Stat(dir); err == nil {
			t.Fatalf("job dir %s already exists", dir)
		}
		h.creates[c]++
		h.jobState[c] = JobStaged
		rec := JobRecord{Epoch: 1, Consumer: c, Kind: "work", Row: "vision.ds", Branch: runnerBranchName_internal(c), BaseSHA: testBaseSHA,
			Gen: 1, State: JobStaged, PriorFinished: h.prior[c] == "finished", DoneWhen: []string{"go test ./..."}}
		if h.prior[c] != "none" { // an earlier attempt pushed the prior head
			rec.PriorHead, rec.StartTip = testPriorSHA, testPriorSHA
			h.git.mu.Lock()
			h.git.originHeads[rec.Branch] = testPriorSHA
			h.git.mu.Unlock()
		}
		writeStagedRecord_internal(t, dir, rec)
		// The worker's own stage step, on the walk's git whose stream (main)
		// moved on to testRebSHA: stale is read from the record it left, a
		// prior head it staged with no merge of the stream's tip.
		job := Job{Consumer: c, Kind: "work", Row: rec.Row, Base: "main", Branch: rec.Branch, BaseSHA: rec.BaseSHA, PriorHead: rec.PriorHead,
			JobDir: dir, WorktreeDir: filepath.Join(dir, "repo"), CommitName: testCommitName, CommitEmail: testCommitEmail}
		if err := h.runner.stageStep_internal(ctx, &job, &rec); err != nil {
			t.Fatalf("Stage %s: %v", c, err)
		}
		h.stale[c] = rec.PriorHead != "" && rec.PreMerge == nil
	case "Run":
		rec, err := ReadJobRecord(dir)
		if err != nil {
			t.Fatal(err)
		}
		rec.PID = runnerPID_internal(c)
		rec.State = JobRunning
		if err := WriteJobRecord(dir, rec); err != nil {
			t.Fatal(err)
		}
		h.git.mu.Lock()
		h.git.headByWT[filepath.Join(dir, "repo")] = testWorkSHA // the harness's commit: a regressed retire would push it
		h.git.mu.Unlock()
		h.slotsInUse++
		h.alive[c] = 1
		h.setLive_internal(rec, true)
		h.stopped[c], h.sealedAt[c] = false, h.seals_internal(c)
		h.jobState[c] = JobRunning
	case "Spawn": // the harness starts a process that leaves its group
		h.trees.mu.Lock()
		h.trees.running[dir] = true
		h.trees.mu.Unlock()
	case "Harvest", "Die":
		h.finishRun_internal(t, c, act, dir)
	case "Rebase", "Conflict", "Push", "Report", "Clean":
		h.advancePostRun_internal(t, c, act, dir)
	default:
		h.processStep_internal(t, act, c)
	}
}

// processStep_internal is a step of the worker process, not of one job: a
// crash, the stop, a pass, a restart, a release.
func (h *runnerWalkHarness_internal) processStep_internal(t *testing.T, act, c string) {
	t.Helper()
	switch act {
	case "Crash":
		h.env.crashes++
		h.env.crashed = true
		h.pass = "idle"
	case "Stop":
		h.stop_internal(t)
	case "PassStart":
		h.pass = "planning"
	case "PassEnd":
		h.pass = "idle"
	case "Withdraw", "Retire", "HolderTake", "HolderPush":
		h.branchStep_internal(t, act, c)
	}
}

// setLive_internal marks rec's harness alive (or gone) in the runner's
// process table, by the pid and nonce its record carries.
func (h *runnerWalkHarness_internal) setLive_internal(rec JobRecord, alive bool) {
	h.procs.mu.Lock()
	defer h.procs.mu.Unlock()
	if alive {
		h.procs.alive[fmt.Sprintf("%d:%s", rec.PID, rec.Nonce)] = true
	} else {
		delete(h.procs.alive, fmt.Sprintf("%d:%s", rec.PID, rec.Nonce))
	}
}

// start_internal is the next start, through the worker's own
// busHook_internal: each harness the dead worker left is killed from its
// job record, then the unhook (the store's client, which returns the hand
// as the unhook verb's handBack does), refused `refusals` times first.
// Its records, each taken as it happens: KillLeftover per harness killed
// (at the first unhook), UnhookRefused per refusal, then Restart (the hand
// given up) or, every try refused, Exit.
func (h *runnerWalkHarness_internal) start_internal(t *testing.T, refusals int) []runnerTraceStep_internal {
	t.Helper()
	ctx := context.Background()
	snap, err := h.st.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.procs.mu.Lock()
	killedBefore := len(h.procs.killed)
	h.procs.mu.Unlock()
	var out []runnerTraceStep_internal
	calls := 0
	h.sc.UnhookRefusals = refusals
	h.sc.OnUnhook = func() {
		calls++
		if calls == 1 {
			h.procs.mu.Lock()
			killed := slices.Clone(h.procs.killed[killedBefore:])
			h.procs.mu.Unlock()
			for _, c := range []string{"c1", "c2"} {
				if h.alive[c] == 1 && slices.Contains(killed, runnerPID_internal(c)) {
					h.alive[c], h.slotsInUse = 0, h.slotsInUse-1
					out = append(out, refinementRunnerState_internal(t, h, "KillLeftover", c))
				}
			}
			return
		}
		h.env.tries, h.env.refusals = h.env.tries+1, h.env.refusals+1 // the call before was refused
		out = append(out, refinementRunnerState_internal(t, h, "UnhookRefused", "none"))
	}
	hook, err := h.runner.busHook_internal(ctx, "vision.ds")
	h.sc.OnUnhook = nil
	if err != nil {
		if !errors.Is(err, ErrRefused) || calls != StartUnhookTries {
			t.Fatalf("the start: %v after %d unhooks", err, calls)
		}
		h.env.tries, h.env.refusals = h.env.tries+1, h.env.refusals+1
		out = append(out, refinementRunnerState_internal(t, h, "UnhookRefused", "none"))
		h.env.tries = 0 // the worker ends; its service starts it again
		return append(out, refinementRunnerState_internal(t, h, "Exit", "none"))
	}
	hook.Stop()
	if err := h.sc.Hook(ctx, "vision.ds"); err != nil { // the start's sprint hook (sprintHook_internal), after the probe
		t.Fatal(err)
	}
	for i, c := range []string{"c1", "c2"} {
		if s := snap.Cards[c].State; s == card.Ready || s == card.Working {
			h.env.returned[i] = true
			h.finalAt[c] = len(h.git.pushes())
		}
	}
	h.env.crashed, h.env.storeDown, h.env.restarted, h.env.tries = false, false, true, 0
	return append(out, refinementRunnerState_internal(t, h, "Restart", "none"))
}

// stop_internal is the worker's stop: each running job's record is kept by
// the worker's own stopped_internal (no pid, no outcome), its harness gone
// and its slot freed; the walk's job is at staged, unreported, until the
// restart gives its card back.
func (h *runnerWalkHarness_internal) stop_internal(t *testing.T) {
	t.Helper()
	for _, c := range []string{"c1", "c2"} {
		if h.jobState[c] != JobRunning {
			continue
		}
		dir := h.jobDirPath_internal(c)
		rec, err := ReadJobRecord(dir)
		if err != nil {
			t.Fatal(err)
		}
		h.setLive_internal(rec, false) // the stop kills the harness
		h.harnessEnds_internal(t, c)   // its wall command returns on the stop
		if err := h.runner.stopped_internal(&prepared_internal{job: Job{JobDir: dir, Row: "vision.ds", Consumer: c}, rec: rec}); err != nil {
			t.Fatal(err)
		}
		h.alive[c], h.stopped[c], h.jobState[c] = 0, true, JobStaged
	}
	h.slotsInUse = 0
	h.env.crashes++
	h.env.crashed = true
	h.pass = "idle"
}

// branchStep_internal is defect 78's three steps: the sprint withdraws c
// (and re-deals its card to another row); the next pass retires c's job
// through the worker's own finalJob_internal, which must push nothing and,
// for a job a restart gave back, kills the harness it left running; the
// new holder, on another row, pushes c's branch.
func (h *runnerWalkHarness_internal) branchStep_internal(t *testing.T, act, c string) {
	t.Helper()
	dir := h.jobDirPath_internal(c)
	switch act {
	case "Withdraw":
		rec, err := h.st.Apply(context.Background(), store.Op{
			ID: fmt.Sprintf("withdraw-%s", c), Epoch: 1, Actor: "sprint", Kind: "withdraw",
			At: h.t0.Add(time.Duration(h.stepN) * time.Second), Writes: []store.Write{store.SetCardState{Card: c, State: "fail"}},
		})
		if err != nil || !rec.Accepted {
			t.Fatalf("Withdraw %s: err=%v rec=%+v", c, err, rec)
		}
		h.finalAt[c] = len(h.git.pushes())
	case "Retire":
		if kept, err := ReadJobRecord(dir); err == nil {
			h.runner.finalJob_internal(ConsumerSummary{ID: c, State: card.Fail, Gen: 2}, kept)
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("Retire %s: the job directory is still there: %v", c, err)
			}
			h.gone[c] = &kept
			h.procs.mu.Lock()
			killed := slices.Contains(h.procs.killed, kept.PID)
			h.procs.mu.Unlock()
			if h.alive[c] == 1 && killed { // the harness the old session left, killed by finalJob_internal
				h.alive[c] = 0
				h.slotsInUse--
			}
		}
		h.jobState[c] = JobCleaned
	case "HolderTake": // the next holder's take: its prior head is StartHead's, as take hands it over
		h.git.mu.Lock()
		tip := h.git.originHeads[runnerBranchName_internal(c)]
		h.git.mu.Unlock()
		h.from[c], h.took[c] = StartHead(testBaseSHA, h.known[c], tip), true
	case "HolderPush":
		h.git.mu.Lock()
		h.git.originHeads[runnerBranchName_internal(c)] = testHolderSHA
		h.git.mu.Unlock()
		h.holder[c] = true
	}
}

// seal_internal is the worker's own seal and collect of c's tree
// (sealAndCollect_internal); jobDir.sealed is read back from the seal
// steps the wall saw (seals_internal), never set by the walk.
func (h *runnerWalkHarness_internal) seal_internal(t *testing.T, c string, rec JobRecord) {
	t.Helper()
	dir := h.jobDirPath_internal(c)
	if _, err := h.runner.sealAndCollect_internal(context.Background(), Job{Consumer: c, Row: rec.Row, JobDir: dir, WorktreeDir: filepath.Join(dir, "repo")}, rec); err != nil {
		t.Fatalf("seal %s: %v", c, err)
	}
}

// seals_internal is how many seal steps the walk's wall ran on c's tree.
func (h *runnerWalkHarness_internal) seals_internal(c string) int {
	n, out := 0, filepath.Join(h.jobDirPath_internal(c), SealBundle)
	for _, argv := range *h.wall.steps {
		if slices.Contains(argv, out) {
			n++
		}
	}
	return n
}

func (h *runnerWalkHarness_internal) finishRun_internal(t *testing.T, c, act, dir string) {
	t.Helper()
	rec, err := ReadJobRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.setLive_internal(rec, false) // the harness ended
	h.harnessEnds_internal(t, c)
	rec.PID = 0
	rec.State = JobHarvested
	if act == "Die" {
		rec.Outcome = Outcome{Result: "fault"}
		h.bounced[c] = false
	} else {
		rec.Outcome = Outcome{Result: "ok"}
		// The harness said ok and committed nothing over the prior head
		// (harvestWorkHead_internal's case): nothing is pushed.
		if h.atPrior[c] = h.prior[c] != "none" && (h.atPriorAlways || h.rng != nil && h.rng.Intn(2) == 0); h.atPrior[c] {
			rec.Outcome.Head, rec.PushedHead = rec.PriorHead, rec.PriorHead
		}
	}
	if err := WriteJobRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	h.alive[c] = 0
	h.slotsInUse--
	h.seal_internal(t, c, rec)             // the seal step, after the harness
	if act == "Harvest" && !h.atPrior[c] { // harvestWorkHead_internal pushes the sealed head, by lease
		if err := h.runner.pushBranch_internal(context.Background(), &rec, testWorkSHA); err != nil {
			t.Fatalf("Harvest %s: the push by lease: %v", c, err)
		}
		if err := WriteJobRecord(dir, rec); err != nil {
			t.Fatal(err)
		}
	}
	h.jobState[c] = JobHarvested
}

func (h *runnerWalkHarness_internal) advancePostRun_internal(t *testing.T, c, act, dir string) {
	t.Helper()
	ctx := context.Background()
	switch act {
	case "Rebase":
		h.dropped[c] = !streamStepMerges_internal(t)
		rec, _ := ReadJobRecord(dir)
		rec.State = JobRebased
		_ = WriteJobRecord(dir, rec)
		h.jobState[c] = JobRebased
	case "Conflict":
		rec, _ := ReadJobRecord(dir)
		rec.State = JobRebased
		rec.Outcome = Outcome{Result: "fail"}
		_ = WriteJobRecord(dir, rec)
		h.bounced[c] = true
		h.jobState[c] = JobRebased
	case "Push":
		rec, _ := ReadJobRecord(dir)
		if !h.atPrior[c] { // at the prior head there is nothing of this job's to push
			if err := h.runner.pushBranch_internal(ctx, &rec, testWorkSHA); err != nil {
				t.Fatalf("Push %s: %v", c, err)
			}
		}
		h.pushed[c] = true
		if rec.ResultID == "" {
			rec.ResultID = resultID_internal(1, c, 1)
		}
		rec.State = JobReporting
		_ = WriteJobRecord(dir, rec)
		h.jobState[c] = rec.State
	case "Report":
		rec, _ := ReadJobRecord(dir)
		id := runnerResID_internal(c)
		if _, exists := h.applied[id]; !exists {
			h.applied[id] = runnerAppliedOp_internal{id: id, c: c, res: rec.Outcome.Result}
		}
		_, _ = h.st.Apply(ctx, store.Op{
			ID:     rec.ResultID,
			Epoch:  1,
			Actor:  "vision.ds",
			Kind:   "report",
			At:     h.t0.Add(time.Duration(h.stepN) * time.Second),
			Writes: []store.Write{store.SetCardState{Card: c, State: "done"}},
		})
		rec.State = JobRecorded
		_ = WriteJobRecord(dir, rec)
		h.jobState[c] = JobRecorded
	case "Clean":
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		h.jobState[c] = JobCleaned
	}
}

// atPriorStep_internal is the step after a harvest at the prior head, taken
// by the worker's own rebaseAndTestStep_internal (red: its done-when is
// red); the model's action is read off the outcome the code left, so TLC
// checks the code's choice against Runner.tla's guards: Rebase (verified
// there), NothingNew (a finished head) or Conflict (red there).
func (h *runnerWalkHarness_internal) atPriorStep_internal(t *testing.T, c string, red bool) string {
	t.Helper()
	h.stepN++
	dir := h.jobDirPath_internal(c)
	rec, err := ReadJobRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.wall.mu.Lock()
	h.wall.testFn = func(Job, string) (WallRunResult, error) {
		if red {
			return WallRunResult{ExitCode: 1, Output: []byte("--- FAIL: TestX")}, nil
		}
		return WallRunResult{}, nil
	}
	h.wall.mu.Unlock()
	if err := h.runner.rebaseAndTestStep_internal(context.Background(), dir, &rec); err != nil {
		t.Fatalf("the step at the prior head of %s: %v", c, err)
	}
	act := "Rebase"
	switch {
	case rec.Outcome.Result == "ok" && rec.Outcome.Head == rec.PriorHead:
	case rec.Outcome.Result == "fail" && rec.Outcome == nothingNew_internal():
		act, h.bounced[c], h.nothingNew[c] = "NothingNew", true, true
	case rec.Outcome.Result == "fail":
		act, h.bounced[c] = "Conflict", true
	default:
		t.Fatalf("the step at the prior head of %s left %+v: no action of Runner.tla", c, rec.Outcome)
	}
	rec.State = JobRebased // as the walk's own Rebase and Conflict leave it
	if err := WriteJobRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	h.jobState[c] = JobRebased
	return act
}

// gateNotRunStep_internal is the step after an ok harvest whose done-when
// cannot run on this bench (Runner.tla GateNotRun), taken by the worker's
// own rebaseAndTestStep_internal. cause "network": the wall's run of the
// gate says no host name resolved (missingRoute_internal's network);
// "checkout": the job's tree could not be put at the head for it
// (applyRebased_internal's reset, at a prior head). The action is named by
// that cause; the outcome, and the bounce a fail spends, are the code's,
// so TLC refuses a code that fails the card for a gate that did not run.
func (h *runnerWalkHarness_internal) gateNotRunStep_internal(t *testing.T, c, cause string) string {
	t.Helper()
	h.stepN++
	dir := h.jobDirPath_internal(c)
	rec, err := ReadJobRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.wall.mu.Lock()
	switch cause {
	case "network":
		h.wall.testFn = func(Job, string) (WallRunResult, error) {
			return WallRunResult{ExitCode: 128, Output: []byte("fatal: unable to access 'https://forge.invalid/r.git/': Could not resolve host: forge.invalid")}, nil
		}
	case "checkout":
		if rec.Outcome.Head != rec.PriorHead {
			t.Fatalf("a failed checkout is walked at the prior head, where the step resets the tree: %s is at %q", c, rec.Outcome.Head)
		}
		h.wall.failStep = "reset"
	default:
		t.Fatalf("no cause %q", cause)
	}
	h.wall.mu.Unlock()
	err = h.runner.rebaseAndTestStep_internal(context.Background(), dir, &rec)
	h.wall.mu.Lock()
	h.wall.failStep = ""
	h.wall.mu.Unlock()
	if err != nil {
		t.Fatalf("the stream-and-test step of %s: %v", c, err)
	}
	switch { // TLC refuses the trace too
	case rec.Outcome.Result != "fault":
		t.Errorf("a done-when that did not run (%s) left %+v, want a fault", cause, rec.Outcome)
	case cause == "network" && card.RouteName(rec.Outcome.Reason) != "network":
		t.Errorf("a done-when with no network for it left %+v, want the network's route fault", rec.Outcome)
	case cause == "checkout" && !strings.HasPrefix(rec.Outcome.Reason, "the rebased head could not be checked out"):
		t.Errorf("a failed checkout of the head left %+v, want the checkout's fault", rec.Outcome)
	}
	h.bounced[c], h.notRun[c] = rec.Outcome.Result == "fail", true
	rec.State = JobRebased
	if err := WriteJobRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	h.jobState[c] = JobRebased
	return "GateNotRun"
}

// walkPriorHead_internal is a scripted walk of one of the two prior-head
// paths, c1's. finished: an attempt finished at its prior head (the
// receipt says so), and nothing new over it is its fail. unfinished: an
// attempt pushed it and died, and c1 finishes ok there. c2 is a first
// attempt.
func walkPriorHead_internal(t *testing.T, prior string) []runnerTraceStep_internal {
	t.Helper()
	h := newRunnerWalkHarness_internal(t)
	h.prior["c1"], h.atPriorAlways = prior, true
	steps := []runnerTraceStep_internal{refinementRunnerState_internal(t, h, "Init", "none")}
	do := func(act, c string) {
		if act == "AtPrior" {
			act = h.atPriorStep_internal(t, c, false)
		} else {
			h.applyStep_internal(t, act, c)
		}
		steps = append(steps, refinementRunnerState_internal(t, h, act, c))
	}
	do("PassStart", "none")
	for _, act := range []string{"Take", "Stage", "Run", "Harvest", "AtPrior", "Push"} {
		do(act, "c1")
	}
	for _, act := range []string{"Report", "Clean"} {
		do(act, "c1")
	}
	for _, act := range []string{"Take", "Stage", "Run", "Harvest", "Rebase", "Push", "Report", "Clean"} { // c2, a first attempt
		do(act, "c2")
	}
	return append(steps, refinementRunnerState_internal(t, h, "Done", "none"))
}

// walkGateNotRun_internal is a scripted walk of a gate the step cannot
// run: c1, at an unfinished prior head, its done-when not run for cause
// (gateNotRunStep_internal), then pushed, reported and cleaned; c2 a first
// attempt. breaker is the walk to that step with the outcome the code
// before 2026-11-15 left there, a fail that bounces.
func walkGateNotRun_internal(t *testing.T, cause string) (steps, breaker []runnerTraceStep_internal) {
	t.Helper()
	h := newRunnerWalkHarness_internal(t)
	h.prior["c1"], h.atPriorAlways = "unfinished", true
	steps = []runnerTraceStep_internal{refinementRunnerState_internal(t, h, "Init", "none")}
	do := func(act, c string) {
		if act == "GateNotRun" {
			act = h.gateNotRunStep_internal(t, c, cause)
		} else {
			h.applyStep_internal(t, act, c)
		}
		steps = append(steps, refinementRunnerState_internal(t, h, act, c))
		if act == "GateNotRun" {
			breaker = slices.Clone(steps)
			last := breaker[len(breaker)-1]
			last.jobDir = maps.Clone(last.jobDir)
			d := last.jobDir[c]
			d.outcome, d.bounced = "fail", true
			last.jobDir[c] = d
			breaker[len(breaker)-1] = last
		}
	}
	do("PassStart", "none")
	for _, act := range []string{"Take", "Stage", "Run", "Harvest", "GateNotRun", "Push", "Report", "Clean"} {
		do(act, "c1")
	}
	for _, act := range []string{"Take", "Stage", "Run", "Harvest", "Rebase", "Push", "Report", "Clean"} {
		do(act, "c2")
	}
	return append(steps, refinementRunnerState_internal(t, h, "Done", "none")), breaker
}

// writeRunnerTrace_internal writes steps into dir for make-traces.sh;
// forbiddenAt > 0: a breaker, which TLC must refuse at that record.
func writeRunnerTrace_internal(t *testing.T, dir string, steps []runnerTraceStep_internal, forbiddenAt int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if forbiddenAt > 0 {
		cfg, err := os.ReadFile(filepath.Join("..", "..", "..", "tla", "RunnerTrace.cfg"))
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(string(cfg), "\\* expect: matched", fmt.Sprintf("\\* expect: forbidden at %d", forbiddenAt), 1)
		if err := os.WriteFile(filepath.Join(dir, "RunnerTrace.cfg"), []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "RunnerTraceLog.tla"), []byte(formatRunnerTraceTLA_internal(steps)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func walkRunnerTrace_internal(t *testing.T, seed int64) []runnerTraceStep_internal {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	h := newRunnerWalkHarness_internal(t)
	h.rng = rng
	// The deal (Runner.tla Deals): c1 carries one, c2 is a first attempt.
	h.prior["c1"] = []string{"none", "unfinished", "finished"}[rng.Intn(3)]
	steps := []runnerTraceStep_internal{refinementRunnerState_internal(t, h, "Init", "none")}
	for i := 0; i < 160; i++ {
		st := steps[len(steps)-1]
		if st.jobState["c1"] == JobCleaned && st.jobState["c2"] == JobCleaned {
			steps = append(steps, refinementRunnerState_internal(t, h, "Done", "none"))
			break
		}
		if st.env.crashed { // the next start: its unhook refused 0 to 3 times, within Runner.tla's MaxRefusals
			refusals := min([]int{0, 0, 1, 2, StartUnhookTries}[rng.Intn(5)], StartUnhookTries+1-st.env.refusals)
			steps = append(steps, h.start_internal(t, refusals)...)
			continue
		}
		act, arg := pickRunnerMove_internal(t, rng, h, st)
		steps = append(steps, refinementRunnerState_internal(t, h, act, arg))
	}
	return steps
}

type runnerMove_internal struct{ act, arg string }

func pickRunnerMove_internal(t *testing.T, rng *rand.Rand, h *runnerWalkHarness_internal, st runnerTraceStep_internal) (string, string) {
	t.Helper()
	moves := []runnerMove_internal{{"PassEnd", "none"}}
	if st.pass == "idle" {
		moves = []runnerMove_internal{{"PassStart", "none"}}
	}
	for _, c := range []string{"c1", "c2"} {
		moves = append(moves, consumerMoves_internal(st, c)...)
	}
	if st.env.crashes < 1 {
		moves = append(moves, runnerMove_internal{"Crash", "none"}, runnerMove_internal{"Stop", "none"})
	}
	m := moves[rng.Intn(len(moves))]
	// A restart ends the walk's jobs, so it comes late, and less late while a
	// harness runs: a crash there leaves the harness the next start kills.
	if odds := 16 - 12*st.slotsInUse; (m.act == "Crash" || m.act == "Stop") && rng.Intn(odds) != 0 {
		m = moves[rng.Intn(len(moves)-2)]
	}
	if m.act == "Withdraw" && rng.Intn(2) != 0 { // a withdraw is rarer than a job's own step
		m = moves[0]
	}
	if m.act == "AtPrior" { // the code picks the model's action
		return h.atPriorStep_internal(t, m.arg, rng.Intn(4) == 0), m.arg
	}
	if m.act == "GateNotRun" { // the code's outcome
		return h.gateNotRunStep_internal(t, m.arg, "network"), m.arg
	}
	h.applyStep_internal(t, m.act, m.arg)
	return m.act, m.arg
}

// consumerMoves_internal are c's enabled job moves in st: a take (the
// acknowledgement of a card dealt working) only in a pass; a job's own
// moves only while its consumer is not final (a staged job that finds every
// slot held waits for one); the withdraw, the retire (of a withdrawn job,
// or of one a restart gave back) and the holder's push of defect 78
// (branchMoves_internal).
func consumerMoves_internal(st runnerTraceStep_internal, c string) []runnerMove_internal {
	moves := branchMoves_internal(st, c)
	if st.storeState[c] == "fail" {
		return moves // a withdrawn or returned job's only move is Retire
	}
	switch st.jobState[c] {
	case JobNone:
		if st.storeState[c] == "working" && st.pass == "planning" {
			moves = append(moves, runnerMove_internal{"Take", c})
		}
	case JobTaken:
		moves = append(moves, runnerMove_internal{"Stage", c})
	case JobStaged:
		if st.slotsInUse < 1 && st.harnessAlive[c] == 0 {
			moves = append(moves, runnerMove_internal{"Run", c})
		}
	case JobRunning:
		moves = append(moves, runnerMove_internal{"Harvest", c}, runnerMove_internal{"Die", c})
		if !st.jobDir[c].tree && !st.env.crashed {
			moves = append(moves, runnerMove_internal{"Spawn", c})
		}
	case JobHarvested:
		if st.jobDir[c].outcome == "ok" && st.jobDir[c].atPrior {
			moves = append(moves, runnerMove_internal{"AtPrior", c}) // rebaseAndTestStep_internal decides: Rebase, NothingNew or Conflict
		} else if st.jobDir[c].outcome == "ok" {
			moves = append(moves, runnerMove_internal{"Rebase", c}, runnerMove_internal{"Conflict", c})
		} else {
			moves = append(moves, runnerMove_internal{"Push", c})
		}
		if st.jobDir[c].outcome == "ok" && !(st.jobDir[c].atPrior && st.jobDir[c].prior == "finished") {
			moves = append(moves, runnerMove_internal{"GateNotRun", c}) // a done-when this bench cannot run
		}
	case JobRebased:
		moves = append(moves, runnerMove_internal{"Push", c})
	case JobReporting:
		moves = append(moves, runnerMove_internal{"Report", c})
	case JobRecorded:
		moves = append(moves, runnerMove_internal{"Clean", c})
	}
	return moves
}

// runnerRetireStates_internal is Runner.tla's RetireStates: a job with no
// harness and no report owed.
var runnerRetireStates_internal = map[string]bool{JobNone: true, JobTaken: true, JobStaged: true, JobHarvested: true, JobRebased: true}

// branchMoves_internal: Withdraw of a working consumer with no harness and
// no report owed; Retire of a final one's job in a pass, wherever it stood;
// HolderPush once its card is re-dealt.
func branchMoves_internal(st runnerTraceStep_internal, c string) []runnerMove_internal {
	var moves []runnerMove_internal
	switch {
	case st.env.crashed:
	case st.storeState[c] == "fail":
		if st.pass == "planning" && st.jobState[c] != JobCleaned {
			moves = append(moves, runnerMove_internal{"Retire", c})
		}
	case st.harnessAlive[c] != 0 || !runnerRetireStates_internal[st.jobState[c]]:
	case st.storeState[c] == "working" && !st.env.storeDown && st.jobState[c] != JobNone && st.jobState[c] != JobTaken:
		// The walk withdraws a job with a directory (staged, harvested,
		// rebased); the model allows the rest too.
		moves = append(moves, runnerMove_internal{"Withdraw", c})
	}
	switch {
	case st.storeState[c] != "fail" || st.branch[c].holderWrote:
	case st.branch[c].from == "unset":
		moves = append(moves, runnerMove_internal{"HolderTake", c})
	default:
		moves = append(moves, runnerMove_internal{"HolderPush", c})
	}
	return moves
}

func formatRunnerTraceTLA_internal(steps []runnerTraceStep_internal) string {
	var b strings.Builder
	b.WriteString("--------------------------- MODULE RunnerTraceLog ---------------------------\n")
	b.WriteString("EXTENDS Naturals, Sequences\nTraceLog == <<\n")
	for i, s := range steps {
		comma := ","
		if i == len(steps)-1 {
			comma = ""
		}
		b.WriteString(fmt.Sprintf("  [i |-> %d, action |-> %q, arg |-> %q, storeState |-> [c1 |-> %q, c2 |-> %q], jobState |-> [c1 |-> %q, c2 |-> %q], slotsInUse |-> %d, width |-> %d, jobDir |-> [c1 |-> %s, c2 |-> %s], harnessAlive |-> [c1 |-> %d, c2 |-> %d], appliedOps |-> %s, env |-> %s, pass |-> %q, branch |-> [c1 |-> %s, c2 |-> %s]]%s\n",
			i+1, s.action, s.arg,
			s.storeState["c1"], s.storeState["c2"],
			s.jobState["c1"], s.jobState["c2"],
			s.slotsInUse, s.width,
			formatRunnerJobDirTLA_internal(s.jobDir["c1"]),
			formatRunnerJobDirTLA_internal(s.jobDir["c2"]),
			s.harnessAlive["c1"], s.harnessAlive["c2"],
			formatRunnerOpsTLA_internal(s.appliedOps),
			formatRunnerEnvTLA_internal(s.env),
			s.pass,
			formatRunnerBranchTLA_internal(s.branch["c1"]),
			formatRunnerBranchTLA_internal(s.branch["c2"]),
			comma))
	}
	b.WriteString(">>\n")
	b.WriteString("=============================================================================\n")
	return b.String()
}

func formatRunnerJobDirTLA_internal(d runnerJobDirState_internal) string {
	return fmt.Sprintf("[exists |-> %s, creates |-> %d, pid |-> %d, resId |-> %d, pushed |-> %s, outcome |-> %q, bounced |-> %s, stopped |-> %s, sealed |-> %s, keepsPrior |-> %s, prior |-> %q, atPrior |-> %s, nothingNew |-> %s, tree |-> %s, stale |-> %s, notRun |-> %s]",
		tlaBool_internal(d.exists), d.creates, d.pid, d.resID, tlaBool_internal(d.pushed), d.outcome, tlaBool_internal(d.bounced), tlaBool_internal(d.stopped), tlaBool_internal(d.sealed), tlaBool_internal(d.keepsPrior),
		d.prior, tlaBool_internal(d.atPrior), tlaBool_internal(d.nothingNew), tlaBool_internal(d.tree), tlaBool_internal(d.stale), tlaBool_internal(d.notRun))
}

func formatRunnerBranchTLA_internal(b runnerBranch_internal) string {
	return fmt.Sprintf("[tip |-> %q, holderWrote |-> %s, finalPushes |-> %d, known |-> %q, from |-> %q]", b.tip, tlaBool_internal(b.holderWrote), b.finalPushes, b.known, b.from)
}

func formatRunnerOpsTLA_internal(ops []runnerAppliedOp_internal) string {
	if len(ops) == 0 {
		return "{}"
	}
	parts := make([]string, len(ops))
	for i, op := range ops {
		parts[i] = fmt.Sprintf("[id |-> %d, c |-> %q, res |-> %q]", op.id, op.c, op.res)
	}
	slices.Sort(parts)
	return "{" + strings.Join(parts, ", ") + "}"
}

func formatRunnerEnvTLA_internal(e runnerEnvState_internal) string {
	var returned []string
	for i, c := range []string{"c1", "c2"} {
		if e.returned[i] {
			returned = append(returned, strconv.Quote(c))
		}
	}
	return fmt.Sprintf("[crashes |-> %d, storeDown |-> %s, crashed |-> %s, returned |-> {%s}, restarted |-> %s, tries |-> %d, refusals |-> %d]",
		e.crashes, tlaBool_internal(e.storeDown), tlaBool_internal(e.crashed), strings.Join(returned, ", "), tlaBool_internal(e.restarted), e.tries, e.refusals)
}

func tlaBool_internal(v bool) string {
	if v {
		return "TRUE"
	}
	return "FALSE"
}

func TestRunnerTraceRefinementWalk(t *testing.T) {
	t.Parallel()
	driveRunnerEntrypoints_internal(t)
	seen := map[string]int{}
	for seed := int64(1); seed <= 32; seed++ {
		steps := walkRunnerTrace_internal(t, seed)
		fresh := false // a walk of an action no earlier seed walked
		for _, s := range steps {
			fresh = fresh || seen[s.action] == 0
			seen[s.action]++
		}
		last := steps[len(steps)-1]
		if last.action != "Done" {
			t.Fatalf("seed %d: did not reach Done: %+v", seed, last)
		}
		tlaText := formatRunnerTraceTLA_internal(steps)
		// Per commit (-short) TLC checks the first 8 walks and each later one
		// that walks an action they did not; the nightly checks every walk.
		if traceDir := os.Getenv("NOVA_TRACE_DIR"); traceDir != "" && (!testing.Short() || seed <= 8 || fresh) {
			sub := filepath.Join(traceDir, fmt.Sprintf("runner-walk-%d", seed))
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sub, "RunnerTraceLog.tla"), []byte(tlaText), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		wantSeed := int64(1)
		if raw := os.Getenv("NOVA_TRACE_SEED"); raw != "" {
			if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
				wantSeed = parsed
			}
		}
		if seed == wantSeed {
			out := os.Getenv("NOVA_RUNNER_TRACE_OUT")
			if out == "" {
				out = os.Getenv("NOVA_TRACE_OUT")
			}
			if out != "" {
				if err := os.WriteFile(out, []byte(tlaText), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// A gate the bench cannot run, at an unfinished prior head, walked by
	// script; and its breaker, the same walk with the code that failed the
	// card for it (before 2026-11-15), which TLC must refuse at that step.
	// Two causes: no network for the done-when, and a checkout of the
	// head that did not go through.
	for _, cause := range []string{"network", "checkout"} {
		gate, breaker := walkGateNotRun_internal(t, cause)
		for _, s := range gate {
			seen[s.action]++
		}
		if traceDir := os.Getenv("NOVA_TRACE_DIR"); traceDir != "" {
			writeRunnerTrace_internal(t, filepath.Join(traceDir, "runner-walk-gate-not-run-"+cause), gate, 0)
			writeRunnerTrace_internal(t, filepath.Join(traceDir, "runner-breaker-gate-fails-"+cause), breaker, len(breaker))
		}
	}
	// The two prior-head paths, each walked once by script.
	for _, prior := range []string{"finished", "unfinished"} {
		scripted := walkPriorHead_internal(t, prior)
		for _, s := range scripted {
			seen[s.action]++
		}
		if traceDir := os.Getenv("NOVA_TRACE_DIR"); traceDir != "" {
			sub := filepath.Join(traceDir, "runner-walk-prior-"+prior)
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sub, "RunnerTraceLog.tla"), []byte(formatRunnerTraceTLA_internal(scripted)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The seeds, together, walk every path the model checks the code on,
	// defect 78's withdraw, retire and holder's push, and the restart's
	// return of the hand and its refused unhooks, among them (the kill of a
	// harness the old session left is TestRunnerTraceRefusesAResume's, walked every time).
	for _, a := range []string{"Rebase", "NothingNew", "Conflict", "GateNotRun", "Push", "Report", "Clean", "Stop", "Crash", "UnhookRefused", "Exit", "Restart", "Withdraw", "Retire", "HolderTake", "HolderPush"} {
		if seen[a] == 0 {
			t.Errorf("no seed walks %s: the trace binding does not cover it (walked: %v)", a, seen)
		}
	}
}

// TestRunnerTraceRefusesAResume holds the restart rule both ways. The walk
// takes c1, runs its harness and crashes; the next start kills the harness
// from its record, and its unhook is refused every time, so the worker
// ends; the start after it is refused once, then gives the whole hand back;
// the first pass retires both jobs. Recorded as the code does it, it is the
// fixture runner-restart, which TLC must accept. Two breakers, which TLC
// must refuse at their last record: runner-breaker-refused, the start that
// ignored a refused unhook and hooked in over the kept hand (the code
// before 2026-11-11), and runner-breaker, a restart that kept the hand to
// resume it (make-traces.sh check edge).
func TestRunnerTraceRefusesAResume(t *testing.T) {
	t.Parallel()
	h := newRunnerWalkHarness_internal(t)
	steps := []runnerTraceStep_internal{refinementRunnerState_internal(t, h, "Init", "none")}
	for _, m := range []runnerMove_internal{{"PassStart", "none"}, {"Take", "c1"}, {"Stage", "c1"}, {"Run", "c1"}, {"Crash", "none"}} {
		h.applyStep_internal(t, m.act, m.arg)
		steps = append(steps, refinementRunnerState_internal(t, h, m.act, m.arg))
	}
	actions := func(s []runnerTraceStep_internal) []string {
		var out []string
		for _, x := range s {
			out = append(out, x.action+":"+x.arg)
		}
		return out
	}
	ended := h.start_internal(t, StartUnhookTries)
	if want := []string{"KillLeftover:c1", "UnhookRefused:none", "UnhookRefused:none", "UnhookRefused:none", "Exit:none"}; !slices.Equal(actions(ended), want) {
		t.Fatalf("a start whose unhook is refused every time: %v, want %v", actions(ended), want)
	}
	ignored := append(slices.Clone(steps), ended[:2]...)
	hookedIn := ignored[len(ignored)-1]
	hookedIn.env.crashed, hookedIn.env.restarted = false, true // the refusal ignored: the hook goes in, the hand kept
	ignored[len(ignored)-1] = hookedIn
	steps = append(steps, ended...)
	started := h.start_internal(t, 1)
	if want := []string{"UnhookRefused:none", "Restart:none"}; !slices.Equal(actions(started), want) {
		t.Fatalf("a start refused once: %v, want %v", actions(started), want)
	}
	last := started[len(started)-1]
	if last.storeState["c1"] != "fail" || last.storeState["c2"] != "fail" || last.env.returned != [2]bool{true, true} || last.harnessAlive["c1"] != 0 || last.slotsInUse != 0 {
		t.Fatalf("the start must kill the old harness and give the whole hand back: %+v", last)
	}
	kept := append(slices.Clone(steps), started...)
	keptLast := last
	keptLast.storeState = map[string]string{"c1": "working", "c2": "working"}
	keptLast.env.returned = [2]bool{}
	kept[len(kept)-1] = keptLast
	steps = append(steps, started...)
	for _, m := range []runnerMove_internal{{"PassStart", "none"}, {"Retire", "c1"}, {"Retire", "c2"}} {
		h.applyStep_internal(t, m.act, m.arg)
		steps = append(steps, refinementRunnerState_internal(t, h, m.act, m.arg))
	}
	if end := steps[len(steps)-1]; end.jobState["c1"] != JobCleaned || end.jobState["c2"] != JobCleaned {
		t.Fatalf("the first pass after the restart must retire both jobs: %+v", end)
	}
	steps = append(steps, refinementRunnerState_internal(t, h, "Done", "none"))
	out := os.Getenv("NOVA_TRACE_DIR")
	if out == "" {
		return
	}
	cfg, err := os.ReadFile(filepath.Join("..", "..", "..", "tla", "RunnerTrace.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		dir   string
		steps []runnerTraceStep_internal
	}{{"runner-restart", steps}, {"runner-breaker-refused", ignored}, {"runner-breaker", kept}} {
		dir := filepath.Join(out, f.dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if f.dir != "runner-restart" {
			want := strings.Replace(string(cfg), "\\* expect: matched", fmt.Sprintf("\\* expect: forbidden at %d", len(f.steps)), 1)
			if err := os.WriteFile(filepath.Join(dir, "RunnerTrace.cfg"), []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "RunnerTraceLog.tla"), []byte(formatRunnerTraceTLA_internal(f.steps)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func driveRunnerEntrypoints_internal(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	clock := testClock_internal()
	st, row := seedFakeStore_internal(t, clock)
	git := newFakeGit_internal()
	sc := &StoreSprintClient{Store: st, Origin: git, Now: clock}
	wall := &fakeWall{
		runFn: func(_ int, j Job, _, _ []string) (WallRunResult, error) {
			git.mu.Lock()
			git.headByWT[j.WorktreeDir] = testWorkSHA
			git.mu.Unlock()
			_ = os.WriteFile(filepath.Join(j.JobDir, "result.json"), []byte(`{"result":"ok"}`), 0o600)
			return WallRunResult{ExitCode: 0, PID: 101, Nonce: "n101", Elapsed: time.Second}, nil
		},
	}
	r, err := NewRunner(Runner{
		Host: "vision", RootDir: t.TempDir(), Sprint: sc, Git: git, Wall: wall,
		Now: clock, Sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RecoverRow(ctx, row); err != nil {
		t.Fatal(err)
	}
	next, err := sc.Next(ctx, row)
	if err != nil || len(next.Working) == 0 {
		t.Fatalf("expected a consumer in hand, err=%v next=%+v", err, next)
	}
	if err := r.RunConsumer(ctx, next, next.Working[0]); err != nil {
		t.Fatal(err)
	}
	if err := r.StepRow(ctx, row); err != nil {
		t.Fatal(err)
	}
}

// streamStepMerges_internal runs the worker's stream step
// (OSGitOps.RebaseOntoStream) on a fake git and says whether it merges the
// stream in and never rebases: Runner.tla's keepsPrior after Rebase.
func streamStepMerges_internal(t *testing.T) bool {
	t.Helper()
	fx := edge.NewFakeExec()
	fx.On("git", func(edge.FakeCall) edge.FakeOutcome { return edge.FakeOutcome{} })
	g := &OSGitOps{WorkRoot: t.TempDir(), Exec: fx}
	if _, err := g.RebaseOntoStream(context.Background(), t.TempDir(), testCloneURL, "main"); err != nil {
		t.Fatalf("the stream step: %v", err)
	}
	merges := false
	for _, c := range fx.Calls() {
		switch c.Cmd.Argv[gitArg0_internal] {
		case "rebase":
			return false
		case "merge":
			merges = true
		}
	}
	return merges
}
