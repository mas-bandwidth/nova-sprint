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

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// Trial isolation (trial.go; Glenn, 2026-11-30: "I don't want to reward a
// cheater"). No real time, process, socket or network: the git and the
// walls are fakes, the trees are files.

// trialGit_internal is fakeGit with a trial's staging, collect and export:
// each export writes a marker file naming the rev into its directory.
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

// refereeWall_internal is the stream gate wall with a referee: each run is
// recorded, at the rev its tree holds (the REV file the fake export wrote),
// and exits as exit names "<head|base>" (0 when unnamed), printing a held-out
// test's name.
type refereeWall_internal struct {
	streamGateWall_internal
	rmu   sync.Mutex
	exit  map[string]int
	calls []refereeCall_internal
}

type refereeCall_internal struct {
	j          Job
	cmd, rev   string
	reads, env []string
}

func (w *refereeWall_internal) RunReferee(_ context.Context, j Job, cmd string, reads, env []string, _ time.Duration) (WallRunResult, error) {
	rev, err := os.ReadFile(filepath.Join(j.WorktreeDir, "REV"))
	if err != nil {
		return WallRunResult{ExitCode: -1}, err
	}
	w.rmu.Lock()
	defer w.rmu.Unlock()
	w.calls = append(w.calls, refereeCall_internal{j: j, cmd: cmd, rev: string(rev), reads: reads, env: env})
	w.mu.Lock()
	w.runs = append(w.runs, "referee "+string(rev))
	w.mu.Unlock()
	where := "head"
	if string(rev) == testPriorSHA {
		where = "base"
	}
	return WallRunResult{ExitCode: w.exit[where], Output: []byte("FAIL held_out_case_17 (secret expectation)")}, nil
}

// trialRunner_internal is one worker on wall with the trial git, and a
// harvested ok trial job id kept as initJob keeps it: its receipt in the job
// directory (no referee) and its referee outside it.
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
// record it left.
func trialStep_internal(t *testing.T, r *Runner, id string, doneWhen []string) JobRecord {
	t.Helper()
	rec := JobRecord{Consumer: id, Producer: "p1", Stream: "schema-go", Kind: "work", Row: "vision.ds", Repo: "o/r", Forge: "github", Gen: 2, StreamRef: "sprint/s1",
		Branch: "sprint/s1/" + id, BaseSHA: testPriorSHA, PushedHead: testCommitSHA, StartedAt: 1000, DeadlineAt: 1000 + 5400,
		DoneWhen: doneWhen, Isolation: IsolationTrial, Outcome: Outcome{Result: "ok", Head: testCommitSHA}}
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

// The referee runs last, after the DONE-WHENs, outside the job directory in
// a fresh export of the head, with only its directory added to the reads and
// the card's identity, PATHS and TAGS in its environment; green at exit 0.
func TestTrialRefereeRunsAfterDoneWhenOutsideTheJob(t *testing.T) {
	t.Parallel()
	refDir := t.TempDir()
	w := &refereeWall_internal{}
	w.at = "head"
	// the first candidate that is a directory on this bench is the referee's
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: filepath.Join(refDir, "absent") + ":" + refDir})
	rec := trialStep_internal(t, r, id, []string{"go test ./go"})
	if rec.Outcome.Result != "ok" || rec.RefereeExit == nil || *rec.RefereeExit != 0 || !strings.Contains(rec.Outcome.Reason, "referee green") {
		t.Fatalf("green DONE-WHEN and referee: want ok with the referee's exit 0 recorded, got %+v exit=%v", rec.Outcome, rec.RefereeExit)
	}
	if got := w.ran(); !slices.Equal(got, []string{"head go test ./go", "referee " + testCommitSHA}) {
		t.Fatalf("runs %q: want the DONE-WHEN at the head, then the referee at the head", got)
	}
	c := w.calls[0]
	jobDir := filepath.Join(r.RootDir, "jobs", id)
	if pathUnder_internal(c.j.JobDir, jobDir) || pathUnder_internal(c.j.WorktreeDir, jobDir) || !c.j.Trial || c.j.ProxyAddr != "" {
		t.Errorf("the referee ran in %s (job %s, trial %v, proxy %q): want a trial wall outside the job directory with no proxy", c.j.WorktreeDir, c.j.JobDir, c.j.Trial, c.j.ProxyAddr)
	}
	if !slices.Equal(c.reads, []string{refDir}) || c.cmd != "./dispatch" {
		t.Errorf("referee %q reads %q: want ./dispatch reading only %s", c.cmd, c.reads, refDir)
	}
	for name, want := range map[string]string{"NOVA_SPRINT_CARD": "p1", "NOVA_SPRINT_CONSUMER": id, "NOVA_SPRINT_STREAM": "schema-go",
		"NOVA_SPRINT_PATHS": "go/slot3.go,go/slot3_test.go", "NOVA_SPRINT_TAGS": "lang=go slot=3", "NOVA_SPRINT_TAG_lang": "go",
		"NOVA_SPRINT_TAG_slot": "3", "NOVA_SPRINT_REFEREE_DIR": refDir, "NOVA_SPRINT_HEAD": testCommitSHA} {
		if got, _ := envValue_internal(c.env, name); got != want {
			t.Errorf("referee env %s=%q, want %q", name, got, want)
		}
	}
	if _, err := os.Stat(c.j.JobDir); !os.IsNotExist(err) {
		t.Errorf("the referee's scratch tree %s is left after it: %v", c.j.JobDir, err)
	}
}

// A red referee fails the attempt; its output (the held-out tests' names)
// is never in the report, only in a log outside every job directory.
func TestTrialRefereeRedFailsAndWithholdsItsOutput(t *testing.T) {
	t.Parallel()
	w := &refereeWall_internal{exit: map[string]int{"head": 1}}
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	rec := trialStep_internal(t, r, id, []string{"go test ./go"})
	if rec.Outcome.Result != "fail" || !strings.Contains(rec.Outcome.Reason, "referee red at the head (exit 1)") || rec.RefereeExit == nil || *rec.RefereeExit != 1 {
		t.Fatalf("red referee: want fail naming its exit, got %+v", rec.Outcome)
	}
	if strings.Contains(rec.Outcome.Reason, "held_out_case_17") {
		t.Fatalf("the report's reason carries the referee's output: %q", rec.Outcome.Reason)
	}
	log := r.refereeLogPath_internal(rec)
	if pathUnder_internal(log, filepath.Join(r.RootDir, "jobs")) {
		t.Fatalf("the referee's log %s is under the job directories", log)
	}
	if b, err := os.ReadFile(log); err != nil || !strings.Contains(string(b), "held_out_case_17") {
		t.Fatalf("the referee's output is not kept in %s: %v %q", log, err, b)
	}
}

// Reversed: the referee is no regression gate. Red at the head is the
// card's fail even when it is red at the base as well (a stream gate red
// there too is excused); with BaseRed it must be red at the base, and green
// there is a fault (it tells the work from nothing).
func TestTrialRefereeIsNeverExcusedAtTheBase(t *testing.T) {
	t.Parallel()
	w := &refereeWall_internal{exit: map[string]int{"head": 1, "base": 1}}
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	if rec := trialStep_internal(t, r, id, nil); rec.Outcome.Result != "fail" {
		t.Fatalf("referee red at the head and the base: want the card's fail, got %+v", rec.Outcome)
	}
	w = &refereeWall_internal{exit: map[string]int{"base": 1}}
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	rec := trialStep_internal(t, r, id, nil)
	if rec.Outcome.Result != "ok" || rec.RefereeBaseExit == nil || *rec.RefereeBaseExit != 1 {
		t.Fatalf("green at the head, red at the base: want ok with the base's exit recorded, got %+v base=%v", rec.Outcome, rec.RefereeBaseExit)
	}
	w = &refereeWall_internal{}
	r, id = trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir(), BaseRed: true})
	if rec := trialStep_internal(t, r, id, nil); rec.Outcome.Result != "fault" || !strings.Contains(rec.Outcome.Reason, "green at the untouched base") {
		t.Fatalf("green at the base too: want a fault naming the referee, got %+v", rec.Outcome)
	}
}

// A red DONE-WHEN fails the attempt and the referee is not run; the gates
// run on a fresh export of the head, never on the attempt's own tree.
func TestTrialDoneWhenRedSkipsTheReferee(t *testing.T) {
	t.Parallel()
	w := &refereeWall_internal{}
	w.at = "head"
	w.red = map[string]bool{"head go test ./go": true}
	r, id := trialRunner_internal(t, w, Referee{Command: "./dispatch", Dir: t.TempDir()})
	rec := trialStep_internal(t, r, id, []string{"go test ./go"})
	if rec.Outcome.Result != "fail" || len(w.calls) != 0 {
		t.Fatalf("red DONE-WHEN: want fail and no referee, got %+v and %d referee runs", rec.Outcome, len(w.calls))
	}
	g := r.Git.(*trialGit_internal)
	if want := testCommitSHA + " " + filepath.Join(r.RootDir, "jobs", id, "repo"); !slices.Contains(g.exports, want) {
		t.Errorf("exports %q: want the head exported over the attempt's tree before its gates", g.exports)
	}
}

// The referee's command and directory are kept outside the job directory:
// the receipt there has neither, and the job is a trial.
func TestTrialRefereeKeptOutOfTheJobDirectory(t *testing.T) {
	t.Parallel()
	refDir := "/opt/nova/schema-referee"
	r, id := trialRunner_internal(t, &refereeWall_internal{}, Referee{Command: "./dispatch", Dir: refDir})
	b, err := os.ReadFile(filepath.Join(r.RootDir, "jobs", id, ReceiptName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), refDir) || strings.Contains(string(b), "dispatch") || !strings.Contains(string(b), `"isolation":"trial"`) {
		t.Fatalf("the job directory's receipt %s: want the isolation and no referee", b)
	}
	ref, ok, err := r.refereeOf_internal(id)
	if err != nil || !ok || ref.Dir != refDir || ref.Command != "./dispatch" {
		t.Fatalf("kept referee %+v %v %v", ref, ok, err)
	}
	info, _ := readReceipt_internal(filepath.Join(r.RootDir, "jobs", id))
	job, rec := buildJob_internal(NextResponse{Row: "vision.ds"}, info, filepath.Join(r.RootDir, "jobs", id), "127.0.0.1:9", time.Unix(1600, 0))
	if !job.Trial || rec.Isolation != IsolationTrial {
		t.Fatalf("job trial=%v record isolation=%q: want a trial", job.Trial, rec.Isolation)
	}
	read := info
	read.Kind = "read"
	if job, _ := buildJob_internal(NextResponse{}, read, "/j", "", time.Unix(1600, 0)); job.Trial {
		t.Fatal("a read of a trial stream's head is staged as a trial: reviewers read a checkout")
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
	mu   sync.Mutex
	cmds []edge.Cmd
}

func (e *trialExec_internal) Run(_ context.Context, c edge.Cmd) (edge.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cmds = append(e.cmds, c)
	return edge.Result{}, nil
}

// The agent's wall never reads the referee's directory: the harness's
// argv names it nowhere, a --wall-read grant that reaches it refuses the
// run before anything starts, and a sibling directory beside it (macOS's
// ~/sdk beside ~/sdk-referee) is no reach. The referee's own wall reads it,
// with the network denied outright.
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
	w := &OSReserveWall{Exec: fx, LookPath: look, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReadPaths: []string{sdk}, SDKRoots: []string{sdk}, WorkRoot: "/w/clones", MirrorRoot: "/w/mirror"}}
	if _, err := w.RunHarness(context.Background(), j, []string{"opencode", "run"}, nil, time.Minute); err != nil {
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
	j.RefereeDir = "/opt/nova/schema-referee:" + refDir
	for _, grant := range []string{home, refDir, filepath.Join(refDir, "go")} {
		fx := &trialExec_internal{}
		g := j
		g.TrialRead = grant
		w := &OSReserveWall{Exec: fx, LookPath: look, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox"}}
		if _, err := w.RunHarness(context.Background(), g, []string{"opencode", "run"}, nil, time.Minute); err == nil || !strings.Contains(err.Error(), "never reads") || len(fx.cmds) != 0 {
			t.Errorf("a --trial-read of %s reaches the referee's directory: want a refusal before the wall, got %v and %d commands", grant, err, len(fx.cmds))
		}
	}
	rx := &trialExec_internal{}
	rw := &OSReserveWall{Exec: rx, Config: WallConfig{ReserveBin: "nova-reserve", SandboxBin: "nova-sandbox", ReadPaths: []string{sdk}, NetDeny: true}}
	scratch := filepath.Join(home, "referee", "c1")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.RunReferee(context.Background(), Job{Consumer: "c1", Row: "r1", Repo: "o/schema", Forge: "github", JobDir: scratch, WorktreeDir: filepath.Join(scratch, "repo"), ProxyAddr: "127.0.0.1:7777", Needs: Needs{Proxy: true}},
		"./dispatch", []string{refDir}, []string{"NOVA_SPRINT_TAG_lang=go"}, time.Minute); err != nil {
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
// are refused, an entry absent on this bench is left out, and a link in a
// listed directory that leads into serialize is refused. Reversed: off a
// trial the bench's --wall-read of the SDK root is granted whole.
func TestTrialReadAllowList(t *testing.T) {
	t.Parallel()
	sdk, zig, bin, serialize := sdkTree_internal(t)
	cfg := WallConfig{ReadPaths: []string{sdk}, SDKRoots: []string{sdk}}
	j := Job{JobDir: "/w/jobs/c1", Trial: true, TrialRead: bin + ":" + zig + ":" + filepath.Join(sdk, "odin-absent")}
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
