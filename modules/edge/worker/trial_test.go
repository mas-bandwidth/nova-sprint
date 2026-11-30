package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// Trial isolation (trial.go, trial_wall.go, trial_referee.go; Glenn,
// 2026-11-30: "I don't want to reward a cheater"). No real time, process,
// socket or network: the git and the walls are fakes, the trees are files.

// trialGit_internal is fakeGit with a trial's staging, collect and export:
// each export writes a REV file naming the rev into its directory.
type trialGit_internal struct {
	*fakeGit
	tmu     sync.Mutex
	exports []string // "<rev> <dir>"
}

func (g *trialGit_internal) StageSnapshot(_ context.Context, j Job, clone string) (Staged, error) {
	return Staged{Head: j.BaseSHA}, g.ExportTree(context.Background(), clone, j.BaseSHA, j.WorktreeDir)
}

func (g *trialGit_internal) CollectSnapshot(_ context.Context, c Collected) (string, []string, error) {
	return testCommitSHA, nil, nil
}

func (g *trialGit_internal) ExportTree(_ context.Context, _, rev, dir string) error {
	g.tmu.Lock()
	g.exports = append(g.exports, rev+" "+dir)
	g.tmu.Unlock()
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "REV"), []byte(rev), 0o644)
}

// refereeWall_internal is the stream gate wall with walled runs that play
// a referee driver and a candidate. The driver stages a ledger (two cases,
// each a request and its expected response) into its scratch, plans the
// cases' requests, and judges: every case's response must equal its
// expected one, and then, with judgeOK, it prints the pass line with the
// nonce (noNonce: it exits 0 without it). The candidate builds (buildExit)
// and answers each request with candidate[rev] (default: the expected
// response at the head, "nothing" at the base). Every call is recorded.
type refereeWall_internal struct {
	streamGateWall_internal
	rmu       sync.Mutex
	calls     []walledCall_internal
	buildExit int
	noNonce   bool
	judgeExit int
	empty     bool
	answer    func(rev, request string) string
	// buildSeconds is the plan's build bound (0: the default); judgeTimeout
	// times the judge out; bigOutput plans 130 cases and makes every launch
	// print its per-case bound of stdout and of stderr.
	buildSeconds int
	judgeTimeout bool
	bigOutput    bool
}

type walledCall_internal struct {
	j               Job
	argv            []string
	reads, env      []string
	phase, rev, tag string
}

func (w *refereeWall_internal) RunWalled(_ context.Context, j Job, argv []string, reads, env []string, _ time.Duration, maxOutput int) (WallRunResult, error) {
	w.rmu.Lock()
	defer w.rmu.Unlock()
	get := func(name string) string { v, _ := envValue_internal(env, name); return v }
	c := walledCall_internal{j: j, argv: argv, reads: reads, env: env, phase: get("NOVA_SPRINT_REFEREE_PHASE"), rev: get("NOVA_SPRINT_HEAD")}
	switch {
	case c.phase == "stage":
		c.tag = "stage"
		if err := os.MkdirAll(filepath.Join(get("NOVA_SPRINT_STAGED"), "ledger"), 0o700); err != nil {
			return WallRunResult{}, err
		}
		for _, k := range []string{"c1", "c2"} {
			if err := os.WriteFile(filepath.Join(get("NOVA_SPRINT_STAGED"), "ledger", k+".expected"), []byte("EXPECTED-"+k), 0o600); err != nil {
				return WallRunResult{}, err
			}
		}
	case c.phase == "plan":
		c.tag = "plan"
		plan := RefereePlan{}
		plan.Build.Argv, plan.Launch.Argv = []string{"go", "build", "-o", "cand", "./cmd/leg"}, []string{"sh", "-c", `exec ./cand < "$NOVA_SPRINT_REQUEST"`}
		plan.Build.TimeoutSeconds = w.buildSeconds
		keys := []string{"c1", "c2"}
		if w.bigOutput { // enough cases at the per-case bound to pass the total
			keys = nil
			for i := range 130 {
				keys = append(keys, "c"+strconv.Itoa(i+1))
			}
			plan.CaseTimeoutSeconds = 1
		}
		if !w.empty {
			for _, k := range keys {
				plan.Cases = append(plan.Cases, struct {
					ID      string `json:"id"`
					Request string `json:"request"`
				}{k, k + ".req"})
				if err := os.WriteFile(filepath.Join(get("NOVA_SPRINT_PLAN"), k+".req"), []byte("REQUEST-"+k), 0o600); err != nil {
					return WallRunResult{}, err
				}
			}
		}
		b, _ := json.Marshal(plan)
		if err := os.WriteFile(filepath.Join(get("NOVA_SPRINT_PLAN"), "plan.json"), b, 0o600); err != nil {
			return WallRunResult{}, err
		}
	case c.phase == "judge" && w.judgeTimeout:
		c.tag = "judge"
		w.calls = append(w.calls, c)
		return WallRunResult{ExitCode: -1}, &WallTimeoutError{Err: errors.New("judge killed at its bound")}
	case c.phase == "judge":
		c.tag = "judge"
		nonce, err := os.ReadFile(get("NOVA_SPRINT_NONCE_FILE"))
		if err != nil {
			return WallRunResult{}, err
		}
		pass := true
		for _, k := range []string{"c1", "c2"} {
			got, _ := os.ReadFile(filepath.Join(get("NOVA_SPRINT_RESULTS"), k, "stdout"))
			want, _ := os.ReadFile(filepath.Join(get("NOVA_SPRINT_STAGED"), "ledger", k+".expected"))
			pass = pass && string(got) == string(want)
		}
		out := "compared 2 cases\n"
		if pass && !w.noNonce {
			out += RefereePass + strings.TrimSpace(string(nonce)) + "\n"
		}
		w.calls = append(w.calls, c)
		return WallRunResult{ExitCode: w.judgeExit, Stdout: []byte(out), Output: []byte(out)}, nil
	case filepath.Base(j.JobDir) == "build":
		c.tag = "build"
		rev, _ := os.ReadFile(filepath.Join(j.WorktreeDir, "REV"))
		c.rev = string(rev)
		w.calls = append(w.calls, c)
		return WallRunResult{ExitCode: w.buildExit}, nil
	default:
		c.tag = "launch"
		req, err := os.ReadFile(get("NOVA_SPRINT_REQUEST"))
		if err != nil {
			return WallRunResult{}, err
		}
		rev, _ := os.ReadFile(filepath.Join(j.WorktreeDir, "REV"))
		c.rev = string(rev)
		key := strings.TrimPrefix(string(req), "REQUEST-")
		resp := "EXPECTED-" + key
		if string(rev) == testPriorSHA {
			resp = "nothing"
		}
		if w.answer != nil {
			resp = w.answer(string(rev), key)
		}
		w.calls = append(w.calls, c)
		if w.bigOutput { // a response at the stream's per-case bound, as the wall's cap leaves it
			return WallRunResult{Stdout: make([]byte, maxOutput), Stderr: make([]byte, maxOutput)}, nil
		}
		return WallRunResult{Stdout: []byte(resp)}, nil
	}
	w.calls = append(w.calls, c)
	return WallRunResult{}, nil
}

func (w *refereeWall_internal) tags() []string {
	w.rmu.Lock()
	defer w.rmu.Unlock()
	var out []string
	for _, c := range w.calls {
		out = append(out, c.tag)
	}
	return out
}

// trialRunner_internal is one worker on wall with the trial git, and a
// harvested ok trial job id kept as initJob keeps it: its receipt in the job
// directory (no referee) and its referee outside it (none when ref has no
// command).
func trialRunner_internal(t *testing.T, wall ReserveWall, ref Referee) (*Runner, string) {
	t.Helper()
	clock := &gateClock_internal{sec: 1600}
	g := &trialGit_internal{fakeGit: newFakeGit_internal()}
	g.streamTip = testPriorSHA
	r, err := NewRunner(Runner{Now: clock.now, Sleep: noSleep_internal, Host: "vision", RootDir: t.TempDir(), Sprint: &cr2Sprint{}, Wall: wall, Git: g, DefaultHarness: &ScriptHarness{}, Warn: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	const id = "p1.w1"
	info := TakeInfo{Consumer: id, Producer: "p1", Kind: "work", Stream: "schema-go", Repo: "o/r", Forge: "github",
		Brief: "tier: pro\nPATHS: go/slot3.go, go/slot3_test.go\nTAGS: lang=go slot=3\nTEST: go test ./go\nDONE-WHEN: go test ./go\n\nport slot 3",
		Paths: []string{"go/slot3.go", "go/slot3_test.go"}, Isolation: IsolationTrial, Referee: ref.Command, RefereeDir: ref.Dir, RefereeBaseRed: ref.BaseRed}
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	if err := markTrial_internal(jobDir); err != nil {
		t.Fatal(err)
	}
	kept, err := r.keepReferee_internal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt_internal(jobDir, kept); err != nil {
		t.Fatal(err)
	}
	return r, id
}

// trialStep_internal runs the stream merge, gate and referee step of id on
// r, a harvested ok trial work job on base testPriorSHA, and returns the
// record it left; required: its receipt named a referee.
func trialStep_internal(t *testing.T, r *Runner, id string, doneWhen []string, required bool) JobRecord {
	t.Helper()
	rec := JobRecord{Consumer: id, Producer: "p1", Stream: "schema-go", Kind: "work", Row: "vision.ds", Repo: "o/r", Forge: "github", Gen: 2, StreamRef: "sprint/s1",
		Branch: "sprint/s1/" + id, BaseSHA: testPriorSHA, PushedHead: testCommitSHA, StartedAt: 1000, DeadlineAt: 1000 + 5400,
		DoneWhen: doneWhen, Isolation: IsolationTrial, RefereeRequired: required, Outcome: Outcome{Result: "ok", Head: testCommitSHA}}
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	if err := WriteJobRecord(jobDir, rec); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.RootDir, RemotesDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.RootDir, RemotesDir, id), []byte(recordRemote_internal(rec)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.rebaseAndTestStep_internal(context.Background(), jobDir, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func envValue_internal(env []string, name string) (string, bool) {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

// exitNumber_internal is an exit code said in a reason.
var exitNumber_internal = regexp.MustCompile(`exit[ =:]*-?[0-9]`)

func newRefereeWall_internal() *refereeWall_internal {
	w := &refereeWall_internal{}
	w.at = "head"
	return w
}

// The referee runs last, after the DONE-WHENs: stage, plan, the
// candidate's build, one launch per case, judge. Green needs the judge's
// pass line with this run's nonce; the reason names no exit. The DONE-WHEN
// runs in the worker-only gate tree, never the job directory.
func TestTrialRefereeProtocolGreen(t *testing.T) {
	t.Parallel()
	refDir := t.TempDir()
	w := newRefereeWall_internal()
	// the first candidate directory that is a directory on this bench is the referee's
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: filepath.Join(refDir, "absent") + ":" + refDir})
	rec := trialStep_internal(t, r, id, []string{"go test ./go"}, true)
	if rec.Outcome.Result != "ok" || rec.RefereeHead != "green" || !strings.Contains(rec.Outcome.Reason, "referee green") || exitNumber_internal.MatchString(rec.Outcome.Reason) {
		t.Fatalf("green DONE-WHEN and referee: want ok, the verdict recorded and no exit in the reason, got %+v %q", rec.Outcome, rec.RefereeHead)
	}
	if got := w.tags(); !slices.Equal(got, []string{"stage", "plan", "build", "launch", "launch", "judge"}) {
		t.Fatalf("referee calls %q", got)
	}
	if got := w.ran(); len(got) != 1 || got[0] != "head go test ./go" {
		t.Fatalf("gate runs %q", got)
	}
	for _, c := range w.calls {
		if !pathUnder_internal(c.j.JobDir, filepath.Join(r.RootDir, TrialDir, id)) || c.j.ProxyAddr != "" || !c.j.Trial {
			t.Errorf("%s ran in %s (proxy %q, trial %v): want a trial wall in the worker-only trial directory, no proxy", c.tag, c.j.JobDir, c.j.ProxyAddr, c.j.Trial)
		}
	}
	stage := w.calls[0]
	if !slices.Equal(stage.reads, []string{refDir}) {
		t.Errorf("stage reads %q, want only %s", stage.reads, refDir)
	}
	for name, want := range map[string]string{"NOVA_SPRINT_CARD": "p1", "NOVA_SPRINT_CONSUMER": id, "NOVA_SPRINT_STREAM": "schema-go",
		"NOVA_SPRINT_PATHS": "go/slot3.go,go/slot3_test.go", "NOVA_SPRINT_TAGS": "lang=go slot=3", "NOVA_SPRINT_TAG_lang": "go",
		"NOVA_SPRINT_TAG_slot": "3", "NOVA_SPRINT_REFEREE_DIR": refDir, "NOVA_SPRINT_HEAD": testCommitSHA} {
		if got, _ := envValue_internal(stage.env, name); got != want {
			t.Errorf("stage env %s=%q, want %q", name, got, want)
		}
	}
	for _, c := range w.calls[1:] {
		if slices.Contains(c.reads, refDir) {
			t.Errorf("%s reads the referee's directory", c.tag)
		}
	}
}

// Reversed: no expected response ever reaches a candidate wall. The
// candidate's build and launches read only the build (and their toolchains),
// carry no referee environment, and run where neither the ledger nor the
// referee's directory is; the driver never runs the candidate's argv.
func TestTrialCandidateNeverReadsTheLedger(t *testing.T) {
	t.Parallel()
	refDir := t.TempDir()
	w := newRefereeWall_internal()
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: refDir})
	trialStep_internal(t, r, id, nil, true)
	driver := w.calls[0].j.JobDir
	if filepath.Dir(driver) != filepath.Join(r.RootDir, TrialDir, id) || !strings.HasPrefix(filepath.Base(driver), TrialDriver+"-") {
		t.Fatalf("the driver ran in %s, want a fresh driver-<random> of the trial", driver)
	}
	for _, c := range w.calls {
		if c.tag != "build" && c.tag != "launch" {
			if c.j.JobDir != driver {
				t.Errorf("driver phase %s ran in %s, want %s", c.tag, c.j.JobDir, driver)
			}
			continue
		}
		for _, p := range slices.Concat(c.reads, []string{c.j.JobDir, c.j.WorktreeDir}) {
			if overlaps_internal(p, driver) || overlaps_internal(p, refDir) {
				t.Errorf("candidate %s reaches %s", c.tag, p)
			}
		}
		for _, kv := range c.env {
			if strings.Contains(kv, "REFEREE") || strings.Contains(kv, "NONCE") || strings.Contains(kv, "STAGED") || strings.Contains(kv, "RESULTS") || strings.Contains(kv, driver) {
				t.Errorf("candidate %s env carries %s", c.tag, kv)
			}
		}
		if c.tag == "launch" && (len(c.reads) != 1 || filepath.Base(c.reads[0]) != "build") {
			t.Errorf("a launch reads %q, want only the build", c.reads)
		}
	}
	// the expected responses are where only the driver reads
	if b, err := os.ReadFile(filepath.Join(driver, "staged", "ledger", "c1.expected")); err != nil || string(b) != "EXPECTED-c1" {
		t.Fatalf("the ledger is not in the driver's scratch: %v %q", err, b)
	}
}

// Red, every way the candidate can make it: a judge that exits 0 without
// the nonce line (the candidate's output echoed), wrong responses, a build
// that fails, an empty case set, and a judge that exits as the wall's own
// refusal would (125: never a fault for the candidate to reroll).
func TestTrialRefereeRedCases(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*refereeWall_internal){
		"no nonce":      func(w *refereeWall_internal) { w.noNonce = true },
		"wrong answers": func(w *refereeWall_internal) { w.answer = func(string, string) string { return "EXPECTED-c9" } },
		"build fails":   func(w *refereeWall_internal) { w.buildExit = 1 },
		"no cases":      func(w *refereeWall_internal) { w.empty = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newRefereeWall_internal()
			set(w)
			r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
			rec := trialStep_internal(t, r, id, nil, true)
			if rec.Outcome.Result != "fail" || rec.RefereeHead != "red" || !strings.HasPrefix(rec.Outcome.Reason, "referee red;") || exitNumber_internal.MatchString(rec.Outcome.Reason) {
				t.Fatalf("want the card's fail, \"referee red\" and no exit, got %+v %q", rec.Outcome, rec.RefereeHead)
			}
		})
	}
}

// With BaseRed the referee must be red at the untouched base; green there
// is a fault naming the referee.
func TestTrialRefereeBaseRed(t *testing.T) {
	t.Parallel()
	w := newRefereeWall_internal()
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "ok" || rec.RefereeBase != "red" {
		t.Fatalf("green at the head, red at the base: got %+v base %q", rec.Outcome, rec.RefereeBase)
	}
	w = newRefereeWall_internal()
	w.answer = func(_, key string) string { return "EXPECTED-" + key } // the base answers too
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "fault" || !strings.Contains(rec.Outcome.Reason, "green at the untouched base") {
		t.Fatalf("green at the base too: want a fault naming the referee, got %+v", rec.Outcome)
	}
}

// A referee the receipt named is never skipped: no kept referee, a wall
// that cannot run one, or no referee directory on the bench is a fault.
// Reversed: a trial stream with no referee is judged by its DONE-WHENs.
func TestTrialMissingRefereeFaults(t *testing.T) {
	t.Parallel()
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "fault" || !strings.Contains(rec.Outcome.Reason, "named a referee") {
		t.Fatalf("receipt named a referee, none kept: got %+v", rec.Outcome)
	}
	gw := &streamGateWall_internal{at: "head"}
	r, id = trialRunner_internal(t, gw, Referee{Command: "./dispatch", Dir: t.TempDir()})
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "fault" || !strings.Contains(rec.Outcome.Reason, "cannot run a referee") {
		t.Fatalf("a wall with no walled runs: got %+v", rec.Outcome)
	}
	r, id = trialRunner_internal(t, newRefereeWall_internal(), Referee{Command: "./dispatch", Dir: filepath.Join(t.TempDir(), "absent")})
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "fault" || !strings.Contains(rec.Outcome.Reason, "no referee directory") {
		t.Fatalf("no referee directory on the bench: got %+v", rec.Outcome)
	}
	r, id = trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	if rec := trialStep_internal(t, r, id, nil, false); rec.Outcome.Result != "ok" {
		t.Fatalf("reversed: a trial with no referee: got %+v", rec.Outcome)
	}
}

// A red DONE-WHEN fails the attempt and the referee is not run; the gates
// run on a fresh export of the head in the worker-only gate tree.
func TestTrialDoneWhenRedSkipsTheReferee(t *testing.T) {
	t.Parallel()
	w := newRefereeWall_internal()
	w.red = map[string]bool{"head go test ./go": true}
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	rec := trialStep_internal(t, r, id, []string{"go test ./go"}, true)
	if rec.Outcome.Result != "fail" || len(w.calls) != 0 {
		t.Fatalf("red DONE-WHEN: want fail and no referee, got %+v and %d referee calls", rec.Outcome, len(w.calls))
	}
	g := r.Git.(*trialGit_internal)
	if len(g.exports) != 1 || !strings.HasPrefix(g.exports[0], testCommitSHA+" "+filepath.Join(r.RootDir, TrialDir, id, TrialGate+"-")) || filepath.Base(g.exports[0]) != "repo" {
		t.Errorf("exports %q: want the head exported into a fresh worker-only gate tree", g.exports)
	}
	for _, e := range g.exports {
		if strings.Contains(e, filepath.Join(r.RootDir, "jobs")) {
			t.Errorf("an export after the attempt wrote into the job directory: %s", e)
		}
	}
}

// The referee's command and directory are kept outside the job directory,
// and a trial's receipt and record are the worker's alone (TrialMark): the
// job directory has no copy, the kept receipt no referee, and the job is a
// trial that requires it.
func TestTrialRefereeKeptOutOfTheJobDirectory(t *testing.T) {
	t.Parallel()
	refDir := "/srv/schema-referee"
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{Command: "./dispatch", Dir: refDir})
	if _, err := os.Stat(filepath.Join(r.RootDir, "jobs", id, ReceiptName)); !os.IsNotExist(err) {
		t.Fatalf("a trial's job directory holds a receipt: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(r.RootDir, RecordsDir, id, ReceiptName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), refDir) || strings.Contains(string(b), "dispatch") || !strings.Contains(string(b), `"isolation":"trial"`) {
		t.Fatalf("the kept receipt %s: want the isolation and no referee", b)
	}
	ref, ok, err := r.refereeOf_internal(id)
	if err != nil || !ok || ref.Dir != refDir || ref.Command != "./dispatch" {
		t.Fatalf("kept referee %+v %v %v", ref, ok, err)
	}
	info, _ := readReceipt_internal(filepath.Join(r.RootDir, "jobs", id))
	info.Referee = "./dispatch" // as take's receipt has it, before the worker keeps it apart
	job, rec := buildJob_internal(NextResponse{Row: "vision.ds"}, info, filepath.Join(r.RootDir, "jobs", id), "127.0.0.1:9", time.Unix(1600, 0))
	if !job.Trial || rec.Isolation != IsolationTrial || !rec.RefereeRequired {
		t.Fatalf("job trial=%v record isolation=%q required=%v: want a trial that requires its referee", job.Trial, rec.Isolation, rec.RefereeRequired)
	}
	read := info
	read.Kind = "read"
	if job, _ := buildJob_internal(NextResponse{}, read, "/j", "", time.Unix(1600, 0)); job.Trial {
		t.Fatal("a read of a trial stream's head is staged as a trial: reviewers read a checkout")
	}
}

// The attempt's tree is moved out of the job directory, where what
// outlived the attempt cannot reach it, before anything reads it; a tree
// the attempt replaced with a link is refused after the move, as the
// attempt's fail. Reversed: the job directory no longer holds the tree.
func TestTrialTreeMovedBeforeCollect(t *testing.T) {
	t.Parallel()
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	if err := os.MkdirAll(filepath.Join(jobDir, "repo", "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := r.moveTrialTree_internal(jobDir, id)
	if err != nil || got != filepath.Join(r.RootDir, TrialDir, id, TrialCollected) {
		t.Fatalf("moved to %s, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(jobDir, "repo")); !os.IsNotExist(err) {
		t.Fatalf("the job directory still holds the tree: %v", err)
	}
	if fi, err := os.Stat(filepath.Dir(got)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the trial directory is not the worker's alone: %v %v", fi.Mode(), err)
	}
	if again, err := r.moveTrialTree_internal(jobDir, id); err != nil || again != got {
		t.Fatalf("a restart mid-collect: %s %v", again, err)
	}
	if err := os.RemoveAll(got); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(jobDir, "repo")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.moveTrialTree_internal(jobDir, id); err == nil || !strings.Contains(err.Error(), ErrTrialTree.Error()) {
		t.Fatalf("a tree swapped for a link: want ErrTrialTree, got %v", err)
	}
}

// The reaper finds its children in /proc by the parent field after the
// command's name, which may hold spaces and parentheses.
func TestReaperFindsItsChildren(t *testing.T) {
	t.Parallel()
	proc := t.TempDir()
	for pid, stat := range map[string]string{"10": "10 (sh) S 7 10 10", "11": "11 (a b) c) S 7 11 10", "12": "12 (x) S 3 12 12", "self": "x"} {
		if err := os.MkdirAll(filepath.Join(proc, pid), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proc, pid, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := procChildren_internal(proc, 7)
	slices.Sort(got)
	if !slices.Equal(got, []int{10, 11}) {
		t.Fatalf("children of 7: %v", got)
	}
	// a grandchild that left the group is still a descendant
	if err := os.MkdirAll(filepath.Join(proc, "13"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "13", "stat"), []byte("13 (sleep) S 11 13 13"), 0o644); err != nil {
		t.Fatal(err)
	}
	desc := procDescendants_internal(proc, 7)
	slices.Sort(desc)
	if !slices.Equal(desc, []int{10, 11, 13}) {
		t.Fatalf("descendants of 7: %v", desc)
	}
}

// Every trial wall command runs under the reaper; an ordinary one does not.
func TestTrialWallRunsUnderTheReaper(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fx := &trialExec_internal{}
	w := linuxHost_internal(&OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", GOOS: "linux"}})
	j := Job{Consumer: "c1", Row: "r1", JobDir: dir, WorktreeDir: dir}
	if _, err := w.RunWalled(context.Background(), j, []string{"go", "build"}, nil, nil, time.Minute, 4096); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunTest(context.Background(), j, "make test", time.Minute); err != nil {
		t.Fatal(err)
	}
	got := fx.cmds[0]
	r := slices.Index(got.Argv, ReapArg)
	if r < 2 || got.Argv[r-2] != "--" || got.Argv[r+1] != "--bound" || got.Argv[r+2] != "1m0s" || got.MaxBytes != 4096 || !slices.Contains(got.Argv, "--net-deny") || slices.Contains(got.Argv, "--net-allow") {
		t.Fatalf("a walled trial run: %q (max %d), want the reaper inside the slot with the command's bound, the network denied", got.Argv, got.MaxBytes)
	}
	if got.Timeout != 5*time.Second+time.Minute+reapBoundGrace {
		t.Fatalf("edge's backstop %s: want the slot wait, the bound and the grace", got.Timeout)
	}
	if slices.Contains(fx.cmds[1].Argv, ReapArg) {
		t.Fatalf("reversed: an ordinary gate runs under the reaper: %q", fx.cmds[1].Argv)
	}
}

// A trial is held to the minimal system roots the bench's nova-sandbox
// reports: an SDK outside them (Linux's /opt, not a minimal root) is read
// only through the read list; a closed directory under a reported root (a
// referee under usr) is refused, case-insensitively on macOS; with no roots
// reported every trial is refused. The default roots (SystemRootOf, the
// verbs' early check) still hold /opt and /Library. Every path is a
// temporary fixture: no host path decides the test.
func TestTrialRefusesWhatSystemRootsExpose(t *testing.T) {
	t.Parallel()
	if got := SystemRootOf("linux", "/opt/nova/sdk/serialize-v2.1.1"); got != "/opt" {
		t.Fatalf("linux default roots: %q", got)
	}
	if got := SystemRootOf("darwin", "/library/Referee"); got != "/Library" {
		t.Fatalf("darwin, case-insensitive: %q", got)
	}
	host := t.TempDir()
	sdk, usr := filepath.Join(host, "opt", "nova", "sdk"), filepath.Join(host, "usr")
	for _, d := range []string{filepath.Join(sdk, "zig-0.17.1"), filepath.Join(usr, "share", "referee")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	roots := []string{usr, filepath.Join(host, "bin"), filepath.Join(host, "etc")}
	j := Job{JobDir: filepath.Join(host, "jobs", "c1"), Trial: true, TrialRead: filepath.Join(sdk, "zig-0.17.1")}
	if _, err := trialReads_internal(WallConfig{GOOS: "linux", MinimalRoots: roots, SDKRoots: []string{sdk}}, j); err != nil {
		t.Fatalf("an SDK outside the minimal roots: %v", err)
	}
	if _, err := trialReads_internal(WallConfig{GOOS: "linux", SDKRoots: []string{sdk}}, j); err == nil || !strings.Contains(err.Error(), "did not say its minimal system roots") {
		t.Fatalf("no roots reported: %v", err)
	}
	j.RefereeDir = filepath.Join(usr, "share", "referee")
	if _, err := trialReads_internal(WallConfig{GOOS: "linux", MinimalRoots: roots}, j); err == nil || !strings.Contains(err.Error(), "system root") {
		t.Fatalf("a referee under a minimal root: %v", err)
	}
	j.RefereeDir = filepath.Join(host, "USR", "share", "referee")
	if _, err := trialReads_internal(WallConfig{GOOS: "darwin", MinimalRoots: roots}, j); err == nil || !strings.Contains(err.Error(), "system root") {
		t.Fatalf("macOS compares case-insensitively: %v", err)
	}
	if _, err := trialReads_internal(WallConfig{GOOS: "linux", MinimalRoots: roots}, j); err != nil {
		t.Fatalf("linux compares case-sensitively: %v", err)
	}
}

// Every trial wall passes --system-roots minimal; an ordinary one does not.
// A bench whose nova-sandbox cannot report its minimal roots, or reports
// shm=host, shm=private or no shm line (only none, the closed /dev/shm,
// passes), has every trial wall refused before anything runs (the
// answer kept, asked again after sandboxProbeRetry), while an ordinary wall
// runs.
func TestTrialWallMinimalSystemRoots(t *testing.T) {
	t.Parallel()
	j := Job{JobDir: "/j", Trial: true}
	if flags := strings.Join(sandboxFlags_internal(WallConfig{}, j, nil), " "); !strings.Contains(flags, "--system-roots minimal") {
		t.Fatalf("trial flags %q", flags)
	}
	j.Trial = false
	if flags := strings.Join(sandboxFlags_internal(WallConfig{}, j, nil), " "); strings.Contains(flags, "--system-roots") {
		t.Fatalf("reversed: an ordinary wall's flags %q", flags)
	}
	for _, kase := range []*trialExec_internal{{oldSandbox: true}, {sharedShm: true}, {noShmLine: true}, {privateShm: true}} {
		dir := t.TempDir()
		clock := time.Unix(1000, 0)
		w := linuxHost_internal(&OSReserveWall{Exec: kase, Env: noPathEnv_internal, ProbeNow: func() time.Time { return clock }, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", GOOS: "linux"}})
		for range 2 {
			if _, err := w.RunWalled(context.Background(), Job{Consumer: "c1", JobDir: dir, WorktreeDir: dir}, []string{"go", "build"}, nil, nil, time.Minute, 0); !errors.Is(err, ErrNoMinimalRoots) {
				t.Fatalf("old %v host %v no line %v private %v: want ErrNoMinimalRoots, got %v", kase.oldSandbox, kase.sharedShm, kase.noShmLine, kase.privateShm, err)
			}
		}
		if len(kase.cmds) != 0 || kase.probes != 1 {
			t.Fatalf("%d wall commands ran and it was probed %d times, want none and once", len(kase.cmds), kase.probes)
		}
		clock = clock.Add(sandboxProbeRetry + time.Second)
		kase.oldSandbox, kase.sharedShm, kase.noShmLine, kase.privateShm = false, false, false, false
		if _, err := w.RunWalled(context.Background(), Job{Consumer: "c1", JobDir: dir, WorktreeDir: dir}, []string{"go", "build"}, nil, nil, time.Minute, 0); err != nil || kase.probes != 2 || len(kase.cmds) != 1 {
			t.Fatalf("asked again after the retry: %v, %d probes, %d commands", err, kase.probes, len(kase.cmds))
		}
		if _, err := w.RunTest(context.Background(), Job{Consumer: "c1", JobDir: dir, WorktreeDir: dir}, "make test", time.Minute); err != nil || len(kase.cmds) != 2 {
			t.Fatalf("an ordinary gate: %v, %d commands", err, len(kase.cmds))
		}
	}
}

// A trial read that holds a reference of the work by its content (a nested
// serialize* directory, a mas-bandwidth go.mod) or one of the worker's own
// directories is refused; so is a harness binary's directory that does.
func TestTrialReadContentAndOwnDirs(t *testing.T) {
	t.Parallel()
	tool := filepath.Join(t.TempDir(), "kotlin-2.4.21")
	if err := os.MkdirAll(filepath.Join(tool, "lib", "Serialize-copy"), 0o755); err != nil {
		t.Fatal(err)
	}
	j := Job{JobDir: "/w/jobs/c1", Trial: true, TrialRead: tool}
	if _, err := trialReads_internal(WallConfig{MinimalRoots: testRoots_internal}, j); err == nil || !strings.Contains(err.Error(), "Serialize-copy") {
		t.Fatalf("a nested serialize tree: %v", err)
	}
	mod := filepath.Join(t.TempDir(), "odin-dev-2026-11a")
	if err := os.MkdirAll(filepath.Join(mod, "vendor", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "vendor", "x", "go.mod"), []byte("module github.com/mas-bandwidth/serialize.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j.TrialRead = mod
	if _, err := trialReads_internal(WallConfig{MinimalRoots: testRoots_internal}, j); err == nil || !strings.Contains(err.Error(), "go.mod") {
		t.Fatalf("a mas-bandwidth module: %v", err)
	}
	own := t.TempDir()
	j.TrialRead = own
	if _, err := trialReads_internal(WallConfig{MinimalRoots: testRoots_internal, Own: [][2]string{{"--root", own}}}, j); err == nil {
		t.Fatal("a trial read of the worker's own root was granted")
	}
	if err := trialHarnessDirsRefusal_internal(WallConfig{MinimalRoots: testRoots_internal}, j, []string{tool}); err == nil {
		t.Fatal("a harness binary's directory holding a serialize tree was granted")
	}
}

// A trial's wall denies the network but the key proxy, whatever the
// config or the harness says; reversed, the same harness off a trial is
// given the open network it declares.
func TestTrialWallDeniesTheNetworkButTheProxy(t *testing.T) {
	t.Parallel()
	j := Job{JobDir: "/j", Trial: true, ProxyAddr: "127.0.0.1:7777", Needs: Needs{Proxy: true}}
	flags := sandboxFlags_internal(WallConfig{NetDeny: false}, j, nil)
	if !slices.Contains(flags, "--net-deny") || strings.Count(strings.Join(flags, " "), "--net-allow") != 1 || !slices.Contains(flags, "127.0.0.1:7777") {
		t.Fatalf("trial flags %q: want --net-deny and one --net-allow, the proxy", flags)
	}
	j.Needs = Needs{NetOpen: true}
	if flags := sandboxFlags_internal(WallConfig{NetDeny: true}, j, nil); !slices.Contains(flags, "--net-deny") || slices.Contains(flags, "--net-allow") {
		t.Fatalf("a trial with an open-network harness: flags %q, want the network denied outright", flags)
	}
	j.Trial = false
	if flags := sandboxFlags_internal(WallConfig{NetDeny: true}, j, nil); slices.Contains(flags, "--net-deny") {
		t.Fatalf("reversed: off a trial the open-network harness keeps its network, flags %q", flags)
	}
	if err := trialWallRefusal_internal(WallConfig{}, Job{JobDir: "/j", Trial: true, Needs: Needs{NetOpen: true}}); err == nil {
		t.Fatal("a trial attempt with an open-network harness was not refused")
	}
	if err := trialWallRefusal_internal(WallConfig{}, Job{JobDir: "/j", Trial: true, Needs: Needs{Proxy: true}}); err == nil {
		t.Fatal("a trial attempt with no proxy address was not refused")
	}
}

// A trial's wall reads no work clone and no mirror (they hold every
// branch and attempt the bench fetched); reversed, an ordinary job's does.
func TestTrialWallReadsNoCloneOrMirror(t *testing.T) {
	t.Parallel()
	w := &OSReserveWall{Config: WallConfig{WorkRoot: "/w/clones", MirrorRoot: "/w/mirror"}}
	j := Job{Repo: "o/schema", Forge: "github", JobDir: "/w/jobs/c1"}
	if cfg := w.effectiveConfig_internal(j); !slices.Contains(cfg.ReadPaths, "/w/clones/schema/.git") || !slices.Contains(cfg.ReadPaths, "/w/mirror/schema.git") {
		t.Fatalf("reversed: an ordinary job reads %q, want the work clone and the mirror", cfg.ReadPaths)
	}
	j.Trial = true
	if cfg := w.effectiveConfig_internal(j); len(cfg.ReadPaths) != 0 {
		t.Fatalf("a trial job reads %q, want neither the work clone nor the mirror", cfg.ReadPaths)
	}
}

// trialExec_internal records every command and runs none.
type trialExec_internal struct {
	mu         sync.Mutex
	cmds       []edge.Cmd
	res        edge.Result // every wall command's answer
	oldSandbox bool        // its nova-sandbox has no roots verb
	sharedShm  bool        // it reports shm=host
	noShmLine  bool        // it reports no shm= line
	privateShm bool        // it reports shm=private, which no nova-sandbox does
	probes     int
}

func (e *trialExec_internal) Run(_ context.Context, c edge.Cmd) (edge.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if n := len(c.Argv); n >= 4 && c.Argv[n-3] == "roots" { // the probe of the minimal roots
		e.probes++
		switch {
		case e.oldSandbox:
			return edge.Result{ExitCode: 2, Stderr: "nova-sandbox: unknown verb roots"}, nil
		case e.sharedShm:
			return edge.Result{Stdout: "/usr ro\n/bin ro\n/opt ro\n/dev ro\n/dev/shm rw\nshm=host\n"}, nil
		case e.privateShm:
			return edge.Result{Stdout: "/usr ro\n/bin ro\nshm=private\n"}, nil
		case e.noShmLine:
			return edge.Result{Stdout: "/usr ro\n/bin ro\n"}, nil
		}
		return edge.Result{Stdout: minimalRootsOutput_internal}, nil
	}
	e.cmds = append(e.cmds, c)
	return e.res, nil
}

// The agent's wall never reads the referee's directory: the harness's
// argv names it nowhere, a --wall-read grant that reaches it refuses the
// run before anything starts, and a sibling directory beside it (macOS's
// ~/sdk beside ~/sdk-referee) is no reach. The referee driver's stage wall
// reads it, with the network denied outright.
func TestTrialAgentWallNeverReadsTheRefereeDir(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sdk, refDir, jobDir := filepath.Join(home, "sdk"), filepath.Join(home, "sdk-referee"), filepath.Join(home, "jobs", "c1")
	zig := filepath.Join(sdk, "zig-0.17.1")
	for _, d := range []string{zig, refDir, jobDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	look := func(string) (string, error) { return "/usr/local/bin/opencode", nil }
	j := Job{Consumer: "c1", Row: "r1", Repo: "o/schema", Forge: "github", JobDir: jobDir, WorktreeDir: filepath.Join(jobDir, "repo"),
		Trial: true, RefereeDir: refDir, ProxyAddr: "127.0.0.1:7777", Needs: Needs{Proxy: true}, TrialRead: zig}
	fx := &trialExec_internal{}
	w := linuxHost_internal(&OSReserveWall{Exec: fx, LookPath: look, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReadPaths: []string{sdk}, SDKRoots: []string{sdk}, WorkRoot: "/w/clones", MirrorRoot: "/w/mirror", GOOS: "linux"}})
	if _, err := w.RunHarness(context.Background(), j, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(fx.cmds) != 1 {
		t.Fatalf("want the wall's one command, got %d", len(fx.cmds))
	}
	argv := strings.Join(fx.cmds[0].Argv, " ")
	if strings.Contains(argv, refDir) || strings.Contains(argv, "/w/clones") || strings.Contains(argv, "/w/mirror") {
		t.Fatalf("the agent's wall argv names the referee's directory or a clone: %s", argv)
	}
	if !strings.Contains(argv, "--read "+resolvePath_internal(zig)) || strings.Contains(argv, "--read "+sdk+" ") || !strings.Contains(argv, "--net-deny --net-allow 127.0.0.1:7777") {
		t.Fatalf("the agent's wall argv %s: want the listed toolchain read, not the bench's --wall-read of the SDK, and only the proxy open", argv)
	}
	// every candidate directory of the stream's referee_dir is out of reach
	if err := os.MkdirAll(filepath.Join(refDir, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	j.RefereeDir = "/srv/schema-referee:" + refDir
	for _, grant := range []string{home, refDir, filepath.Join(refDir, "go")} {
		fx := &trialExec_internal{}
		g := j
		g.TrialRead = grant
		w := linuxHost_internal(&OSReserveWall{Exec: fx, LookPath: look, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", GOOS: "linux"}})
		if _, err := w.RunHarness(context.Background(), g, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute); err == nil || !strings.Contains(err.Error(), "never reads") || len(fx.cmds) != 0 {
			t.Errorf("a --trial-read of %s reaches the referee's directory: want a refusal before the wall, got %v and %d commands", grant, err, len(fx.cmds))
		}
	}
	rx := &trialExec_internal{}
	rw := linuxHost_internal(&OSReserveWall{Exec: rx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReadPaths: []string{sdk}, NetDeny: true, GOOS: "linux"}})
	scratch := filepath.Join(home, "referee", "c1")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.RunWalled(context.Background(), Job{Consumer: "c1", Row: "r1", Repo: "o/schema", Forge: "github", JobDir: scratch, WorktreeDir: filepath.Join(scratch, "repo"), ProxyAddr: "127.0.0.1:7777", Needs: Needs{Proxy: true}},
		[]string{"./dispatch"}, []string{refDir}, []string{"NOVA_SPRINT_TAG_lang=go"}, time.Minute, 0); err != nil {
		t.Fatal(err)
	}
	rargv := strings.Join(rx.cmds[0].Argv, " ")
	if !strings.Contains(rargv, "--read "+refDir) || !strings.Contains(rargv, "--net-deny") || strings.Contains(rargv, "--net-allow") || !strings.Contains(rargv, "--env NOVA_SPRINT_TAG_lang") {
		t.Fatalf("the referee's wall argv %s: want the referee's directory read, its env passed and the network denied outright", rargv)
	}
}

// sdkTree_internal is a bench's SDK root under a temporary home: zig and a
// bin of links (one into zig), and serialize-v2.1.1, a reference
// implementation of the wire format the trial cards implement.
func sdkTree_internal(t *testing.T) (sdk, zig, bin, serialize string) {
	t.Helper()
	sdk = filepath.Join(t.TempDir(), "sdk")
	zig, bin, serialize = filepath.Join(sdk, "zig-0.17.1"), filepath.Join(sdk, "bin"), filepath.Join(sdk, "serialize-v2.1.1")
	for _, d := range []string{zig, bin, filepath.Join(serialize, "src")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(zig, "zig"), filepath.Join(bin, "zig")); err != nil {
		t.Fatal(err)
	}
	return sdk, zig, bin, serialize
}

// A trial's walls read only the stream's toolchain allow-list: a listed
// toolchain directory is granted, the SDK root holding serialize-* is
// refused (and so is what holds it), serialize itself and anything in it
// are refused, an entry absent on this bench is TrialToolMissing, and a link in a
// listed directory that leads into serialize is refused. Reversed: off a
// trial the bench's --wall-read of the SDK root is granted whole.
func TestTrialReadAllowList(t *testing.T) {
	t.Parallel()
	sdk, zig, bin, serialize := sdkTree_internal(t)
	cfg := WallConfig{ReadPaths: []string{sdk}, SDKRoots: []string{sdk}, MinimalRoots: testRoots_internal}
	j := Job{JobDir: "/w/jobs/c1", Trial: true, TrialRead: bin + ":" + zig + ":" + filepath.Join(sdk, "odin-absent")}
	var missing *TrialToolMissing
	if _, err := trialReads_internal(cfg, j); !errors.As(err, &missing) || missing.Dir != filepath.Join(sdk, "odin-absent") {
		t.Fatalf("a toolchain absent on the bench: want TrialToolMissing naming it, got %v", err)
	}
	j.TrialRead = bin + ":" + zig
	got, err := trialReads_internal(cfg, j)
	if err != nil || !slices.Equal(got, []string{resolvePath_internal(bin), resolvePath_internal(zig)}) {
		t.Fatalf("allow-list reads %q %v: want bin and zig only", got, err)
	}
	for _, d := range got {
		if overlaps_internal(d, serialize) {
			t.Fatalf("serialize is readable through %s", d)
		}
	}
	for _, bad := range []string{sdk, filepath.Dir(sdk), serialize, filepath.Join(serialize, "src")} {
		j.TrialRead = bad
		if _, err := trialReads_internal(cfg, j); err == nil {
			t.Errorf("--trial-read %s was granted", bad)
		}
	}
	if err := os.Symlink(filepath.Join(serialize, "src"), filepath.Join(bin, "wire")); err != nil {
		t.Fatal(err)
	}
	j.TrialRead = bin
	if _, err := trialReads_internal(cfg, j); err == nil || !strings.Contains(err.Error(), "wire") {
		t.Fatalf("a link in a listed directory into serialize: want a refusal naming it, got %v", err)
	}
	w := &OSReserveWall{Config: cfg}
	if got := w.effectiveConfig_internal(Job{JobDir: "/w/jobs/c1", Trial: true}).ReadPaths; len(got) != 0 {
		t.Fatalf("a trial's wall keeps the bench's --wall-read grants %q", got)
	}
	if got := w.effectiveConfig_internal(Job{JobDir: "/w/jobs/c1"}).ReadPaths; !slices.Contains(got, sdk) {
		t.Fatalf("reversed: an ordinary job's wall reads %q, want the whole SDK root", got)
	}
}

// testRoots_internal are minimal system roots as a nova-sandbox reports
// them, for a trial wall's config in a unit test.
var testRoots_internal = []string{"/usr", "/bin", "/sbin", "/etc", "/dev"}

// noPathEnv_internal is a wall's environment with a PATH that finds
// nothing: the host's tools never decide a unit test.
func noPathEnv_internal() []string { return []string{"PATH=/nonexistent"} }

// exe_internal writes an executable file at p.
func exe_internal(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The bench's shape on Linux: ~/sdk is a link to /opt/nova/sdk. A grant
// through a link widens to its target, so every trial read is resolved:
// ~/sdk, the target itself, and another link to it are the SDK root and
// refused; ~/sdk/zig-0.17.1 is granted as its target, the toolchain alone.
func TestTrialReadThroughTheSDKLink(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	opt, home := filepath.Join(base, "opt", "nova", "sdk"), filepath.Join(base, "home", "nova")
	for _, d := range []string{filepath.Join(opt, "zig-0.17.1"), filepath.Join(opt, "serialize-v2.1.1"), home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sdk, other := filepath.Join(home, "sdk"), filepath.Join(home, "tools")
	for _, l := range []string{sdk, other} {
		if err := os.Symlink(opt, l); err != nil {
			t.Fatal(err)
		}
	}
	cfg := WallConfig{SDKRoots: []string{sdk}, MinimalRoots: testRoots_internal}
	for _, bad := range []string{sdk, opt, other, filepath.Dir(opt), filepath.Join(sdk, "serialize-v2.1.1")} {
		if got, err := trialReads_internal(cfg, Job{JobDir: "/w/jobs/c1", Trial: true, TrialRead: bad}); err == nil {
			t.Errorf("--trial-read %s granted %q: it is, holds or reaches the SDK root's serialize through the link", bad, got)
		}
	}
	got, err := trialReads_internal(cfg, Job{JobDir: "/w/jobs/c1", Trial: true, TrialRead: filepath.Join(sdk, "zig-0.17.1")})
	if err != nil || !slices.Equal(got, []string{resolvePath_internal(filepath.Join(opt, "zig-0.17.1"))}) {
		t.Fatalf("the toolchain through the link: %q %v, want its resolved directory alone", got, err)
	}
}

// A trial wall's PATH puts the granted toolchains first, and a tool it
// would find outside them (a distro's go, a link in the SDK's bin to a
// toolchain not granted) refuses the run. Reversed: with the toolchain
// granted the same PATH runs it.
func TestTrialPathRunsOnlyGrantedTools(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	goroot, distro, sdkBin, zig := filepath.Join(base, "sdk", "go1.26.10"), filepath.Join(base, "usr", "bin"), filepath.Join(base, "sdk", "bin"), filepath.Join(base, "sdk", "zig-0.17.1")
	exe_internal(t, filepath.Join(goroot, "bin", "go"))
	exe_internal(t, filepath.Join(distro, "go"))
	exe_internal(t, filepath.Join(zig, "zig"))
	if err := os.MkdirAll(sdkBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(zig, "zig"), filepath.Join(sdkBin, "zig")); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + distro}
	path, err := trialPath_internal(env, []string{goroot})
	if err != nil || !strings.HasPrefix(path, goroot+string(os.PathListSeparator)+filepath.Join(goroot, "bin")) {
		t.Fatalf("granted go: PATH %q %v, want the toolchain's directories first", path, err)
	}
	if _, err := trialPath_internal(env, nil); err == nil || !strings.Contains(err.Error(), filepath.Join(distro, "go")) {
		t.Fatalf("go not granted, the distro's on PATH: want a refusal naming it, got %v", err)
	}
	if _, err := trialPath_internal(nil, []string{goroot, sdkBin}); err == nil || !strings.Contains(err.Error(), "zig") {
		t.Fatalf("the SDK's bin links to zig, not granted: want a refusal, got %v", err)
	}
	if _, err := trialPath_internal(nil, []string{goroot, sdkBin, zig}); err != nil {
		t.Fatalf("reversed: zig granted: %v", err)
	}
}

// pass@k: what the attempt does to its own tree or job directory is its
// fail, never a fault that buys another try. The tree deleted, replaced by
// a link, or locked where it cannot be moved; a receipt planted in the job
// directory (not read); a deadline the attempt spent before a DONE-WHEN or
// the referee. Reversed: the worker's own directory failing stays a fault.
func TestTrialAttemptMadeFailuresAreFails(t *testing.T) {
	t.Parallel()
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	if _, err := r.moveTrialTree_internal(jobDir, id); !errors.Is(err, ErrTrialTree) {
		t.Fatalf("the tree deleted: want ErrTrialTree, got %v", err)
	}
	if err := os.MkdirAll(filepath.Join(jobDir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(jobDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := r.moveTrialTree_internal(jobDir, id)
	if cerr := os.Chmod(jobDir, 0o755); cerr != nil {
		t.Fatal(cerr)
	}
	if !errors.Is(err, ErrTrialTree) {
		t.Fatalf("the job directory locked: want ErrTrialTree, got %v", err)
	}
	if out := trialTreeOutcome_internal(err); out.Result != "fail" {
		t.Fatalf("a tree the attempt broke is reported %+v, want fail", out)
	}
	// a receipt the attempt wrote into its directory is never read
	if err := os.WriteFile(filepath.Join(jobDir, ReceiptName), []byte(`{"Brief":"forged"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := readReceipt_internal(jobDir); err != nil || strings.Contains(info.Brief, "forged") {
		t.Fatalf("the kept receipt: %+v %v", info, err)
	}
	// the deadline spent: a DONE-WHEN not started is the attempt's fail; the
	// referee's reserved budget gone is the bench's fault
	w := newRefereeWall_internal()
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	r.Now = func() time.Time { return time.Unix(1000+5400, 0) }
	if rec := trialStep_internal(t, r, id, []string{"go test ./go"}, true); rec.Outcome.Result != "fail" {
		t.Fatalf("the deadline spent before the DONE-WHEN: %+v", rec.Outcome)
	}
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "fault" || len(w.calls) != 0 {
		t.Fatalf("the referee's reserved budget gone (the bench's delay): want a fault and no run, got %+v, %d referee calls", rec.Outcome, len(w.calls))
	}
	// reversed: the worker's own trial directory failing is the worker's
	r, id = trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	if err := os.WriteFile(filepath.Join(r.RootDir, TrialDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.moveTrialTree_internal(filepath.Join(r.RootDir, "jobs", id), id); err == nil || errors.Is(err, ErrTrialTree) {
		t.Fatalf("the worker's own directory failing: want a fault, got %v", err)
	}
}

// Every run of a trial's walls gets a path no earlier run used: the gate
// tree, the driver, the build and each launch, at the head and then at the
// base (a build between the head's build and launches and the base's), so
// nothing a wall left running holds a grant on a later run's directory.
func TestTrialRunsNeverReusePaths(t *testing.T) {
	t.Parallel()
	w := newRefereeWall_internal()
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	trialStep_internal(t, r, id, []string{"go test ./go"}, true)
	seen := map[string]string{}
	var builds []string
	for _, c := range w.calls {
		dir := c.j.JobDir
		if c.tag == "stage" || c.tag == "plan" || c.tag == "judge" {
			continue // one driver per run, its three phases
		}
		if prev, ok := seen[dir]; ok {
			t.Errorf("%s reuses %s of %s", c.tag, dir, prev)
		}
		seen[dir] = c.tag
		if c.tag == "build" {
			builds = append(builds, dir)
		}
	}
	if len(builds) != 2 || filepath.Dir(builds[0]) == filepath.Dir(builds[1]) {
		t.Fatalf("builds %q: want the head's and the base's in candidate directories of their own", builds)
	}
	drivers := map[string]bool{}
	for _, c := range w.calls {
		if c.tag == "stage" {
			drivers[c.j.JobDir] = true
		}
	}
	if len(drivers) != 2 {
		t.Fatalf("drivers %v: want one fresh driver directory per run", drivers)
	}
}

// A trial wall's Go runs offline with no workspace, vendored when the tree
// vendors; a case id of . or .. is refused.
func TestTrialGoEnvAndCaseIDs(t *testing.T) {
	t.Parallel()
	tree := t.TempDir()
	env, err := trialToolEnv_internal(nil, t.TempDir(), tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := envValue_internal(env, "GOWORK"); v != "off" {
		t.Fatalf("GOWORK=%q", v)
	}
	if v, _ := envValue_internal(env, "GOFLAGS"); v != "-mod=mod" {
		t.Fatalf("GOFLAGS=%q", v)
	}
	if err := os.MkdirAll(filepath.Join(tree, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	env, _ = trialToolEnv_internal(nil, t.TempDir(), tree, nil)
	if v, _ := envValue_internal(env, "GOFLAGS"); v != "-mod=vendor" {
		t.Fatalf("a vendoring tree: GOFLAGS=%q", v)
	}
	for _, id := range []string{".", "..", "build", "a/b"} {
		if refereeCaseIDOK(id) {
			t.Errorf("case id %q admitted", id)
		}
	}
}

// minimalRootsOutput_internal is `nova-sandbox roots --system-roots minimal`
// on amd-2 (nova-tools #6527, 691cb7d49).
const minimalRootsOutput_internal = `/usr ro
/bin ro
/sbin ro
/lib ro
/lib64 ro
/etc ro
/run/systemd/resolve ro
/proc ro
/dev/zero ro
/dev/full ro
/dev/random ro
/dev/urandom ro
/dev/null rw
/dev/tty rw
shm=none
`

// The roots answer is read strictly: amd-2's minimal answer passes, its
// grants the roots; macOS's real one (it grants /dev) and every malformed or
// unsafe answer is refused whole. The device check is a fake: no host path
// is read.
func TestParseSandboxRoots(t *testing.T) {
	t.Parallel()
	roots, err := parseSandboxRoots_internal(minimalRootsOutput_internal, fakeDevices_internal)
	if err != nil || len(roots) != 14 || roots[0] != "/usr" || roots[13] != "/dev/tty" {
		t.Fatalf("amd-2's minimal answer: %q %v", roots, err)
	}
	if _, err := parseSandboxRoots_internal("/usr ro\n/bin ro\n/dev/null rw\nshm=none", fakeDevices_internal); err != nil {
		t.Fatalf("no final newline: %v", err)
	}
	// macOS's real minimal answer (nova-sandbox 691cb7d49 on a Mac) grants
	// /dev whole: refused, and trials are Linux-only
	if roots, err := parseSandboxRoots_internal(darwinRootsOutput_internal, fakeDevices_internal); err == nil || !strings.Contains(err.Error(), "/dev itself") {
		t.Fatalf("macOS's minimal answer admitted as %q (%v)", roots, err)
	}
	good := "/usr ro\n/dev/null rw\n"
	for name, out := range map[string]string{
		"empty":                    "",
		"no shm line":              good,
		"shm=host":                 good + "shm=host\n",
		"shm=private":              good + "shm=private\n",
		"shm=none not last":        good + "shm=none\n/bin ro\n",
		"shm=none twice":           good + "shm=none\nshm=none\n",
		"shm only":                 "shm=none\n",
		"blank line":               "/usr ro\n\n/dev/null rw\nshm=none\n",
		"two final newlines":       good + "shm=none\n\n",
		"trailing space":           "/usr ro \nshm=none\n",
		"shm trailing space":       good + "shm=none \n",
		"two spaces":               "/usr  ro\nshm=none\n",
		"a tab":                    "/usr\tro\nshm=none\n",
		"no mode":                  "/usr\nshm=none\n",
		"bad mode":                 "/usr rx\nshm=none\n",
		"upper mode":               "/usr RO\nshm=none\n",
		"relative path":            "usr ro\nshm=none\n",
		"unclean path":             "/usr/ ro\nshm=none\n",
		"dotted path":              "/usr/../opt ro\nshm=none\n",
		"opt":                      "/usr ro\n/opt ro\nshm=none\n",
		"under opt":                "/usr ro\n/opt/nova/sdk ro\nshm=none\n",
		"dev itself":               "/usr ro\n/dev ro\nshm=none\n",
		"dev shm rw":               "/usr ro\n/dev/shm rw\nshm=none\n",
		"dev shm ro":               "/usr ro\n/dev/shm ro\nshm=none\n",
		"under dev shm":            "/usr ro\n/dev/shm/x rw\nshm=none\n",
		"rw outside dev":           "/usr ro\n/tmp rw\nshm=none\n",
		"rw usr":                   "/usr rw\nshm=none\n",
		"rw dev path not a device": "/usr ro\n/dev/no-such-device-xyz rw\nshm=none\n",
	} {
		if roots, err := parseSandboxRoots_internal(out, fakeDevices_internal); err == nil {
			t.Errorf("%s: %q admitted as %q", name, out, roots)
		}
	}
}

// fakeDevices_internal is the device check of a unit test: /dev/null and
// /dev/tty are device files, nothing else is.
func fakeDevices_internal(p string) bool { return p == "/dev/null" || p == "/dev/tty" }

// linuxHost_internal is w on a Linux bench with Landlock ABI 6, yama
// ptrace_scope 1 and the fake device check: no host read decides a test.
func linuxHost_internal(w *OSReserveWall) *OSReserveWall {
	w.Config.GOOS, w.IsDevice = "linux", fakeDevices_internal
	w.LandlockABI = func() (int, error) { return 6, nil }
	w.PtraceScope = func() (int, error) { return 1, nil }
	return w
}

// darwinRootsOutput_internal is `nova-sandbox roots --system-roots minimal`
// on a Mac (nova-tools 691cb7d49).
const darwinRootsOutput_internal = `/usr ro
/bin ro
/sbin ro
/System ro
/Library ro
/private/etc ro
/private/var/select ro
/private/var/db/timezone ro
/dev ro
/Applications/Xcode.app/Contents ro
/dev/null rw
/dev/tty rw
shm=none
`

// Finding 1: nothing the attempt writes or causes is a fault on a trial.
// Its result.json fault, a reason's words (a toolchain not installed, a
// path outside PATHS, a rate limit), an exit of 125 to 127 or above 128,
// the wall's timeout: the head decides. Only the worker's evidence is a
// fault: a wall that could not start the harness, or the key proxy seeing
// the provider refuse.
func TestTrialHarnessOutcomeIsTheHeads(t *testing.T) {
	t.Parallel()
	j := Job{Trial: true, Kind: "work", Model: "m/x"}
	for name, out := range map[string]Outcome{
		"result.json fault":      {Result: "fault", Reason: "the toolchain is not installed"},
		"outside paths":          {Result: "fault", Reason: "change outside card paths"},
		"rate limit text":        {Result: "fault", Reason: "rate limited on m/x: 429 Too Many Requests"},
		"exit 125 sandbox words": {Result: "fault", Reason: "wall/binary fault (exit 125): SANDBOX REFUSED reason=x"},
		"killed":                 {Result: "fault", Reason: "harness killed with exit 137"},
		"refuted":                {Result: "fail", Reason: "refuted: the brief cannot be met"},
	} {
		if got := trialHarnessOutcome_internal(j, out, nil); got.Result != "ok" {
			t.Errorf("%s: %+v, want the head to decide (ok)", name, got)
		}
	}
	if got := trialHarnessOutcome_internal(j, Outcome{Result: "fault"}, &WallTimeoutError{Err: errors.New("timed out")}); got.Result != "ok" {
		t.Errorf("the wall's timeout: %+v, want the head to decide", got)
	}
	if got := trialHarnessOutcome_internal(j, Outcome{}, errors.New("nova-reserve failed before holding a slot")); got.Result != "fault" {
		t.Errorf("a wall that could not start: %+v, want a fault", got)
	}
	j.ProxyStatus = 429
	if got := trialHarnessOutcome_internal(j, Outcome{Result: "ok"}, nil); got.Result != "fault" || !strings.HasPrefix(got.Reason, "rate limited on m/x") {
		t.Errorf("the proxy's 429: %+v", got)
	}
	j.ProxyStatus = 503
	if got := trialHarnessOutcome_internal(j, Outcome{Result: "ok"}, nil); got.Result != "fault" {
		t.Errorf("the proxy's 503: %+v", got)
	}
}

// Finding 2: a trial's gate output is red, never a route fault or an infra
// fault: the candidate's code printing a shell's "not found" or exiting 125
// fails it. Reversed: the same run off a trial is read as a missing route.
func TestTrialGateOutputIsRed(t *testing.T) {
	t.Parallel()
	res := WallRunResult{ExitCode: 127, Output: []byte("sh: 1: zig: not found\n")}
	if route, _ := missingRoute_internal(res); route != "zig" {
		t.Fatalf("reversed: off a trial the output names route %q", route)
	}
	rec := JobRecord{PushedHead: testCommitSHA}
	for name, r := range map[string]WallRunResult{"not found": res, "exit 125": {ExitCode: 125, Output: []byte("SANDBOX REFUSED reason=x")}, "exit 137": {ExitCode: 137}} {
		if out, red, _ := trialGateOutcome_internal(rec, doneWhenGate, "zig build test", time.Minute, r, nil); !red || out.Result != "fail" {
			t.Errorf("%s: %+v, want red", name, out)
		}
	}
	if out, _, _ := trialGateOutcome_internal(rec, doneWhenGate, "zig build test", time.Minute, WallRunResult{}, &WallTimeoutError{Err: errors.New("killed")}); out.Result != "fail" {
		t.Errorf("a timeout: %+v, want red", out)
	}
	if out, _, _ := trialGateOutcome_internal(rec, doneWhenGate, "zig build test", time.Minute, WallRunResult{}, ErrNoSlot); out.Result != "fault" {
		t.Errorf("no slot: %+v, want the bench's fault", out)
	}
	// through the step: a DONE-WHEN whose run says its program is not found
	w := newRefereeWall_internal()
	w.notRun = map[string]bool{"zig build test": true}
	r, id := trialRunner_internal(t, w, Referee{})
	if got := trialStep_internal(t, r, id, []string{"zig build test"}, false); got.Outcome.Result != "fail" {
		t.Fatalf("a trial DONE-WHEN printing not found: %+v, want red", got.Outcome)
	}
}

// Finding 1, retries: a trial attempt starts from the pinned base, never an
// earlier attempt's head, with no finding; the referee's budget (twice with
// the base's run) is reserved out of the harness's time; and the head is
// judged on the pinned base, no stream merged in.
func TestTrialStartsFromThePinnedBase(t *testing.T) {
	t.Parallel()
	info := TakeInfo{Consumer: "p1.w2", Kind: "work", Isolation: IsolationTrial, Referee: "./dispatch", RefereeBaseRed: true, PriorHead: testCommitSHA, Finding: "do x", BaseSHA: testPriorSHA, Deadline: 7200}
	job, rec := buildJob_internal(NextResponse{}, info, "/w/jobs/p1.w2", "", time.Unix(1000, 0))
	if job.PriorHead != "" || job.Finding != "" || rec.PriorHead != "" {
		t.Fatalf("job prior %q finding %q record prior %q: want the pinned base and no finding", job.PriorHead, job.Finding, rec.PriorHead)
	}
	if job.Deadline != 7200*time.Second-2*TrialRefereeBudget || !rec.RefereeBaseRed {
		t.Fatalf("harness deadline %s: want the card's less twice the referee's budget", job.Deadline)
	}
	w := newRefereeWall_internal()
	r, id := trialRunner_internal(t, w, Referee{})
	r.Git.(*trialGit_internal).rebasedSHA = strings.Repeat("9", 40)
	if got := trialStep_internal(t, r, id, nil, false); got.Outcome.Head != testCommitSHA {
		t.Fatalf("head %s: want the attempt's own, no stream merged in", got.Outcome.Head)
	}
}

// Finding 5: the referee has its own budget. A plan too big for it, a judge
// timed out or killed (137), the budget gone: the bench's fault. A
// candidate whose output runs over every case's bound: red.
func TestTrialRefereeOwnBudget(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*refereeWall_internal){
		"plan too big":  func(w *refereeWall_internal) { w.buildSeconds = int(TrialRefereeBudget / time.Second) },
		"judge timeout": func(w *refereeWall_internal) { w.judgeTimeout = true },
		"judge 137":     func(w *refereeWall_internal) { w.judgeExit = 137 },
		"judge 126":     func(w *refereeWall_internal) { w.judgeExit = 126 },
	} {
		w := newRefereeWall_internal()
		set(w)
		r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
		if got := trialStep_internal(t, r, id, nil, true); got.Outcome.Result != "fault" {
			t.Errorf("%s: %+v, want the bench's fault", name, got.Outcome)
		}
	}
	w := newRefereeWall_internal()
	w.bigOutput = true
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	if got := trialStep_internal(t, r, id, nil, true); got.Outcome.Result != "fail" {
		t.Errorf("output over every case's bound: %+v, want red", got.Outcome)
	}
	if v := r.refereeRun_internal(context.Background(), JobRecord{Consumer: id}, Referee{Command: "./dispatch"}, t.TempDir(), testPriorSHA, "", nil, w, r.Git.(*trialGit_internal), 0); v.fault == "" {
		t.Errorf("no budget left (the base's run): %+v, want a fault, never a pass", v)
	}
}

// Findings 3 and 4: the probe refuses trial walls off Linux, below Landlock
// ABI 6 (its signal and abstract-socket scoping) and with yama's
// ptrace_scope 0; it answers again after sandboxProbeRetry. A toolchain
// the bench lacks is found before the attempt: a route fault naming it.
func TestTrialProbeBeforeTheAttempt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, set := range map[string]func(*OSReserveWall){
		"darwin":     func(w *OSReserveWall) { w.Config.GOOS = "darwin" },
		"landlock 5": func(w *OSReserveWall) { w.LandlockABI = func() (int, error) { return 5, nil } },
		"no yama":    func(w *OSReserveWall) { w.PtraceScope = func() (int, error) { return 0, nil } },
	} {
		fx := &trialExec_internal{}
		w := linuxHost_internal(&OSReserveWall{Exec: fx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
		set(w)
		if err := w.ProbeTrial(context.Background(), Job{Consumer: "c1", JobDir: dir, Trial: true}); !errors.Is(err, ErrNoMinimalRoots) {
			t.Errorf("%s: %v, want every trial wall refused", name, err)
		}
	}
	fx := &trialExec_internal{}
	w := linuxHost_internal(&OSReserveWall{Exec: fx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	var missing *TrialToolMissing
	if err := w.ProbeTrial(context.Background(), Job{Consumer: "c1", JobDir: dir, Trial: true, TrialRead: filepath.Join(dir, "zig-0.17.1")}); !errors.As(err, &missing) {
		t.Fatalf("a toolchain the bench lacks: %v", err)
	}
	r, id := trialRunner_internal(t, w, Referee{})
	job := Job{Consumer: id, Kind: "work", Repo: "o/r", Forge: "github", BaseSHA: testPriorSHA, JobDir: filepath.Join(r.RootDir, "jobs", id), WorktreeDir: filepath.Join(r.RootDir, "jobs", id, "repo"),
		Trial: true, TrialRead: filepath.Join(dir, "zig-0.17.1"), Deadline: time.Hour, CommitName: "n", CommitEmail: "e@x"}
	rec := JobRecord{Consumer: id, Kind: "work", Isolation: IsolationTrial}
	if err := r.stageStep_internal(context.Background(), &job, &rec); err == nil || rec.Outcome.Result != "fault" || !strings.HasPrefix(rec.Outcome.Reason, card.MissingRoute+" zig-0.17.1") {
		t.Fatalf("stage with the toolchain missing: %v %+v, want a route fault naming it", err, rec.Outcome)
	}
}

// trialProxy_internal is a key proxy whose upstream answers status with
// body, of content type ctype.
func trialProxy_internal(status int, ctype, body string) *KeyProxy {
	return &KeyProxy{
		Routes: map[string]ProxyRoute{"deepseek": {Name: "deepseek", UpstreamURL: "https://api.deepseek.com", AllowedHosts: []string{"api.deepseek.com"}, Key: func() (string, error) { return "sk-1", nil }}},
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			h := make(http.Header)
			h.Set("Content-Type", ctype)
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: h}, nil
		}),
	}
}

// trialRequest_internal is a request through the proxy's deepseek route
// with the placeholder key naming ident.
func trialRequest_internal(method, path, ident string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:1/deepseek"+path, strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer "+ProxyKey(ident))
	return r
}

// Proxy, review finding 2: a trial's provider status is bound to its
// run's token. A request naming the consumer without the token, or another
// consumer's token, records nothing for it; a trial reaches only the
// inference endpoints by POST (files, batches, models: 403, nothing
// recorded); a provider's error mid-stream and a missing key are recorded.
// Reversed: the bound token's own 503 is recorded.
func TestTrialProxyBindsStatusToTheWall(t *testing.T) {
	t.Parallel()
	p := trialProxy_internal(http.StatusServiceUnavailable, "application/json", `{}`)
	p.Bind("c1", "c1.secret")
	for name, req := range map[string]*http.Request{
		"typed consumer": trialRequest_internal(http.MethodPost, "/v1/chat/completions", "c1"),
		"forged token":   trialRequest_internal(http.MethodPost, "/v1/chat/completions", "c1.guess"),
		"files api":      trialRequest_internal(http.MethodPost, "/v1/files", "c1.secret"),
		"batches":        trialRequest_internal(http.MethodPost, "/v1/messages/batches", "c1.secret"),
		"models by GET":  trialRequest_internal(http.MethodGet, "/v1/models", "c1.secret"),
		"chat by GET":    trialRequest_internal(http.MethodGet, "/v1/chat/completions", "c1.secret"),
		"traversal":      trialRequest_internal(http.MethodPost, "/v1/messages/../files", "c1.secret"),
		"target host hint": func() *http.Request {
			r := trialRequest_internal(http.MethodPost, "/v1/files", "c1.secret")
			r.Header.Set("X-Target-Host", "api.deepseek.com:1")
			return r
		}(),
	} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: code %d, want 403", name, rec.Code)
		}
		if got := p.ConsumeStatus("c1"); got != 0 {
			t.Errorf("%s recorded %d for c1", name, got)
		}
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, trialRequest_internal(http.MethodPost, "/v1/chat/completions", "c1.secret"))
	if got := p.ConsumeStatus("c1"); got != http.StatusServiceUnavailable {
		t.Fatalf("reversed: the bound token's own 503 recorded %d", got)
	}
	sse := trialProxy_internal(http.StatusOK, "text/event-stream", "event: message_start\ndata: {}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n")
	sse.Bind("c2", "c2.secret")
	sse.ServeHTTP(httptest.NewRecorder(), trialRequest_internal(http.MethodPost, "/v1/messages", "c2.secret"))
	if got := sse.ConsumeStatus("c2"); got != http.StatusServiceUnavailable {
		t.Fatalf("an overloaded_error mid-stream recorded %d, want 503", got)
	}
	nokey := trialProxy_internal(http.StatusOK, "application/json", `{}`)
	route := nokey.Routes["deepseek"]
	route.Key = func() (string, error) { return "", nil }
	nokey.Routes["deepseek"] = route
	nokey.Bind("c3", "c3.secret")
	nokey.ServeHTTP(httptest.NewRecorder(), trialRequest_internal(http.MethodPost, "/v1/chat/completions", "c3.secret"))
	if got := nokey.ConsumeStatus("c3"); got != http.StatusServiceUnavailable {
		t.Fatalf("a missing key recorded %d, want 503 (the worker's evidence)", got)
	}
}

// Resume, finding 6: a trial's harness bound is computed from the record's
// DeadlineAt less the referee's reserve and the push, never from the
// resume's now with the receipt's whole deadline.
func TestTrialResumeKeepsTheReserve(t *testing.T) {
	t.Parallel()
	w := &boundWall_internal{}
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	info := TakeInfo{Consumer: id, Kind: "work", Isolation: IsolationTrial, Referee: "./dispatch", Deadline: 7200, BaseSHA: testPriorSHA}
	job, rec := buildJob_internal(NextResponse{}, info, filepath.Join(r.RootDir, "jobs", id), "", time.Unix(1000, 0))
	if rec.TrialReserve != int64(TrialRefereeBudget/time.Second) || rec.DeadlineAt != 1000+7200 {
		t.Fatalf("record reserve %d deadline %d", rec.TrialReserve, rec.DeadlineAt)
	}
	// the worker restarts at 1600 (the clock): the receipt's whole deadline
	// would give the harness 7200 s less the reserve again
	job, _ = buildJob_internal(NextResponse{}, info, job.JobDir, "", time.Unix(1600, 0))
	if _, err := r.runStep_internal(context.Background(), job, &rec); err != nil {
		t.Fatal(err)
	}
	if want := time.Duration(1000+7200-1600)*time.Second - TrialRefereeBudget - r.Timeouts.Push; w.timeout != want {
		t.Fatalf("harness bound %s after a resume, want %s (DeadlineAt less the reserve and the push)", w.timeout, want)
	}
}

// boundWall_internal records the harness's bound and runs nothing.
type boundWall_internal struct {
	cr2Wall
	timeout time.Duration
}

func (w *boundWall_internal) RunHarness(_ context.Context, _ Job, _, _ []string, timeout time.Duration) (WallRunResult, error) {
	w.timeout = timeout
	return WallRunResult{}, nil
}

// Hard bounds, finding 4: a 60 s case's wall carries the reaper inside the
// slot with --bound 1m0s, so it is killed 60 s after it starts, the slot
// wait apart; the reaper's own exit at its bound is the wall's timeout.
func TestTrialCaseKilledAtItsBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fx := &trialExec_internal{}
	w := linuxHost_internal(&OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReserveWait: 5 * time.Second}})
	if _, err := w.RunWalled(context.Background(), Job{Consumer: "c1", JobDir: dir, WorktreeDir: dir}, []string{"./cand"}, nil, nil, 60*time.Second, 0); err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(fx.cmds[0].Argv, " ")
	if !strings.Contains(argv, "--wait 5s --why c1 -- /usr/local/bin/nova-sprint "+ReapArg+" --bound 1m0s -- ") {
		t.Fatalf("argv %s: want the 60 s bound inside the slot", argv)
	}
	fx.res = edge.Result{ExitCode: reapBoundExit, Stderr: reapBoundMarker + " (1m0s)\n"}
	_, err := w.RunWalled(context.Background(), Job{Consumer: "c1", JobDir: dir, WorktreeDir: dir}, []string{"./cand"}, nil, nil, 60*time.Second, 0)
	var own *WallTimeoutError
	if !errors.As(err, &own) {
		t.Fatalf("the reaper's bound: %v, want the wall's timeout", err)
	}
}

// Findings 5 and 9: a trial's head is collected, never pushed; and a
// configuration error is a route fault the first time, never a plain one.
func TestTrialNoPushAndConfigFaults(t *testing.T) {
	t.Parallel()
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	if err := os.MkdirAll(filepath.Join(jobDir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.RootDir, RemotesDir), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := JobRecord{Consumer: id, Kind: "work", Repo: "o/r", Forge: "github", Branch: "sprint/s1/p1", BaseSHA: testPriorSHA, Isolation: IsolationTrial}
	if err := os.WriteFile(filepath.Join(r.RootDir, RemotesDir, id), []byte(recordRemote_internal(rec)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := r.harvestWorkHead_internal(context.Background(), Job{Consumer: id, Kind: "work", JobDir: jobDir, BaseSHA: testPriorSHA, Trial: true}, &rec, Outcome{Result: "ok"})
	if g := r.Git.(*trialGit_internal); out.Result != "ok" || out.Head != testCommitSHA || len(g.pushLog) != 0 || rec.PushedHead != "" {
		t.Fatalf("a trial's head: %+v, %d pushes, pushed %q: want ok at the collected head and no push", out, len(g.pushLog), rec.PushedHead)
	}
	got := trialHarnessOutcome_internal(Job{Trial: true}, Outcome{}, &TrialConfigError{Why: "harness codex reaches its provider with its own login"})
	if got.Result != "fault" || !strings.HasPrefix(got.Reason, card.MissingRoute+" trial-config ") {
		t.Fatalf("an open-network harness: %+v, want a route fault", got)
	}
	w := newRefereeWall_internal()
	w.buildSeconds = int(TrialRefereeBudget / time.Second)
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	if got := trialStep_internal(t, r, id, nil, true); !strings.HasPrefix(got.Outcome.Reason, card.MissingRoute+" trial-config ") {
		t.Fatalf("a referee plan over its budget: %+v, want a route fault", got.Outcome)
	}
}

// Finding 7: a trial's stream gates run at its pinned base at staging, the
// verdict kept per base, and the test step reads it, never running the base
// again (the candidate cannot starve it).
func TestTrialBaseGatesAtStaging(t *testing.T) {
	t.Parallel()
	w := newRefereeWall_internal()
	w.res = map[string]WallRunResult{"head make lint": {ExitCode: 2, Output: []byte("lint red")}}
	r, id := trialRunner_internal(t, w, Referee{})
	j := Job{Consumer: id, Repo: "o/r", BaseSHA: testPriorSHA, StreamGates: []string{"make lint"}, Trial: true}
	got, err := r.trialBaseGates_internal(context.Background(), j)
	if err != nil || got["make lint"] != true {
		t.Fatalf("base verdicts %v %v: want make lint red at the base", got, err)
	}
	runs := len(w.ran())
	if again, err := r.trialBaseGates_internal(context.Background(), j); err != nil || !again["make lint"] || len(w.ran()) != runs {
		t.Fatalf("a second card on the same base ran the gate again: %v %v", again, err)
	}
	rec := JobRecord{Consumer: id, Repo: "o/r", BaseSHA: testPriorSHA, Isolation: IsolationTrial, BaseGates: got}
	base, out, why := r.baseGateRed_internal(context.Background(), Job{Trial: true}, rec, []string{"make lint"})
	if base != testPriorSHA || !out["make lint"] || why != "" || len(w.ran()) != runs {
		t.Fatalf("the test step's base verdict: %s %v %q, %d runs (want %d)", base, out, why, len(w.ran()), runs)
	}
}
