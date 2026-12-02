package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	tmu       sync.Mutex
	exports   []string // "<rev> <dir>"
	collected []Collected
}

func (g *trialGit_internal) StageSnapshot(_ context.Context, j Job, clone string) (Staged, error) {
	return Staged{Head: j.BaseSHA}, g.ExportTree(context.Background(), clone, j.BaseSHA, j.WorktreeDir)
}

func (g *trialGit_internal) CollectSnapshot(_ context.Context, c Collected) (string, []string, error) {
	g.tmu.Lock()
	g.collected = append(g.collected, c)
	g.tmu.Unlock()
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
	r, err := NewRunner(Runner{Now: clock.now, Sleep: noSleep_internal, Host: "vision", RootDir: t.TempDir(), Sprint: &cr2Sprint{}, Wall: wall, Git: g, DefaultHarness: &ScriptHarness{}, Warn: func(string) {},
		TrialListen: func(*KeyProxy) (string, func(), error) { return "127.0.0.1:7778", func() {}, nil },
		Proxy:       NewKeyProxy([]Provider{{Name: "deepseek", Upstream: "https://api.deepseek.com", Host: "api.deepseek.com"}}, func(string) (string, bool) { return "sk-1", true })})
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
	rec, jobDir := trialRecord_internal(t, r, id, doneWhen, required)
	if err := r.rebaseAndTestStep_internal(context.Background(), jobDir, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// trialStage_internal runs the referee's staging check of id on r (the
// record trialStep_internal judges), and returns the record and its error.
func trialStage_internal(t *testing.T, r *Runner, id string) (JobRecord, error) {
	t.Helper()
	rec, jobDir := trialRecord_internal(t, r, id, nil, true)
	err := r.refereeStage_internal(context.Background(), jobDir, &rec)
	return rec, err
}

// trialRecord_internal is id's harvested ok trial work record on base
// testPriorSHA, written, and its job directory.
func trialRecord_internal(t *testing.T, r *Runner, id string, doneWhen []string, required bool) (JobRecord, string) {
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
	return rec, jobDir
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
		if c.tag == "launch" && (len(c.reads) != 0 || filepath.Base(filepath.Dir(c.j.TrialInputs["repo"])) != "built") {
			t.Errorf("a launch reads %q with inputs %v, want no read and the built tree copied in", c.reads, c.j.TrialInputs)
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

// With BaseRed the referee must be red at the untouched base, checked at
// staging before the attempt starts: red lets it start (kept, so a second
// card on the base does not run it again), green is a configuration's
// (TrialConfigError: the card is held, no attempt spent). The head's step
// runs only the head.
func TestTrialRefereeBaseRed(t *testing.T) {
	t.Parallel()
	w := newRefereeWall_internal()
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	rec, err := trialStage_internal(t, r, id)
	if err != nil || rec.RefereeBase != "red" {
		t.Fatalf("red at the base: %v base %q", err, rec.RefereeBase)
	}
	n := len(w.calls)
	if _, err := trialStage_internal(t, r, id); err != nil || len(w.calls) != n+2 || w.calls[n].tag != "stage" || w.calls[n+1].tag != "plan" {
		t.Fatalf("the base's red again: %v, %d more calls, want it kept (the plan's fit alone checked)", err, len(w.calls)-n)
	}
	n = len(w.calls)
	if rec := trialStep_internal(t, r, id, nil, true); rec.Outcome.Result != "ok" || len(w.calls) != n+6 {
		t.Fatalf("green at the head: got %+v after %d calls, want ok from the head's run alone", rec.Outcome, len(w.calls)-n)
	}
	w = newRefereeWall_internal()
	w.answer = func(_, key string) string { return "EXPECTED-" + key } // the base answers too
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	var ce *TrialConfigError
	if _, err := trialStage_internal(t, r, id); !errors.As(err, &ce) || !strings.Contains(ce.Why, "green at the untouched base") {
		t.Fatalf("green at the base too: %v, want a configuration's refusal naming the referee", err)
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
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", GOOS: "linux"}})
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
		w := linuxHost_internal(t, &OSReserveWall{Exec: kase, Env: noPathEnv_internal, ProbeNow: func() time.Time { return clock }, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", GOOS: "linux"}})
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
	// the trial-assets play's marker at a cache's top passes by its exact
	// name; reversed, the same module file deeper in is refused
	cache := filepath.Join(t.TempDir(), "gomodcache-schema")
	if err := os.MkdirAll(filepath.Join(cache, ".nova-schema"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, ".nova-schema", "go.mod"), []byte("module github.com/mas-bandwidth/schema\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j.TrialRead = cache
	if _, err := trialReads_internal(WallConfig{MinimalRoots: testRoots_internal}, j); err != nil {
		t.Fatalf("the play's marker: %v", err)
	}
	deeper := filepath.Join(t.TempDir(), "gomodcache-other")
	if err := os.MkdirAll(filepath.Join(deeper, "x", ".nova-schema"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deeper, "x", ".nova-schema", "go.mod"), []byte("module github.com/mas-bandwidth/schema\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j.TrialRead = deeper
	if _, err := trialReads_internal(WallConfig{MinimalRoots: testRoots_internal}, j); err == nil {
		t.Fatal("a mas-bandwidth module under a marker-named directory deeper in was granted")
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

// fakeGates_internal are the unit tests' slot gates, by path: a wall
// command naming --gate <path> arrives there (arriveAtGate_internal) and
// runs only once the worker lets it go, as the reaper does.
var fakeGates_internal sync.Map // path -> chan chan bool

// fakeGate_internal is SlotGate over fakeGates_internal.
type fakeGate_internal struct{}

func (fakeGate_internal) Make(path string) error {
	fakeGates_internal.Store(path, make(chan chan bool, 1))
	return nil
}

func (fakeGate_internal) Await(path string, done <-chan struct{}) (func(bool) error, bool) {
	v, ok := fakeGates_internal.Load(path)
	if !ok {
		return nil, false
	}
	select {
	case reply := <-v.(chan chan bool):
		return func(start bool) error { reply <- start; return nil }, true
	case <-done:
		return nil, false
	}
}

// arriveAtGate_internal is a reaper at the gate at path: true when the
// worker lets its command start (true too for a path no gate was made at:
// a test's own wall).
func arriveAtGate_internal(path string) bool {
	v, ok := fakeGates_internal.Load(path)
	if !ok {
		return true
	}
	reply := make(chan bool, 1)
	v.(chan chan bool) <- reply
	return <-reply
}

// trialExec_internal records every command and runs none.
type trialExec_internal struct {
	mu         sync.Mutex
	cmds       []edge.Cmd
	res        edge.Result // every wall command's answer
	sudo       []string    // the sudo commands run: the trial users' probe and resets
	oldSandbox bool        // its nova-sandbox has no roots verb
	sharedShm  bool        // it reports shm=host
	noShmLine  bool        // it reports no shm= line
	privateShm bool        // it reports shm=private, which no nova-sandbox does
	probes     int
	noSlot     bool // nova-reserve finds no slot: its wall never reaches the reaper
}

func (e *trialExec_internal) Run(_ context.Context, c edge.Cmd) (edge.Result, error) {
	if e.noSlot && slices.Contains(c.Argv, "-u") && slices.Contains(c.Argv, "run") {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.cmds = append(e.cmds, c)
		return edge.Result{ExitCode: 1, Stderr: "nova-reserve: no slot within 5s\n"}, nil
	}
	if i := slices.Index(c.Argv, "--gate"); i >= 0 && i+1 < len(c.Argv) && !arriveAtGate_internal(c.Argv[i+1]) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.cmds = append(e.cmds, c)
		return edge.Result{ExitCode: reapGateExit, Stderr: reapGateMarker + "\n"}, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(c.Argv) > 0 && c.Argv[0] == "sudo" && !slices.Contains(c.Argv, "-u") || len(c.Argv) > 0 && c.Argv[0] == "sudo" && slices.Contains(c.Argv, "-l") { // the trial users' probe (sudo -l) and resets
		e.sudo = append(e.sudo, strings.Join(c.Argv, " "))
		return edge.Result{}, nil
	}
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
	if slices.Contains(c.Argv, "sudo") {
		e.sudo = append(e.sudo, "the wall")
	}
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
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, LookPath: look, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReadPaths: []string{sdk}, SDKRoots: []string{sdk}, WorkRoot: "/w/clones", MirrorRoot: "/w/mirror", GOOS: "linux"}})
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
		w := linuxHost_internal(t, &OSReserveWall{Exec: fx, LookPath: look, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", GOOS: "linux"}})
		if _, err := w.RunHarness(context.Background(), g, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute); err == nil || !strings.Contains(err.Error(), "never reads") || len(fx.cmds) != 0 {
			t.Errorf("a --trial-read of %s reaches the referee's directory: want a refusal before the wall, got %v and %d commands", grant, err, len(fx.cmds))
		}
	}
	rx := &trialExec_internal{}
	rw := linuxHost_internal(t, &OSReserveWall{Exec: rx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReadPaths: []string{sdk}, NetDeny: true, GOOS: "linux"}})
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
	opt := filepath.Join(base, "opt", "sdk", "bin") // a bench SDK's bin the wall cannot read
	exe_internal(t, filepath.Join(opt, "go"))
	system := []string{resolvePath_internal(distro)}
	env := []string{"PATH=" + opt + string(os.PathListSeparator) + distro}
	path, err := trialPathIn_internal(env, []string{goroot}, "go", system)
	if err != nil || !strings.HasPrefix(path, goroot+string(os.PathListSeparator)+filepath.Join(goroot, "bin")) || strings.Contains(path, opt) {
		t.Fatalf("granted go: PATH %q %v, want the toolchain's directories first and no unreadable entry", path, err)
	}
	if _, err := trialPathIn_internal(env, nil, "go", system); err == nil || !strings.Contains(err.Error(), filepath.Join(distro, "go")) {
		t.Fatalf("a go trial, go not granted, the distro's on PATH: want a refusal naming it, got %v", err)
	}
	var ce *TrialConfigError
	if _, err := trialPathIn_internal(env, nil, "go", system); !errors.As(err, &ce) {
		t.Fatalf("the refusal is a configuration's: %v", err)
	}
	// the rehearsal's case: a zig trial on a bench with a distro go (or
	// java) is no toolchain of the trial's: not checked
	if _, err := trialPathIn_internal(env, []string{zig}, "zig", system); err != nil {
		t.Fatalf("a zig trial beside a distro go: %v", err)
	}
	if _, err := trialPathIn_internal(nil, []string{goroot, sdkBin}, "go", system); err == nil || !strings.Contains(err.Error(), "zig") {
		t.Fatalf("the SDK's bin links to zig, not granted: want a refusal, got %v", err)
	}
	if _, err := trialPathIn_internal(nil, []string{goroot, sdkBin, zig}, "go", system); err != nil {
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
	if _, err := trialStage_internal(t, r, id); err != nil {
		t.Fatal(err)
	}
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
	env, err := trialToolEnv_internal(nil, t.TempDir(), tree, nil, "")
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
	env, _ = trialToolEnv_internal(nil, t.TempDir(), tree, nil, "")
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
func linuxHost_internal(t *testing.T, w *OSReserveWall) *OSReserveWall {
	t.Helper()
	w.Config.GOOS, w.IsDevice = "linux", fakeDevices_internal
	w.TrialUsers = fakeTrialUsers_internal(t)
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
	for name, err := range map[string]error{"a refusal": fmt.Errorf("%w: refused", ErrBeforeStart), "no slot": ErrNoSlot} {
		if got := trialHarnessOutcome_internal(j, Outcome{}, err); got.Result != "fault" {
			t.Errorf("%s before the harness started: %+v, want the bench's fault", name, got)
		}
	}
	// once it started nothing of the provider decides: no proxy status
	// reaches the outcome, and an error after the start is the head's to judge
	for _, status := range []int{429, 502, 503} {
		j.ProxyStatus = status
		if got := trialHarnessOutcome_internal(j, Outcome{Result: "fault", Reason: "provider HTTP 503"}, nil); got.Result != "ok" {
			t.Errorf("proxy status %d: %+v, want the head to decide", status, got)
		}
	}
	if got := trialHarnessOutcome_internal(j, Outcome{}, errors.New("the exec failed after the start")); got.Result != "ok" {
		t.Errorf("an error after the start: %+v, want the head to decide", got)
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
	if job.Deadline != 7200*time.Second-TrialRefereeBudget || !rec.RefereeBaseRed {
		t.Fatalf("harness deadline %s: want the card's less the referee's budget (the base's run is at staging)", job.Deadline)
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
	if v := r.refereeRun_internal(context.Background(), JobRecord{Consumer: id}, Referee{Command: "./dispatch"}, t.TempDir(), testPriorSHA, "", nil, w, r.Git.(*trialGit_internal), 0, refereeOpt_internal{}); v.fault == "" {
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
		w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
		set(w)
		if err := w.ProbeTrial(context.Background(), Job{Consumer: "c1", JobDir: dir, Trial: true}); !errors.Is(err, ErrNoMinimalRoots) {
			t.Errorf("%s: %v, want every trial wall refused", name, err)
		}
	}
	fx := &trialExec_internal{}
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	var missing *TrialToolMissing
	if err := w.ProbeTrial(context.Background(), Job{Consumer: "c1", JobDir: dir, Trial: true, TrialRead: filepath.Join(dir, "zig-0.17.1")}); !errors.As(err, &missing) {
		t.Fatalf("a toolchain the bench lacks: %v", err)
	}
	// the disk: a bench short of space refuses before staging; reversed, room enough passes
	full := linuxHost_internal(t, &OSReserveWall{Exec: &trialExec_internal{}, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	full.TrialUsers.FreeBytes = func(string) (uint64, error) { return trialMinFreeBytes - 1, nil }
	if err := full.ProbeTrial(context.Background(), Job{Consumer: "c1", JobDir: dir, Trial: true}); err == nil || !strings.Contains(err.Error(), "bytes free") {
		t.Fatalf("a full disk: %v, want a refusal before staging", err)
	}
	full.TrialUsers.FreeBytes = func(string) (uint64, error) { return trialMinFreeBytes + trialDiskCap, nil }
	if err := full.ProbeTrial(context.Background(), Job{Consumer: "c1", JobDir: dir, Trial: true}); err != nil {
		t.Fatalf("room enough: %v", err)
	}
	r, id := trialRunner_internal(t, w, Referee{})
	job := Job{Consumer: id, Kind: "work", Repo: "o/r", Forge: "github", BaseSHA: testPriorSHA, JobDir: filepath.Join(r.RootDir, "jobs", id), WorktreeDir: filepath.Join(r.RootDir, "jobs", id, "repo"),
		Trial: true, TrialRead: filepath.Join(dir, "zig-0.17.1"), Deadline: time.Hour, CommitName: "n", CommitEmail: "e@x", Model: "deepseek/deepseek-v4"}
	rec := JobRecord{Consumer: id, Kind: "work", Isolation: IsolationTrial}
	if err := r.stageStep_internal(context.Background(), &job, &rec); err == nil || rec.Outcome.Result != "fault" || !strings.HasPrefix(rec.Outcome.Reason, card.MissingRoute+" zig-0.17.1") {
		t.Fatalf("stage with the toolchain missing: %v %+v, want a route fault naming it", err, rec.Outcome)
	}
	// fourth review, finding 5: a model that names no route exactly (a
	// loose prefix, no route part) is a configuration's route fault at
	// staging, before the start
	for _, model := range []string{"deepseek-v4", "deep/deepseek-v4", "deepseekx/v4"} {
		job.Model, rec = model, JobRecord{Consumer: id, Kind: "work", Isolation: IsolationTrial}
		if err := r.stageStep_internal(context.Background(), &job, &rec); err == nil || rec.Outcome.Result != "fault" || !strings.Contains(rec.Outcome.Reason, "trial-config") || !strings.Contains(rec.Outcome.Reason, "names no provider route") || rec.TrialStarted {
			t.Fatalf("model %q: %v %+v, want a trial-config route fault before the start", model, err, rec.Outcome)
		}
	}
	if p, ok := r.trialProvider_internal("deepseek/deepseek-v4"); !ok || p != "deepseek" {
		t.Fatalf("reversed: the exact route: %q %v", p, ok)
	}
}

// trialProxy_internal is a key proxy whose upstream answers status with
// body, of content type ctype.
func trialProxy_internal(status int, ctype, body string) *KeyProxy {
	return &KeyProxy{
		Strict: true,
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
	p.Bind("p1.w1", "p1.w1.secret") // a consumer id holds a dot: the ident is never split
	for name, req := range map[string]*http.Request{
		"typed consumer":   trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1.w1"),
		"bare placeholder": trialRequest_internal(http.MethodPost, "/v1/chat/completions", ""),
		"forged token":     trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1.w1.guess"),
		"prefix of it":     trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1"),
		"files api":        trialRequest_internal(http.MethodPost, "/v1/files", "p1.w1.secret"),
		"batches":          trialRequest_internal(http.MethodPost, "/v1/messages/batches", "p1.w1.secret"),
		"models by GET":    trialRequest_internal(http.MethodGet, "/v1/models", "p1.w1.secret"),
		"chat by GET":      trialRequest_internal(http.MethodGet, "/v1/chat/completions", "p1.w1.secret"),
		"traversal":        trialRequest_internal(http.MethodPost, "/v1/messages/../files", "p1.w1.secret"),
	} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: code %d, want 403", name, rec.Code)
		}
		for _, job := range []string{"p1.w1", "p1", ""} {
			if got := p.ConsumeStatus(job); got != 0 {
				t.Errorf("%s recorded %d for %q", name, got, job)
			}
		}
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1.w1.secret"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("reversed: the bound token's own request: code %d", rec.Code)
	}
	p.Unbind("p1.w1")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1.w1.secret"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a run's token after its end: code %d, want 403", rec.Code)
	}
	sse := trialProxy_internal(http.StatusOK, "text/event-stream", "event: message_start\ndata: {}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n")
	sse.Bind("p2.w1", "p2.w1.secret")
	sse.ServeHTTP(httptest.NewRecorder(), trialRequest_internal(http.MethodPost, "/v1/messages", "p2.w1.secret"))
	if got := sse.ConsumeStatus("p2.w1"); got != http.StatusServiceUnavailable {
		t.Fatalf("an overloaded_error mid-stream recorded %d, want 503 (logged health; it decides no trial)", got)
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
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReserveWait: 5 * time.Second}})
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
	// after the start a plan over its budget is nothing scoreable: a fail
	// at the report, never a hold
	stepped := trialStep_internal(t, r, id, nil, true)
	stepped.TrialStarted = true
	if stepped.Outcome.Result != "fault" || !strings.Contains(stepped.Outcome.Reason, "plan needs") || r.trialFinal_internal(stepped).Outcome.Result != "fail" {
		t.Fatalf("a referee plan over its budget after the start: %+v, want a fail at the report", stepped.Outcome)
	}
	// at staging (the base's run) it is a configuration's
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	var ce *TrialConfigError
	if _, err := trialStage_internal(t, r, id); !errors.As(err, &ce) || !strings.Contains(ce.Why, "plan needs") {
		t.Fatalf("a referee plan over its budget at staging: %v, want a configuration's refusal", err)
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
	j := Job{Consumer: id, Repo: "o/r", BaseSHA: testPriorSHA, StreamGates: []string{"make lint", "make vet"}, Trial: true}
	got, err := r.trialBaseGates_internal(context.Background(), j)
	if err != nil || got["make lint"] != true || got["make vet"] != false {
		t.Fatalf("base verdicts %v %v: want make lint red and make vet green at the base", got, err)
	}
	// only green is kept (fourth review, finding 3): the red gate runs again
	// on the next attempt, the green one does not
	runs := len(w.ran())
	if again, err := r.trialBaseGates_internal(context.Background(), j); err != nil || !again["make lint"] || again["make vet"] || len(w.ran()) != runs+1 || w.ran()[runs] != "head make lint" {
		t.Fatalf("a second attempt on the same base: %v %v, runs %q after %d, want only make lint again", again, err, w.ran(), runs)
	}
	runs = len(w.ran())
	rec := JobRecord{Consumer: id, Repo: "o/r", BaseSHA: testPriorSHA, Isolation: IsolationTrial, BaseGates: got}
	base, out, why := r.baseGateRed_internal(context.Background(), Job{Trial: true}, rec, []string{"make lint"})
	if base != testPriorSHA || !out["make lint"] || why != "" || len(w.ran()) != runs {
		t.Fatalf("the test step's base verdict: %s %v %q, %d runs (want %d)", base, out, why, len(w.ran()), runs)
	}
}

// fakeTrialUsers_internal is a bench's trial users under a temporary root:
// its tools and directories exist, trialK is this process's own uid and gid
// (so a unit test's chgrp and owner checks hold), two slots.
func fakeTrialUsers_internal(t *testing.T) *TrialUsers {
	t.Helper()
	root := t.TempDir()
	tu := &TrialUsers{Root: filepath.Join(root, "var"), Bin: filepath.Join(root, "bin"), LockDir: filepath.Join(root, "locks"), Home: filepath.Join(root, "home"), Slots: 2,
		LookupUser: func(string) (int, error) { return os.Getuid(), nil }, LookupGroup: func(string) (int, error) { return os.Getgid(), nil },
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Gate: fakeGate_internal{}}
	for _, d := range []string{tu.Bin, filepath.Join(tu.Root, "in"), filepath.Join(tu.Root, "out")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"nova-sandbox", "nova-trial-reset", "opencode"} {
		if err := os.WriteFile(filepath.Join(tu.Bin, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tu
}

// Every started attempt is scored (Glenn's final design). A fault after
// the start (the worker could not judge it), a route fault found only after
// the start included, is a fail, nothing scoreable; before the start a
// fault and a route fault stand. The provider's health never touches a
// started attempt: its result stands whether the attempt's own traffic
// drew 503s or the worker's gate found the provider down during the run,
// with the real health record and key proxy wired (so it can fail).
func TestTrialFinalScoresEveryStartedAttempt(t *testing.T) {
	t.Parallel()
	r, _ := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	rec := JobRecord{Kind: "work", Isolation: IsolationTrial, TrialStarted: true, RunStartedAt: 1500, TrialProvider: "deepseek"}
	for _, why := range []string{"referee did not run: the judge exited 137", trialConfigReason_internal("the referee is green at the base"), "staging fault: an export failed"} {
		rec.Outcome = Outcome{Result: "fault", Reason: why}
		if got := r.trialFinal_internal(rec).Outcome; got.Result != "fail" || !strings.Contains(got.Reason, "nothing scoreable") || !strings.Contains(got.Reason, why) {
			t.Fatalf("a fault after the start (%s): %+v, want a fail naming it", why, got)
		}
	}
	pre := rec
	pre.TrialStarted = false
	for _, why := range []string{"the harness did not start: no slot", trialConfigReason_internal("no referee directory")} {
		pre.Outcome = Outcome{Result: "fault", Reason: why}
		if got := r.trialFinal_internal(pre).Outcome; got != pre.Outcome {
			t.Fatalf("a fault before the start: %+v, want it to stand", got)
		}
	}
	r.Health, r.Proxy = &ProviderHealth{}, trialProxy_internal(http.StatusServiceUnavailable, "application/json", `{}`)
	health, now := r.Health, r.Now
	r.Proxy.OnUpstream = func(route string, ok bool) { health.Observe(route, ok, now()) }
	down := false
	r.ProbeProvider = func(context.Context, string) error {
		if down {
			return errors.New("HTTP 503")
		}
		return nil
	}
	reprobe := func() {
		r.Health.mu.Lock()
		r.Health.last = time.Time{} // the next probe is due
		r.Health.mu.Unlock()
		r.probeHealth_internal(context.Background(), "vision.ds")
	}
	reprobe()
	// the attempt's own 503s through its run's proxy: the gate never hears
	// them (fifth review, 9a)
	run := &KeyProxy{Strict: true, Parent: r.Proxy}
	run.Bind("p1.w1", "p1.w1.secret")
	for range 3 {
		w := httptest.NewRecorder()
		run.ServeHTTP(w, trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1.w1.secret"))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("the attempt's request: %d, want the provider's 503 through the run's proxy", w.Code)
		}
	}
	if r.providerDown_internal("deepseek") {
		t.Fatal("the attempt's own 503s put the provider down at the gate")
	}
	// the gate does go down (the worker's own probe), live: a take now
	// is given back; and the started attempt's result still stands
	down = true
	reprobe()
	if why := r.trialTakeGate_internal(TakeInfo{Kind: "work", Isolation: IsolationTrial, Model: "deepseek/deepseek-v4"}); !strings.Contains(why, "provider deepseek is down") {
		t.Fatalf("the gate during the outage: %q, want a take given back", why)
	}
	// and at the start itself (MarkStart: ~down), for a take whose staging
	// outlasted the provider's health: no start, a fault before it
	jrec := JobRecord{Kind: "work", Isolation: IsolationTrial}
	if err := r.markTrialStart_internal(context.Background(), Job{JobDir: t.TempDir(), Model: "deepseek/deepseek-v4", Consumer: "p1.w2"}, &jrec); !errors.Is(err, ErrBeforeStart) || jrec.TrialStarted || !strings.Contains(err.Error(), "provider deepseek is down") {
		t.Fatalf("the start marked during the outage: %v, started %v: want no start, a fault before it", err, jrec.TrialStarted)
	}
	for _, res := range []Outcome{{Result: "fail", Reason: "tests red"}, {Result: "ok", Head: testCommitSHA}} {
		rec.Outcome = res
		if got := r.trialFinal_internal(rec).Outcome; got != res {
			t.Fatalf("a run during an outage: %+v, want %+v to stand", got, res)
		}
	}
}

// A worker that cannot go on with a started trial (its restart found the
// job unreadable) gives it to the store with nova-sprint release, which
// scores it a fail when its start's cursor is written (verbs'
// TestTrialReleaseScoresAStartedAttempt) and gives it back free when not;
// nothing of it is pushed.
func TestTrialReleaseScoresAStartedAttempt(t *testing.T) {
	t.Parallel()
	sp := &cr2Sprint{}
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	r.Sprint = sp
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	rec := JobRecord{Consumer: id, Kind: "work", Row: "vision.ds", Repo: "o/r", Forge: "github", Gen: 1, Epoch: 1, BaseSHA: testPriorSHA, Isolation: IsolationTrial, TrialStarted: true, State: JobRunning}
	if err := WriteJobRecord(jobDir, rec); err != nil {
		t.Fatal(err)
	}
	r.releaseNoBlame_internal(context.Background(), rec, "its worker restarted")
	sp.mu.Lock()
	defer sp.mu.Unlock()
	// the store decides (it scores a started one, with its cursor, a fail):
	// one release, no report of the worker's
	if len(sp.releases) != 1 || len(sp.reports) != 0 || !strings.Contains(sp.releases[0], "its worker restarted") {
		t.Fatalf("releases %v reports %+v: want one release for the store to score", sp.releases, sp.reports)
	}
	if g := r.Git.(*trialGit_internal); len(g.pushLog) != 0 {
		t.Fatalf("a failed attempt pushed: %v", g.pushLog)
	}
	if got := r.harvestPartialPush_internal(context.Background(), jobDir, rec); got != "" {
		t.Fatalf("a trial's partial push: %q", got)
	}
	if err := r.pushBranch_internal(context.Background(), &rec, testCommitSHA); err == nil {
		t.Fatal("a trial's push was not refused")
	}
}

// Trial users (nova-tools #6530): a trial wall runs as trialK by sudo, the
// sandbox's first flags --system-roots minimal --net-deny, exactly one
// --net-allow (the run's own proxy port), its inputs copied in under the
// contract's modes, its env as a file; the kill reset runs after the
// wall and before any output is read, the full reset before and after.
func TestTrialUserWall(t *testing.T) {
	t.Parallel()
	fx := &trialExec_internal{}
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	tu := w.TrialUsers
	hbin := tu.Bin // the bench's pinned trial harness (nova-tools #6537)
	if err := os.WriteFile(filepath.Join(hbin, "opencode"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.LookPath = func(name string) (string, error) {
		t.Errorf("a trial looked the harness %s up on PATH", name)
		return "", errors.New("no lookup")
	}
	var order []string
	tu.CopyOut = func(out, dst string, uid int, names []string, keep map[string][]string) error {
		order = append(order, fmt.Sprintf("copy after %d sudo", len(fx.sudo)))
		return nil
	}
	jobDir := t.TempDir()
	repo := filepath.Join(jobDir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go", "slot3.go"), []byte("package slot\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, JobMDName), []byte("tree: "+repo+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := Job{Consumer: "p1.w1", Row: "r1", JobDir: jobDir, WorktreeDir: repo, Trial: true, TrialUser: true, ProxyAddr: "127.0.0.1:41234", Needs: Needs{Proxy: true},
		TrialCwd: "repo", TrialOutputs: []string{"repo"}, TrialOutDir: filepath.Join(t.TempDir(), "out"), TrialInputs: map[string]string{"repo": repo, JobMDName: filepath.Join(jobDir, JobMDName)}}
	// the start's mark (OnLaunch) comes at the last instant: after the
	// pre-wall reset and the copy-in, before the wall's exec (sixth review)
	launchedAt, inputsAt := -1, false
	j.OnLaunch = func() error {
		fx.mu.Lock()
		launchedAt = len(fx.sudo)
		fx.mu.Unlock()
		_, err := os.Stat(filepath.Join(tu.Root, "in", "slot1", "repo", "go", "slot3.go"))
		inputsAt = err == nil
		return nil
	}
	if _, err := w.RunHarness(context.Background(), j, []string{"opencode", "run", "read " + filepath.Join(jobDir, JobMDName)}, []string{"PATH=/nonexistent", "OPENCODE_CONFIG_CONTENT={}"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if len(fx.cmds) != 1 {
		t.Fatalf("wall commands %d", len(fx.cmds))
	}
	argv := fx.cmds[0].Argv
	at := slices.Index(argv, "-u")
	slot := filepath.Join(tu.Root, "slot1")
	in := filepath.Join(tu.Root, "in", "slot1")
	if at < 2 || argv[at-2] != "sudo" || argv[at+1] != "trial1" || argv[at+2] != filepath.Join(tu.Bin, "nova-sandbox") || argv[at+3] != "--system-roots" || argv[at+4] != "minimal" || argv[at+5] != "--net-deny" {
		t.Fatalf("argv %q: want sudo -n -u trial1 <bin>/nova-sandbox --system-roots minimal --net-deny first", argv)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, " -- "+filepath.Join(hbin, "opencode")+" run ") || !strings.Contains(joined, "--read "+hbin+" ") {
		t.Fatalf("argv %s: want the trial bin's pinned harness by its absolute path, and --read %s (minimal roots drop /opt)", joined, hbin)
	}
	if strings.Count(joined, "--net-allow") != 1 || !strings.Contains(joined, "--net-allow 127.0.0.1:41234 --read "+in+" --write "+slot+" --write "+filepath.Join(tu.Root, "out", "slot1")) {
		t.Fatalf("argv %s: want exactly one --net-allow, the run's proxy, then the slot's grants", joined)
	}
	if !strings.Contains(joined, "--reset "+filepath.Join(tu.Bin, "nova-trial-reset")+" trial1") || strings.Contains(joined, "--env") || strings.Contains(joined, jobDir) {
		t.Fatalf("argv %s: want the reaper's reset, no --env, no path of the login's job directory", joined)
	}
	// the play's contract (nova-tools v2.0.93 nova-trial-reset): "--kill
	// trialK" alone kills, "trialK" alone resets; nothing else is taken
	for _, want := range []string{"sudo -n " + filepath.Join(tu.Bin, "nova-trial-reset") + " trial1", "sudo -n " + filepath.Join(tu.Bin, "nova-trial-reset") + " --kill trial1"} {
		if !slices.Contains(fx.sudo, want) {
			t.Fatalf("sudo %q: want exactly %q", fx.sudo, want)
		}
	}
	if launchedAt < 0 || !inputsAt || !strings.HasSuffix(fx.sudo[launchedAt-1], "nova-trial-reset trial1") || fx.sudo[launchedAt] != "the wall" {
		t.Fatalf("the start marked at %d of sudo %q (inputs there %v): want after the reset and the copy-in, just before the wall", launchedAt, fx.sudo, inputsAt)
	}
	n := len(fx.sudo)
	if n < 4 || !strings.HasSuffix(fx.sudo[n-4], "nova-trial-reset trial1") || fx.sudo[n-3] != "the wall" || !strings.HasSuffix(fx.sudo[n-2], "nova-trial-reset --kill trial1") || !strings.HasSuffix(fx.sudo[n-1], "nova-trial-reset trial1") {
		t.Fatalf("sudo %q: want reset, the wall, kill, reset", fx.sudo)
	}
	if len(order) != 1 || order[0] != fmt.Sprintf("copy after %d sudo", len(fx.sudo)-1) {
		t.Fatalf("the outputs were read %v, want after the kill and before the last reset (%d sudo)", order, len(fx.sudo))
	}
	for p, want := range map[string]os.FileMode{in: 0o750, filepath.Join(in, "repo", "go"): 0o750, filepath.Join(in, "repo", "go", "slot3.go"): 0o640, filepath.Join(in, "env"): 0o640} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", p, fi.Mode().Perm(), err, want)
		}
	}
	env, _ := os.ReadFile(filepath.Join(in, "env"))
	md, _ := os.ReadFile(filepath.Join(in, JobMDName))
	// a copy over a cap is noted incomplete beside the outputs, the PATHS
	// passed to the copier; never quietly a partial tree
	var gotKeep map[string][]string
	tu.CopyOut = func(_, _ string, _ int, _ []string, keep map[string][]string) error {
		gotKeep = keep
		return fmt.Errorf("%w: 100001 entries", errTrialOutCap)
	}
	j.TrialKeep = map[string][]string{"repo": {"go/slot3.go"}}
	if _, err := w.RunHarness(context.Background(), j, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if n, ok := readTrialIncomplete_internal(j.TrialOutDir); !ok || !n.Cap || !slices.Equal(gotKeep["repo"], []string{"go/slot3.go"}) {
		t.Fatalf("a copy over its cap: note %+v %v, keep %v", n, ok, gotKeep)
	}
	// reversed: a login's copy is never run, a harness the trial bin lacks
	// is a configuration's refusal before the start
	{
		hb := filepath.Join(tu.Home, ".local", "bin")
		if err := os.MkdirAll(hb, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(hb, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := w.RunHarness(context.Background(), j, []string{filepath.Join(hb, "claude"), "run"}, []string{"PATH=/nonexistent"}, time.Minute)
		var ce *TrialConfigError
		if !errors.Is(err, ErrBeforeStart) || !errors.As(err, &ce) || !strings.Contains(ce.Why, filepath.Join(tu.Bin, "claude")) {
			t.Fatalf("a harness the trial bin lacks: %v, want a configuration's refusal naming %s", err, filepath.Join(tu.Bin, "claude"))
		}
	}
	if !strings.Contains(string(env), "export HOME='"+filepath.Join(slot, "home")+"'") || !strings.Contains(string(env), "export NOVA_WORKER_NONCE=") || strings.Contains(string(md), jobDir) || !strings.Contains(string(md), slot) {
		t.Fatalf("env %s / JOB.md %s: want the slot's paths", env, md)
	}
}

// trialTakeSprint is cr2Sprint dealing a trial work card on deepseek.
type trialTakeSprint struct{ cr2Sprint }

func (s *trialTakeSprint) Take(ctx context.Context, row, id string, gen int) (TakeInfo, error) {
	info, err := s.cr2Sprint.Take(ctx, row, id, gen)
	info.Kind, info.Isolation, info.Model = "work", IsolationTrial, "deepseek/deepseek-v4"
	return info, err
}

// Redesign 3: while the worker's own probe has a provider down, a trial
// card on it is given back at the take, before any attempt starts: no
// report, nothing launched. Reversed: another provider's outage leaves it
// alone.
func TestTrialTakeGivesBackWhileTheProviderIsDown(t *testing.T) {
	t.Parallel()
	for _, down := range []string{"deepseek", "zai"} {
		sp := &trialTakeSprint{cr2Sprint{kind: "work", next: NextResponse{Row: "vision.ds", State: card.Up, Width: 1, Working: []ConsumerSummary{{ID: "p1.w1", Kind: "work", Gen: 2}}}}}
		r := cr2Runner_internal(t, sp, &cr2Wall{}, &cr2Procs{}, time.Unix(1000, 0))
		r.Health = &ProviderHealth{windows: map[string][]healthWindow_internal{down: {{from: 900}}}}
		_ = r.RunConsumer(context.Background(), sp.next, sp.next.Working[0])
		sp.mu.Lock()
		released := len(sp.releases) == 1 && strings.Contains(sp.releases[0], "provider deepseek is down")
		reports := len(sp.reports)
		sp.mu.Unlock()
		if down == "deepseek" && (!released || reports != 0) {
			t.Fatalf("deepseek down: releases %v reports %d, want it given back unstarted", sp.releases, reports)
		}
		if down == "zai" && released {
			t.Fatalf("zai down: the deepseek card was given back: %v", sp.releases)
		}
	}
}

// Fourth review, finding 1: on a trial-user bench every candidate wall the
// referee runs (its build, each launch) passes the trial user's wall, whose
// worker root lies under the login's home: no candidate wall reads it, the
// build's tree and the request are copied in. Each call the protocol made
// is run again on an OSReserveWall with trial users and the fake sudo, the
// home being the worker's root. Reversed: a launch that read the build
// directory (the old grant) is refused as a configuration's.
func TestTrialRefereeOnTrialUsers(t *testing.T) {
	t.Parallel()
	refDir := t.TempDir()
	rw := newRefereeWall_internal()
	r, id := trialRunner_internal(t, rw, Referee{Command: "./dispatch", Dir: refDir})
	if rec := trialStep_internal(t, r, id, []string{"go test ./go"}, true); rec.Outcome.Result != "ok" {
		t.Fatalf("the protocol: %+v", rec.Outcome)
	}
	fx := &trialExec_internal{}
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	w.TrialUsers.Home = r.RootDir
	w.TrialUsers.CopyOut = func(string, string, int, []string, map[string][]string) error { return nil }
	var launch walledCall_internal
	for _, c := range rw.calls {
		if c.tag != "build" && c.tag != "launch" {
			continue
		}
		if !c.j.TrialUser {
			t.Fatalf("candidate %s is not a trial user's wall", c.tag)
		}
		for _, src := range c.j.TrialInputs { // the scratch the fake wall never filled, and the case's removed
			if filepath.Ext(src) == ".json" {
				if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(src, []byte("REQUEST"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(src, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := w.RunWalled(context.Background(), c.j, c.argv, c.reads, c.env, time.Minute, 0); err != nil {
			t.Fatalf("candidate %s on a trial-user bench: %v", c.tag, err)
		}
		if c.tag == "launch" {
			launch = c
		}
	}
	for _, cmd := range fx.cmds {
		if strings.Contains(strings.Join(cmd.Argv, " "), "--read "+r.RootDir) {
			t.Errorf("a candidate wall reads the worker's root: %q", cmd.Argv)
		}
	}
	var ce *TrialConfigError
	if _, err := w.RunWalled(context.Background(), launch.j, launch.argv, []string{filepath.Dir(launch.j.WorktreeDir)}, launch.env, time.Minute, 0); !errors.As(err, &ce) {
		t.Fatalf("reversed: a launch reading the build directory: %v, want a configuration's refusal", err)
	}
}

// PATHS as the copy-out reads them (git's pathspecs): a literal path and
// what is under it, a glob within a directory, '**' across directories; a
// directory is opened when it may hold one. Reversed: a sibling, a
// node_modules, a prefix that is not a directory.
func TestTrialPathsKeep(t *testing.T) {
	t.Parallel()
	paths := []string{"go/slot3.go", "kotlin/", "java/src/**/Slot3*.java", "docs/*.md"}
	for rel, want := range map[string]bool{
		"go/slot3.go": true, "kotlin/a/B.kt": true, "java/src/x/y/Slot3Test.java": true, "java/src/Slot3.java": true, "docs/a.md": true,
		"go/slot3.go.bak": false, "go/other.go": false, "node_modules/x/index.js": false, "java/src/x/Other.java": false, "docs/a/b.md": false, "kotlinx/a": false,
	} {
		if got := trialPathsKeep_internal(paths, rel, false); got != want {
			t.Errorf("file %s: %v, want %v", rel, got, want)
		}
	}
	for rel, want := range map[string]bool{"go": true, "java": true, "java/src/deep/er": true, "kotlin/a": true, "docs": true, "node_modules": false, "target": false, "rust": false} {
		if got := trialPathsKeep_internal(paths, rel, true); got != want {
			t.Errorf("directory %s: %v, want %v", rel, got, want)
		}
	}
}

// Fourth review, finding 2: outputs the worker did not read whole commit
// nothing (a file of PATHS missing from the copy is never a deletion):
// over a cap the collect is refused as the tree's (ErrTrialTree), the
// worker's own failure to read as not the attempt's. Reversed: a whole
// copy is collected, only within PATHS.
func TestTrialCollectIncomplete(t *testing.T) {
	t.Parallel()
	r, id := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	g := r.Git.(*trialGit_internal)
	job := Job{Consumer: id, Paths: []string{"go/slot3.go"}, CommitName: "n", CommitEmail: "e@x"}
	for _, c := range []struct {
		name string
		mark error
	}{{"cap", fmt.Errorf("%w: a file over 64 MiB", errTrialOutCap)}, {"kill", errors.New("nova-trial-reset --kill trial1: exit 1")}, {"whole", nil}} {
		out := filepath.Join(t.TempDir(), "out")
		if err := os.MkdirAll(filepath.Join(out, "repo", "go"), 0o700); err != nil {
			t.Fatal(err)
		}
		if c.mark != nil {
			if err := markTrialIncomplete_internal(out, c.mark); err != nil {
				t.Fatal(err)
			}
		}
		before := len(g.collected)
		_, err := r.collectTrial_internal(context.Background(), job, JobRecord{Consumer: id, Row: "r1", BaseSHA: testPriorSHA, TrialOutDir: out})
		switch {
		case c.name == "cap" && (!errors.Is(err, ErrTrialTree) || len(g.collected) != before):
			t.Errorf("over a cap: %v, %d collects, want the tree's refusal and none", err, len(g.collected)-before)
		case c.name == "kill" && (err == nil || errors.Is(err, ErrTrialTree) || len(g.collected) != before):
			t.Errorf("the worker's read failing: %v, %d collects, want the worker's refusal and none", err, len(g.collected)-before)
		case c.name == "whole" && (err != nil || len(g.collected) != before+1 || !g.collected[before].InPathsOnly):
			t.Errorf("a whole copy: %v %+v, want collected within PATHS only", err, g.collected)
		}
	}
}

// roomWall_internal is cr2Wall with a bench's free disk for trials.
type roomWall_internal struct {
	cr2Wall
	room error
}

func (w *roomWall_internal) TrialRoom(string, int) error { return w.room }

// Bench health before the deal: a trial card the worker takes while its
// disk is short is given back before its attempt starts, no report.
// Reversed: room enough goes on.
func TestTrialTakeGivesBackWithoutDisk(t *testing.T) {
	t.Parallel()
	for _, room := range []error{errors.New("trial refused: 1 bytes free on /w's file system"), nil} {
		sp := &trialTakeSprint{cr2Sprint{kind: "work", next: NextResponse{Row: "vision.ds", State: card.Up, Width: 1, Working: []ConsumerSummary{{ID: "p1.w1", Kind: "work", Gen: 2}}}}}
		r := cr2Runner_internal(t, sp, &roomWall_internal{room: room}, &cr2Procs{}, time.Unix(1000, 0))
		_ = r.RunConsumer(context.Background(), sp.next, sp.next.Working[0])
		sp.mu.Lock()
		released := len(sp.releases) == 1 && strings.Contains(sp.releases[0], "bytes free")
		reports := len(sp.reports)
		sp.mu.Unlock()
		if room != nil && (!released || reports != 0) {
			t.Fatalf("a short disk: releases %v reports %d, want it given back unstarted", sp.releases, reports)
		}
		if room == nil && released {
			t.Fatalf("room enough: given back: %v", sp.releases)
		}
	}
}

// A configuration the attempt would trip over is found at staging, before
// the start, a route fault holding the card: a referee the receipt named
// and none kept, or no referee directory on the bench. Reversed: a kept
// referee with its directory passes.
func TestTrialRefereeConfigAtStaging(t *testing.T) {
	t.Parallel()
	for name, ref := range map[string]Referee{"none kept": {}, "no directory": {Command: "./dispatch", Dir: "/nonexistent/schema-referee"}, "ok": {Command: "./dispatch", Dir: t.TempDir()}} {
		r, id := trialRunner_internal(t, newRefereeWall_internal(), ref)
		_, err := trialStage_internal(t, r, id)
		var ce *TrialConfigError
		if (name == "ok") != (err == nil) || name != "ok" && !errors.As(err, &ce) {
			t.Errorf("%s: %v, want a configuration's refusal (none for ok)", name, err)
		}
	}
}

// startSprint_internal is cr2Sprint with nova-sprint trial start, failing
// with err.
type startSprint_internal struct {
	cr2Sprint
	err     error
	started []string
}

func (s *startSprint_internal) TrialStart(_ context.Context, _, consumer string, gen int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, fmt.Sprintf("%s@%d", consumer, gen))
	return s.err
}

// Fifth review, finding 3 and 6: the start marks come before the launch,
// after every pre-start check: the record's TrialStarted, then the store's
// trial-start cursor. Either one failing is no start: ErrBeforeStart, the
// harness never launched, the record put back. Reversed: both written,
// the harness runs with the attempt marked started.
func TestTrialStartMarkedBeforeTheLaunch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		write, start error
		launched     bool
	}{
		"record write fails": {write: errors.New("disk full"), launched: false},
		"store start fails":  {start: errors.New("SPRINT REFUSED trial start"), launched: false},
		"both written":       {launched: true},
	} {
		w := &boundWall_internal{}
		r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
		sp := &startSprint_internal{err: tc.start}
		r.Sprint = sp
		if tc.write != nil {
			r.WriteRecord = func(string, JobRecord) error { return tc.write }
		}
		info := TakeInfo{Consumer: id, Kind: "work", Isolation: IsolationTrial, Referee: "./dispatch", Deadline: 7200, BaseSHA: testPriorSHA, Gen: 3}
		job, rec := buildJob_internal(NextResponse{}, info, filepath.Join(r.RootDir, "jobs", id), "", time.Unix(1000, 0))
		_, err := r.runStep_internal(context.Background(), job, &rec)
		if launched := w.timeout != 0; launched != tc.launched {
			t.Errorf("%s: launched %v, want %v", name, launched, tc.launched)
		}
		if !tc.launched && (!errors.Is(err, ErrBeforeStart) || rec.TrialStarted) {
			t.Errorf("%s: %v, started %v: want ErrBeforeStart and the record not started", name, err, rec.TrialStarted)
		}
		if tc.launched && (err != nil || !rec.TrialStarted || len(sp.started) != 1 || sp.started[0] != id+"@3") {
			t.Errorf("%s: %v, started %v, store starts %v", name, err, rec.TrialStarted, sp.started)
		}
		if tc.write != nil && len(sp.started) != 0 {
			t.Errorf("%s: the store's start written after the record's failed", name)
		}
	}
}

// Sixth review, findings 1, 2, 6 and 7: a trial run's proxy builds each
// upstream request itself. Only its card's route; the body strict (a key
// twice or beside a case variant refused), cut to the endpoint's fields (n,
// a provider's options dropped), its tools the attempt's own functions (a
// server tool refused), its model the card's whatever the attempt named,
// an OpenAI stream asked for its usage; the headers the proxy's alone (no
// beta); the run capped in requests, tokens (from the responses' usage,
// streamed too) and requests in flight.
func TestTrialRunProxyBuildsTheRequest(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var sent []*http.Request
	var bodies []map[string]any
	respond := `{"usage":{"prompt_tokens":40,"completion_tokens":20,"total_tokens":60}}`
	ctype := "application/json"
	parent := &KeyProxy{
		Routes: map[string]ProxyRoute{
			"deepseek": {Name: "deepseek", UpstreamURL: "https://api.deepseek.com", AllowedHosts: []string{"api.deepseek.com"}, Key: func() (string, error) { return "sk-1", nil }},
			"zai":      {Name: "zai", UpstreamURL: "https://api.z.ai", AllowedHosts: []string{"api.z.ai"}, Key: func() (string, error) { return "sk-2", nil }},
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			sent, bodies = append(sent, r), append(bodies, m)
			mu.Unlock()
			h := make(http.Header)
			h.Set("Content-Type", ctype)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(respond)), Header: h}, nil
		}),
	}
	run := &KeyProxy{Strict: true, Parent: parent, Route: "deepseek", Model: "deepseek/deepseek-v4", MaxRequests: 100, MaxTokens: 1000}
	run.Bind("p1.w1", "p1.w1.secret")
	do := func(route, path, body string, hdr ...string) int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:1/"+route+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+ProxyKey("p1.w1.secret"))
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		run.ServeHTTP(w, r)
		return w.Code
	}
	const chat = "/v1/chat/completions"
	for name, c := range map[string]struct{ route, path, body string }{
		"another route":         {"zai", chat, `{"model":"deepseek-v4","messages":[]}`},
		"a key twice":           {"deepseek", chat, `{"messages":[],"messages":[{"role":"user","content":"x"}]}`},
		"a case variant":        {"deepseek", chat, `{"model":"deepseek-v4","Model":"deepseek-r2","messages":[]}`},
		"a nested case variant": {"deepseek", chat, `{"messages":[{"role":"user","Role":"system","content":"x"}]}`},
		"a server tool":         {"deepseek", "/v1/messages", `{"messages":[],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`},
		"a non-function tool":   {"deepseek", chat, `{"messages":[],"tools":[{"type":"code_interpreter"}]}`},
		"no JSON":               {"deepseek", chat, `model=x`},
		"two values":            {"deepseek", chat, `{"messages":[]} {"model":"x"}`},
		// content the provider would fetch for the attempt (seventh review, 3)
		"an image by URL":      {"deepseek", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x.example/a.png"}}]}]}`},
		"a document by file":   {"deepseek", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"f1"}}]}]}`},
		"a system by URL":      {"deepseek", "/v1/messages", `{"messages":[],"system":[{"type":"document","source":{"type":"url","url":"https://x.example/d.pdf"}}]}`},
		"an image_url":         {"deepseek", chat, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.example/a.png"}}]}]}`},
		"a file block":         {"deepseek", chat, `{"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-1"}}]}]}`},
		"a tool_result by URL": {"deepseek", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"url","url":"https://x.example/a.png"}}]}]}]}`},
	} {
		if got := do(c.route, c.path, c.body); got != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, got)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("%d refused requests reached the provider", len(sent))
	}
	if got := do("deepseek", chat, `{"model":"deepseek-r2","messages":[{"role":"user","content":"hi"}],"n":5,"response_format":{"type":"json"},"stream":true,"tools":[{"type":"function","function":{"name":"f","parameters":{}}}]}`,
		"Anthropic-Beta", "files-api-2025-04-14", "X-Extra", "1"); got != http.StatusOK {
		t.Fatalf("an allowed request: %d", got)
	}
	b, r := bodies[0], sent[0]
	if b["model"] != "deepseek-v4" || b["n"] != nil || b["response_format"] != nil || b["tools"] == nil || b["messages"] == nil {
		t.Fatalf("the upstream body %v: want the card's model, n and the options dropped, the messages and tools kept", b)
	}
	if so, _ := b["stream_options"].(map[string]any); so["include_usage"] != true {
		t.Fatalf("an OpenAI stream's body %v: want stream_options.include_usage", b)
	}
	if r.Header.Get("Anthropic-Beta") != "" || r.Header.Get("X-Extra") != "" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer sk-1" {
		t.Fatalf("the upstream headers %v: want the proxy's alone", r.Header)
	}
	// reversed: inline content (a data: image_url, a base64 image) passes
	// (a run of its own, so the token count below is the first run's)
	mainRun := run
	run = &KeyProxy{Strict: true, Parent: parent, Route: "deepseek", Model: "deepseek/deepseek-v4", MaxRequests: 100, MaxTokens: 1000}
	run.Bind("p1.w1", "p1.w1.secret")
	if got := do("deepseek", chat, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}]}`); got != http.StatusOK {
		t.Fatalf("an inline image_url: %d", got)
	}
	if got := do("deepseek", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`); got != http.StatusOK {
		t.Fatalf("an inline base64 image: %d", got)
	}
	// a tool_use's input is the model's own JSON for its own tool: a
	// file_id or a source in it is no content the provider fetches
	if got := do("deepseek", "/v1/messages", `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"read","input":{"file_id":"x","source":{"type":"git"},"image_url":"https://x.example"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`); got != http.StatusOK {
		t.Fatalf("a tool_use whose input names a file_id: %d", got)
	}
	run, bodies, sent = mainRun, bodies[:1], sent[:1]
	// the messages endpoint: the card's model, its version header, a custom tool
	if got := do("deepseek", "/v1/messages", `{"model":"x","messages":[],"max_tokens":10,"tools":[{"name":"t","input_schema":{}}],"metadata":{"user_id":"u"}}`); got != http.StatusOK {
		t.Fatalf("a messages request: %d", got)
	}
	if b := bodies[1]; b["model"] != "deepseek-v4" || b["metadata"] != nil {
		t.Fatalf("the messages body %v", b)
	}
	// tokens: 60 + 60 of 1000 so far; a stream's usage counts too
	ctype = "text/event-stream"
	respond = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":500,\"output_tokens\":1}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":400}}\n\n"
	if got := do("deepseek", chat, `{"messages":[]}`); got != http.StatusOK {
		t.Fatalf("a stream: %d", got)
	}
	run.mu.Lock()
	tokens := run.runTokens
	run.mu.Unlock()
	if tokens != 60+60+900 {
		t.Fatalf("the run's tokens %d, want 1020 (two bodies' 60, the stream's 500 in and 400 out)", tokens)
	}
	if got := do("deepseek", chat, `{"messages":[]}`); got != http.StatusForbidden {
		t.Fatalf("past the token cap: %d, want 403", got)
	}
	// the request cap
	capped := &KeyProxy{Strict: true, Parent: parent, Route: "deepseek", Model: "deepseek/deepseek-v4", MaxRequests: 1}
	capped.Bind("p1.w1", "p1.w1.secret")
	run = capped
	if a, b := do("deepseek", chat, `{"messages":[]}`), do("deepseek", chat, `{"messages":[]}`); a != http.StatusOK || b != http.StatusForbidden {
		t.Fatalf("the request cap: %d then %d, want 200 then 403", a, b)
	}
	// in flight: one held at the upstream, the second refused, then served
	hold := make(chan struct{})
	blocked := &KeyProxy{Strict: true, Route: "deepseek", Model: "deepseek/deepseek-v4", MaxInFlight: 1, Parent: &KeyProxy{Routes: parent.Routes,
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			<-hold
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
		})}}
	blocked.Bind("p1.w1", "p1.w1.secret")
	run = blocked
	first := make(chan int)
	go func() { first <- do("deepseek", chat, `{"messages":[]}`) }()
	for {
		blocked.mu.Lock()
		n := blocked.inFlight
		blocked.mu.Unlock()
		if n == 1 {
			break
		}
		runtime.Gosched()
	}
	if got := do("deepseek", chat, `{"messages":[]}`); got != http.StatusForbidden {
		t.Fatalf("a second request in flight past 1: %d, want 403", got)
	}
	close(hold)
	if got := <-first; got != http.StatusOK {
		t.Fatalf("the held request: %d", got)
	}
	if got := do("deepseek", chat, `{"messages":[]}`); got != http.StatusOK {
		t.Fatalf("after the held one ended: %d", got)
	}
}

// Fifth and sixth reviews, finding 5: a trial user's slot the bench's other
// trials hold is waited for, polling, up to the reserve wait (never out of
// the step's bound, which runs from the exec); none free in it is no slot,
// before the start. And the worker reserves a trial user at each take,
// atomically: no more trial cards than trial users, however many takes
// run at once; a take past them is given back before its attempt starts.
func TestTrialSlotsWaitedForAndCapped(t *testing.T) {
	t.Parallel()
	tu := fakeTrialUsers_internal(t)
	tu.Slots = 1
	if err := os.MkdirAll(tu.LockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(filepath.Join(tu.LockDir, "slot1.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	polls := 0
	tu.Sleep = func(context.Context, time.Duration) error {
		if polls++; polls == 3 {
			_ = held.Close() // the other trial ends: its slot is free
		}
		return nil
	}
	k, release, waited, err := tu.acquire_internal(context.Background(), time.Minute)
	if err != nil || k != 1 || waited != 3*slotPoll {
		t.Fatalf("a slot freed while waiting: slot %d waited %s: %v, want slot 1 after %s", k, waited, err, 3*slotPoll)
	}
	// reversed: held past the wait, no slot
	_, _, waited, err = tu.acquire_internal(context.Background(), 2*slotPoll)
	if !errors.Is(err, ErrNoSlot) || waited != 2*slotPoll {
		t.Fatalf("every slot held past the wait: %v after %s, want no slot", err, waited)
	}
	release()
	// the width, reserved at the take atomically: with 2 trial users, of 8
	// takes at once exactly 2 hold one, the others given back; a job's end
	// frees its slot for the next take
	sp := &trialTakeSprint{cr2Sprint{kind: "work"}}
	r := cr2Runner_internal(t, sp, &slotsWall_internal{slots: 2}, &cr2Procs{}, time.Unix(1000, 0))
	r.Proxy = NewKeyProxy([]Provider{{Name: "deepseek", Upstream: "https://api.deepseek.com", Host: "api.deepseek.com"}}, func(string) (string, bool) { return "", false })
	var mu sync.Mutex
	var taken []string
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			info := TakeInfo{Consumer: fmt.Sprintf("p%d.w1", i), Kind: "work", Isolation: IsolationTrial, Model: "deepseek/deepseek-v4"}
			if why := r.trialTakeGate_internal(info); why == "" {
				mu.Lock()
				taken = append(taken, info.Consumer)
				mu.Unlock()
			} else if !strings.Contains(why, "trial users are all at work") {
				t.Errorf("%s: %q", info.Consumer, why)
			}
		})
	}
	wg.Wait()
	if len(taken) != 2 {
		t.Fatalf("8 takes at once on 2 trial users: %v reserved, want exactly 2", taken)
	}
	r.mu.Lock()
	r.releaseTrial_internal(taken[0])
	r.mu.Unlock()
	if why := r.trialTakeGate_internal(TakeInfo{Consumer: "p9.w1", Kind: "work", Isolation: IsolationTrial, Model: "deepseek/deepseek-v4"}); why != "" {
		t.Fatalf("a slot freed by a job's end: %q", why)
	}
}

// slotsWall_internal is cr2Wall on a bench with slots trial users.
type slotsWall_internal struct {
	cr2Wall
	slots int
}

func (w *slotsWall_internal) TrialSlots() int { return w.slots }

// Sixth review, finding 11: a finished trial's audit trees and referee log
// are kept TrialKeepFor after its job's retirement (the time
// TrialRetiredName records), then pruned; a trial not retired, or whose
// tree is old but was retired recently, is kept. A second prune within
// pruneEvery does nothing.
func TestTrialAuditTreesPruned(t *testing.T) {
	t.Parallel()
	r, _ := trialRunner_internal(t, newRefereeWall_internal(), Referee{})
	now := time.Unix(1_800_000_000, 0)
	r.Now = func() time.Time { return now }
	old := now.Add(-TrialKeepFor - time.Hour)
	trial := func(c string) string { return filepath.Join(r.RootDir, TrialDir, c) }
	mk := func(c string, retired time.Time, treeAt time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(trial(c), "collected"), 0o700); err != nil {
			t.Fatal(err)
		}
		if !retired.IsZero() {
			r.Now = func() time.Time { return retired }
			r.markTrialRetired_internal(c)
			r.Now = func() time.Time { return now }
		}
		if err := os.Chtimes(trial(c), treeAt, treeAt); err != nil {
			t.Fatal(err)
		}
	}
	mk("p1.w1", old, old)                 // retired long ago: pruned
	mk("p2.w1", time.Time{}, old)         // never retired, an old tree: kept
	mk("p3.w1", now.Add(-time.Hour), old) // an old tree retired an hour ago: kept
	if err := os.MkdirAll(filepath.Join(r.RootDir, RefereeLogsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.RootDir, RefereeLogsDir, "p1.w1@2.log"), []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.pruneTrials_internal("vision.ds")
	for c, want := range map[string]bool{"p1.w1": false, "p2.w1": true, "p3.w1": true} {
		if got := fileExists_internal(trial(c)); got != want {
			t.Errorf("%s kept %v, want %v", c, got, want)
		}
	}
	if fileExists_internal(filepath.Join(r.RootDir, RefereeLogsDir, "p1.w1@2.log")) {
		t.Error("a pruned trial's referee log kept")
	}
	mk("p4.w1", old, old)
	r.pruneTrials_internal("vision.ds")
	if !fileExists_internal(trial("p4.w1")) {
		t.Error("a second prune within pruneEvery pruned")
	}
}

// Fifth review, 10: the plan's fit counts a per-case overhead beside each
// case's bound (the base's run's measure, at least trialCaseOverhead), and
// is checked at staging even with no base run (the driver's stage and plan
// alone): a plan over its budget there is a configuration's hold before the
// start. Reversed: a plan that fits without the overhead but not with it is
// refused; a small one passes.
func TestTrialPlanFitAtStaging(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		build int
		ok    bool
	}{
		"fits":                      {build: 60, ok: true},
		"over with the overhead":    {build: int((TrialRefereeBudget - refereeJudgeReserve - 2*60*time.Second - time.Second) / time.Second), ok: false},
		"over without the overhead": {build: int(TrialRefereeBudget / time.Second), ok: false},
	} {
		w := newRefereeWall_internal()
		w.buildSeconds = c.build
		r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
		_, err := trialStage_internal(t, r, id)
		var ce *TrialConfigError
		if c.ok != (err == nil) || !c.ok && (!errors.As(err, &ce) || !strings.Contains(ce.Why, "plan needs")) {
			t.Errorf("%s: %v, want ok %v (else a configuration's refusal)", name, err, c.ok)
		}
		for _, call := range w.calls {
			if call.tag == "build" || call.tag == "launch" {
				t.Errorf("%s: staging's plan check ran the candidate (%s)", name, call.tag)
			}
		}
	}
}

// Rehearsal 8: a trial wall keeps of the bench SDK's env.sh only what its
// grants need: an export naming a granted toolchain stays, one naming the
// SDK's other toolchains is dropped (its earlier value kept), PATH is the
// trial's own; and the brief never rides the harness's command line.
func TestTrialSDKEnvAndPromptFile(t *testing.T) {
	t.Parallel()
	before := []string{"PATH=/usr/bin", "LANG=C", "JAVA_HOME=/usr/lib/jvm/default"}
	sdk := append(slices.Clone(before), "GOROOT=/opt/nova/sdk/go1.26.10", "ZIG_ROOT=/opt/nova/sdk/zig-0.17.1", "JAVA_HOME=/opt/nova/sdk/jdk-25", "SDK_NAME=nova")
	got := trialSDKEnv_internal(before, sdk, []string{"/opt/nova/sdk/zig-0.17.1"})
	for _, want := range []string{"PATH=/usr/bin", "LANG=C", "ZIG_ROOT=/opt/nova/sdk/zig-0.17.1", "SDK_NAME=nova", "JAVA_HOME=/usr/lib/jvm/default"} {
		if !slices.Contains(got, want) {
			t.Errorf("env %q: want %s", got, want)
		}
	}
	for _, gone := range []string{"GOROOT=/opt/nova/sdk/go1.26.10", "JAVA_HOME=/opt/nova/sdk/jdk-25"} {
		if slices.Contains(got, gone) {
			t.Errorf("env %q kept %s, outside the grants", got, gone)
		}
	}
	jobDir := t.TempDir()
	j := Job{JobDir: jobDir, TrialInputs: map[string]string{"repo": "/x"}}
	brief := strings.Repeat("port slot 3 to zig; ", 40)
	argv, err := trialPromptFile_internal(&j, []string{"opencode", "run", "--model", "inky/x", brief})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(argv, brief) || !strings.Contains(argv[4], filepath.Join(jobDir, TrialPromptName)) || argv[3] != "inky/x" {
		t.Fatalf("argv %q: want the brief replaced by its file's name, the rest kept", argv)
	}
	if b, err := os.ReadFile(filepath.Join(jobDir, TrialPromptName)); err != nil || !strings.Contains(string(b), brief) || j.TrialInputs[TrialPromptName] == "" {
		t.Fatalf("the prompt file: %v, inputs %v", err, j.TrialInputs)
	}
}

// Sixth review, finding 4: a pre-start check that fails inside the
// trial-user wall (here the pre-wall reset) leaves no start: OnLaunch is
// never called, nothing marked, a fault before the start.
func TestTrialNoStartWhenTheWallsChecksFail(t *testing.T) {
	t.Parallel()
	fx := &trialExec_internal{}
	w := linuxHost_internal(t, &OSReserveWall{Exec: failResetExec_internal{fx}, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	jobDir := t.TempDir()
	repo := filepath.Join(jobDir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	called := false
	j := Job{Consumer: "p1.w1", JobDir: jobDir, WorktreeDir: repo, Trial: true, TrialUser: true, ProxyAddr: "127.0.0.1:41234", Needs: Needs{Proxy: true},
		TrialCwd: "repo", TrialOutputs: []string{"repo"}, TrialOutDir: filepath.Join(t.TempDir(), "out"), TrialInputs: map[string]string{"repo": repo},
		OnLaunch: func() error { called = true; return nil }}
	_, err := w.RunHarness(context.Background(), j, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute)
	if !errors.Is(err, ErrBeforeStart) || called {
		t.Fatalf("the pre-wall reset failing: %v, start marked %v: want a fault before the start, unmarked", err, called)
	}
}

// Seventh review, finding 1: a trial's start is marked at the reaper's
// gate, inside its nova-reserve slot. A bench with no slot free leaves no
// start (a fault before it, dealt again), and a mark that fails ends the
// reaper at the gate, its command never run. Reversed: with no reaper to
// hold the gate the start is marked before nova-reserve, and the same
// no-slot follows a start (the model's CursorEarly).
func TestTrialStartMarkedOnlyOnceTheSlotIsHeld(t *testing.T) {
	t.Parallel()
	run := func(reaper bool, noSlot bool, mark error) (marked bool, fx *trialExec_internal, err error) {
		fx = &trialExec_internal{noSlot: noSlot}
		w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
		if reaper {
			w.Reaper = []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}
		}
		w.TrialUsers.CopyOut = func(string, string, int, []string, map[string][]string) error { return nil }
		jobDir := t.TempDir()
		repo := filepath.Join(jobDir, "repo")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		j := Job{Consumer: "p1.w1", JobDir: jobDir, WorktreeDir: repo, Trial: true, TrialUser: true, ProxyAddr: "127.0.0.1:41234", Needs: Needs{Proxy: true},
			TrialCwd: "repo", TrialOutputs: []string{"repo"}, TrialOutDir: filepath.Join(t.TempDir(), "out"), TrialInputs: map[string]string{"repo": repo},
			OnLaunch: func() error { marked = true; return mark }}
		_, err = w.RunHarness(context.Background(), j, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute)
		return marked, fx, err
	}
	if marked, _, err := run(true, true, nil); marked || !errors.Is(err, ErrBeforeStart) || !errors.Is(err, ErrNoSlot) {
		t.Fatalf("no slot, gated: %v, marked %v: want no start, a no-slot before it", err, marked)
	}
	if marked, fx, err := run(true, false, errors.New("the store refused the start")); !marked || !errors.Is(err, ErrBeforeStart) || slices.Contains(fx.sudo, "the wall") {
		t.Fatalf("a mark refused at the gate: %v, marked %v, sudo %q: want a fault before the start and the wall never run", err, marked, fx.sudo)
	}
	if marked, fx, err := run(true, false, nil); !marked || err != nil || !slices.Contains(fx.sudo, "the wall") || !slices.Contains(fx.cmds[0].Argv, "--gate") {
		t.Fatalf("a slot held: %v, marked %v: want the start marked at the gate and the wall run", err, marked)
	}
	if marked, _, err := run(false, true, nil); !marked || !errors.Is(err, ErrNoSlot) {
		t.Fatalf("reversed, no gate: %v, marked %v: want the start marked before nova-reserve's no-slot", err, marked)
	}
}

// failResetExec_internal is a trial exec whose full reset fails.
type failResetExec_internal struct{ *trialExec_internal }

func (e failResetExec_internal) Run(ctx context.Context, c edge.Cmd) (edge.Result, error) {
	if len(c.Argv) == 4 && c.Argv[0] == "sudo" && strings.HasSuffix(c.Argv[2], "nova-trial-reset") {
		return edge.Result{ExitCode: 1, Stderr: "trial1 still runs processes after 50 passes"}, nil
	}
	return e.trialExec_internal.Run(ctx, c)
}

// diskExec_internal is a trial exec whose wall runs until the trial user
// is killed, and whose du says size bytes.
type diskExec_internal struct {
	*trialExec_internal
	size   int64
	killed chan struct{}
	once   sync.Once
}

func (e *diskExec_internal) Run(ctx context.Context, c edge.Cmd) (edge.Result, error) {
	switch {
	case slices.Contains(c.Argv, "/usr/bin/du"):
		return edge.Result{Stdout: fmt.Sprintf("%d\t/slot\n0\t/out\n", e.size)}, nil
	case len(c.Argv) == 5 && c.Argv[3] == "--kill":
		e.once.Do(func() { close(e.killed) })
	case slices.Contains(c.Argv, "-u") && slices.Contains(c.Argv, "nova-reserve"):
		select { // the wall: until its user is killed
		case <-e.killed:
		case <-ctx.Done():
		}
	}
	return e.trialExec_internal.Run(ctx, c)
}

// Sixth review, finding 9: an attempt's disk use (its slot's scratch and
// outputs, measured by du as the trial user) past its cap kills its wall,
// and is its own fail (the outputs not taken, noted over a cap). And the
// worker deals a trial only with room for every trial it holds at its cap
// beside the reserve.
func TestTrialDiskCapKillsTheWall(t *testing.T) {
	t.Parallel()
	fx := &diskExec_internal{trialExec_internal: &trialExec_internal{}, size: 5 << 30, killed: make(chan struct{})}
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	w.TrialUsers.DiskEvery, w.TrialUsers.DiskCap = time.Millisecond, 4<<30
	w.TrialUsers.Sleep = func(context.Context, time.Duration) error { return nil }
	copied := false
	w.TrialUsers.CopyOut = func(string, string, int, []string, map[string][]string) error { copied = true; return nil }
	jobDir := t.TempDir()
	repo := filepath.Join(jobDir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	j := Job{Consumer: "p1.w1", JobDir: jobDir, WorktreeDir: repo, Trial: true, TrialUser: true, ProxyAddr: "127.0.0.1:41234", Needs: Needs{Proxy: true},
		TrialCwd: "repo", TrialOutputs: []string{"repo"}, TrialOutDir: out, TrialInputs: map[string]string{"repo": repo}}
	if _, err := w.RunHarness(context.Background(), j, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	n, ok := readTrialIncomplete_internal(out)
	if !ok || !n.Cap || !strings.Contains(n.Why, "past its") || copied {
		t.Fatalf("an attempt past its disk cap: note %+v %v, copied %v: want its wall killed, its outputs untaken, over a cap", n, ok, copied)
	}
	// room: 3 trials held at a 4 GiB cap beside the 5 GiB reserve need 17 GiB
	w.TrialUsers.FreeBytes = func(string) (uint64, error) { return 16 << 30, nil }
	if err := w.TrialRoom(jobDir, 3); err == nil {
		t.Fatal("room for 3 trials in 16 GiB")
	}
	if err := w.TrialRoom(jobDir, 2); err != nil {
		t.Fatalf("room for 2 trials in 16 GiB: %v", err)
	}
}

// Eighth review: the worker's stop never ends a wall while a mark is in
// flight at its gate (the start would be marked for a wall the stop
// killed): a stop before the mark ends it at once and no mark follows; a
// stop during the mark ends it once the reaper has its word. Reversed: a
// stop with no mark in flight ends it at once.
func TestTrialGateStopWaitsForTheMark(t *testing.T) {
	t.Parallel()
	ended := 0
	end := func() { ended++ }
	var before gateStop_internal
	before.stop(end)
	if ended != 1 || before.marking() {
		t.Fatalf("a stop before the mark: ended %d, a mark allowed: want ended at once, no mark", ended)
	}
	var during gateStop_internal
	ended = 0
	if !during.marking() {
		t.Fatal("no mark allowed with no stop")
	}
	during.stop(end)
	if ended != 0 {
		t.Fatal("a stop during the mark ended the wall before the reaper had its word")
	}
	during.decided(end)
	if ended != 1 {
		t.Fatalf("the mark decided after a stop: ended %d, want 1", ended)
	}
}

// Eighth review: a reaper that ends at its gate after the start was marked
// (its word lost) is never read as the attempt's own run: a worker's
// error, the run not returned silently.
func TestTrialMarkedButNotRunIsNoRun(t *testing.T) {
	t.Parallel()
	fx := &trialExec_internal{res: edge.Result{ExitCode: reapGateExit, Stderr: reapGateMarker + "\n"}}
	w := linuxHost_internal(t, &OSReserveWall{Exec: fx, Env: noPathEnv_internal, Reaper: []string{"/usr/local/bin/nova-sprint", ReapArg, "--"}, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}})
	w.TrialUsers.CopyOut = func(string, string, int, []string, map[string][]string) error { return nil }
	jobDir := t.TempDir()
	repo := filepath.Join(jobDir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	marked := false
	j := Job{Consumer: "p1.w1", JobDir: jobDir, WorktreeDir: repo, Trial: true, TrialUser: true, ProxyAddr: "127.0.0.1:41234", Needs: Needs{Proxy: true},
		TrialCwd: "repo", TrialOutputs: []string{"repo"}, TrialOutDir: filepath.Join(t.TempDir(), "out"), TrialInputs: map[string]string{"repo": repo},
		OnLaunch: func() error { marked = true; return nil }}
	_, err := w.RunHarness(context.Background(), j, []string{"opencode", "run"}, []string{"PATH=/nonexistent"}, time.Minute)
	if !marked || err == nil || !strings.Contains(err.Error(), "never ran") || errors.Is(err, ErrBeforeStart) {
		t.Fatalf("marked %v, the reaper ended at its gate: %v: want a worker's error after the start", marked, err)
	}
}
