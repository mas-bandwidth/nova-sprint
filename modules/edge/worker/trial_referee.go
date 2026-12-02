package worker

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// The referee (CARD-CONTRACT "Trial isolation", "The referee"): the
// candidate never judges itself. A trusted driver, the stream's referee
// command, runs in walls of its own that never run the candidate's code; the
// candidate's code runs in candidate walls that never read the driver's
// expected answers. Between them only the worker carries bytes:
//
//  1. stage: the driver, with the referee's directory readable, stages the
//     card's slot (NOVA_SPRINT_TAG_*) into its own scratch (NOVA_SPRINT_STAGED).
//  2. plan: the driver, reading only its scratch, writes plan.json into
//     NOVA_SPRINT_PLAN: the build command, the launch command, the limits,
//     and the cases' requests, one file each; never an expected response.
//  3. build, by the worker: a fresh export of the head in a candidate wall
//     (the trial's toolchains, no network, no referee, no ledger), the
//     plan's build command run once.
//  4. launch, by the worker, per case: a fresh candidate wall reading the
//     build, the case's request at NOVA_SPRINT_REQUEST (the launch command,
//     the coordinator's, puts it on the binary's stdin), stdout, stderr and
//     the exit bounded and kept in NOVA_SPRINT_RESULTS/<case>/.
//  5. judge: the driver, reading its scratch and the results, compares every
//     response with its ledger and, only when every case passed, prints
//     "NOVA-REFEREE-PASS <nonce>" last, the nonce a random one the worker
//     wrote at NOVA_SPRINT_NONCE_FILE for this run alone.
//
// Green is that line from a judge that exited 0. A stage or plan the driver
// could not make is the referee's fault (no candidate byte reached it); a
// build or launch the worker could not start is the worker's; anything the
// candidate did (a failed build, a crash, a timeout, a response the judge
// chokes on) is red. Reasons say only "referee red" or "referee green".

// RefereeWall runs a trial's walled commands (OSReserveWall has it; a wall
// without it faults a trial job with a referee): argv in j's tree, j.JobDir
// its only write, reads granted beside the trial's toolchains, env added to
// the sanitized environment, the network denied outright, its output capped
// at maxOutput bytes (0: edge's default).
type RefereeWall interface {
	RunWalled(ctx context.Context, j Job, argv []string, reads, env []string, timeout time.Duration, maxOutput int) (WallRunResult, error)
}

// RefereePlan is the driver's plan.json (step 2).
type RefereePlan struct {
	Build struct {
		Argv           []string `json:"argv"`
		TimeoutSeconds int      `json:"timeout_seconds"`
	} `json:"build"`
	Launch struct {
		Argv []string `json:"argv"`
	} `json:"launch"`
	Cases []struct {
		ID      string `json:"id"`
		Request string `json:"request"`
	} `json:"cases"`
	MaxRequestBytes    int `json:"max_request_bytes"`
	MaxResponseBytes   int `json:"max_response_bytes"`
	CaseTimeoutSeconds int `json:"case_timeout_seconds"`
}

// The plan's limits: its own when set, never above the worker's caps.
const (
	refereeMaxCases        = 10000
	refereeMaxPlanBytes    = 4 << 20
	refereeDefRequest      = 1 << 20
	refereeCapRequest      = 16 << 20
	refereeDefResponse     = 512 << 10 // a case's stdout and stderr, each: 1 MiB together
	refereeCapResponse     = 512 << 10
	refereeCapResults      = 64 << 20 // every case's output together: over it is red
	refereeDefCaseSeconds  = 60
	refereeCapCaseSeconds  = 600
	refereeDefBuildSeconds = 600
	// RefereePass starts the judge's last line when every case passed.
	RefereePass = "NOVA-REFEREE-PASS "
	// TrialRefereeBudget is the referee's own time, reserved out of the
	// card's deadline before the attempt (buildJob_internal,
	// doneWhenBound_internal): the attempt can spend none of it, and a
	// referee step that runs over it within it is the bench's fault.
	TrialRefereeBudget = 30 * time.Minute
	// refereeJudgeReserve is kept, of each run's budget, for the judge
	// after the cases.
	refereeJudgeReserve = 5 * time.Minute
)

var refereeCaseID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// refereeCaseIDOK: id names a case's results directory: refereeCaseID, not
// . or .., not build.
func refereeCaseIDOK(id string) bool {
	return refereeCaseID.MatchString(id) && id != "." && id != ".." && id != "build"
}

// limit is v within (0, cap], def when unset.
func limit_internal(v, def, cap int) int {
	if v <= 0 {
		return def
	}
	return min(v, cap)
}

// refereeEnv_internal is the driver's environment for rec's card: its
// producer and consumer, stream, PATHS, TAGS (whole, and one name per key)
// and the head it judges.
func refereeEnv_internal(rec JobRecord, brief string, paths []string, head string) []string {
	tags, _ := card.Tags(brief)
	var words []string
	env := []string{"NOVA_SPRINT_CARD=" + rec.Producer, "NOVA_SPRINT_CONSUMER=" + rec.Consumer, "NOVA_SPRINT_STREAM=" + rec.Stream,
		"NOVA_SPRINT_HEAD=" + head, "NOVA_SPRINT_PATHS=" + strings.Join(paths, ",")}
	for _, t := range tags {
		words = append(words, t[0]+"="+t[1])
		env = append(env, "NOVA_SPRINT_TAG_"+t[0]+"="+t[1])
	}
	return append(env, "NOVA_SPRINT_TAGS="+strings.Join(words, " "))
}

// refereeVerdict is one referee run's: green, red, or a fault (why).
type refereeVerdict struct {
	green bool
	fault string
	// config: the fault is the referee's configuration's (a plan over its
	// budget), a route fault the first time (trialConfigReason_internal)
	config bool
	// the plan's cases and its need at its bounds before any per-case
	// overhead; and the per-case overhead measured (each launch's mean
	// time: at the base, where the candidate answers nothing, the wall's
	// own cost)
	cases    int
	need     time.Duration
	overhead time.Duration
}

// refereeOpt_internal is how a referee run goes: overhead, the per-case
// time counted beside each case's bound in the plan's fit; planOnly, the
// driver's stage and plan and the fit alone (staging's check of a referee
// that has no base run).
type refereeOpt_internal struct {
	overhead time.Duration
	planOnly bool
}

// trialCaseOverhead is the per-case overhead the fit counts before one is
// measured (a trial user's wall: sudo, the resets, the copy in and out).
const trialCaseOverhead = 3 * time.Second

// refereeRun_internal is the referee protocol at rev (above).
func (r *Runner) refereeRun_internal(ctx context.Context, rec JobRecord, ref Referee, refDir, rev string, brief string, paths []string, rw RefereeWall, tg TrialGit, budget time.Duration, opt refereeOpt_internal) refereeVerdict {
	if budget <= 0 { // the reserved budget is gone: the bench's delay, never a pass
		return refereeVerdict{fault: "no time is left of the referee's reserved budget"}
	}
	deadline := r.Now().Add(budget)
	remaining := func() time.Duration { return deadline.Sub(r.Now()) }
	driverDir, err := r.trialDir_internal(rec.Consumer, TrialDriver)
	if err != nil {
		return refereeVerdict{fault: err.Error()}
	}
	staged, plan, results, secret := filepath.Join(driverDir, "staged"), filepath.Join(driverDir, "plan"), filepath.Join(driverDir, "results"), filepath.Join(driverDir, "secret")
	for _, d := range []string{staged, plan, results, secret, filepath.Join(driverDir, "home"), filepath.Join(driverDir, "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return refereeVerdict{fault: err.Error()}
		}
	}
	argv, why := edge.ParseGate(ref.Command)
	if why != "" {
		return refereeVerdict{fault: "the referee command is not one command: " + why}
	}
	driver := Job{Consumer: rec.Consumer, Row: rec.Row, Repo: rec.Repo, Forge: rec.Forge, JobDir: driverDir, WorktreeDir: driverDir, Trial: true, TrialRead: rec.TrialRead, TrialLang: rec.TrialLang, RefereeDir: ref.Dir}
	env := append(refereeEnv_internal(rec, brief, paths, rev), "NOVA_SPRINT_STAGED="+staged, "NOVA_SPRINT_PLAN="+plan, "NOVA_SPRINT_RESULTS="+results)
	phase := func(name string, reads []string, extra ...string) (WallRunResult, error) {
		res, err := rw.RunWalled(ctx, driver, argv, reads, append(append(env[:len(env):len(env)], "NOVA_SPRINT_REFEREE_PHASE="+name), extra...), remaining(), 0)
		r.keepRefereeLog_internal(rec, "driver "+name, rev, res)
		var own *WallTimeoutError
		if errors.As(err, &own) { // the referee's own step over its own budget: the bench's
			return res, fmt.Errorf("the referee's %s ran over its budget: %w", name, err)
		}
		return res, err
	}
	// 1, 2: the driver alone, before any candidate byte exists
	if res, err := phase("stage", []string{refDir}, "NOVA_SPRINT_REFEREE_DIR="+refDir); err != nil || res.ExitCode != 0 {
		return refereeVerdict{fault: fmt.Sprintf("the referee could not stage the card's slot (%v): see the referee log", errOrExit_internal(err, res))}
	}
	if res, err := phase("plan", nil, "NOVA_SPRINT_REFEREE_DIR="+staged); err != nil || res.ExitCode != 0 {
		return refereeVerdict{fault: fmt.Sprintf("the referee could not plan its cases (%v): see the referee log", errOrExit_internal(err, res))}
	}
	p, err := readRefereePlan_internal(plan)
	if err != nil {
		return refereeVerdict{fault: "the referee's plan: " + err.Error()}
	}
	if len(p.Cases) == 0 {
		return refereeVerdict{} // an empty case set is red
	}
	// the plan must fit the budget whatever the candidate does: a build and
	// every case at their bounds, and the judge after; else the referee's
	// plan, not the candidate, is at fault
	buildTimeout := time.Duration(limit_internal(p.Build.TimeoutSeconds, refereeDefBuildSeconds, int(TrialRefereeBudget/time.Second))) * time.Second
	caseTimeout := time.Duration(limit_internal(p.CaseTimeoutSeconds, refereeDefCaseSeconds, refereeCapCaseSeconds)) * time.Second
	need0 := buildTimeout + time.Duration(len(p.Cases))*caseTimeout + refereeJudgeReserve
	if need := need0 + time.Duration(len(p.Cases))*opt.overhead; need > remaining() {
		return refereeVerdict{fault: fmt.Sprintf("the referee's plan needs %s at its bounds (build, %d cases at %s each beside their bound, the judge), more than the %s left of its budget", need, len(p.Cases), opt.overhead, remaining().Round(time.Second)), config: true}
	}
	if opt.planOnly {
		return refereeVerdict{cases: len(p.Cases), need: need0}
	}
	var launched time.Duration
	// 3: the candidate's build
	candDir, err := r.trialDir_internal(rec.Consumer, TrialCandidate)
	if err != nil {
		return refereeVerdict{fault: err.Error()}
	}
	build := filepath.Join(candDir, "build")
	if err := tg.ExportTree(ctx, r.clonePath_internal(rec.Consumer), rev, filepath.Join(build, "repo")); err != nil {
		return refereeVerdict{fault: err.Error()}
	}
	for _, sub := range []string{"home", "tmp"} {
		if err := os.MkdirAll(filepath.Join(build, sub), 0o755); err != nil {
			return refereeVerdict{fault: err.Error()}
		}
	}
	built := filepath.Join(candDir, "built")
	cand := Job{Consumer: rec.Consumer, Row: rec.Row, Repo: rec.Repo, Forge: rec.Forge, JobDir: build, WorktreeDir: filepath.Join(build, "repo"), Trial: true, TrialRead: rec.TrialRead, TrialLang: rec.TrialLang, RefereeDir: ref.Dir,
		TrialUser: true, TrialCwd: "repo", TrialInputs: map[string]string{"repo": filepath.Join(build, "repo")}, TrialOutputs: []string{"repo"}, TrialOutDir: built}
	res, err := rw.RunWalled(ctx, cand, p.Build.Argv, nil, nil, buildTimeout, 0)
	r.keepRefereeLog_internal(rec, "candidate build", rev, res)
	if verdict, done := candidateFault_internal(err); done {
		return verdict
	}
	if err := keepResult_internal(filepath.Join(results, "build"), res, err); err != nil {
		return refereeVerdict{fault: err.Error()}
	}
	if err != nil || res.ExitCode != 0 {
		return refereeVerdict{} // the candidate does not build: red
	}
	// 4: one fresh wall per case, reading the build and its request
	maxReq, maxResp := limit_internal(p.MaxRequestBytes, refereeDefRequest, refereeCapRequest), limit_internal(p.MaxResponseBytes, refereeDefResponse, refereeCapResponse)
	total := 0
	for i, c := range p.Cases {
		run := filepath.Join(candDir, "run-"+strconv.Itoa(i))
		req := filepath.Join(run, "request.json")
		if err := os.MkdirAll(filepath.Join(run, "home"), 0o755); err != nil {
			return refereeVerdict{fault: err.Error()}
		}
		if err := os.MkdirAll(filepath.Join(run, "tmp"), 0o755); err != nil {
			return refereeVerdict{fault: err.Error()}
		}
		if err := copyRegular_internal(filepath.Join(plan, c.Request), req, int64(maxReq)); err != nil {
			return refereeVerdict{fault: fmt.Sprintf("the referee's request %s: %v", c.ID, err)}
		}
		launch := Job{Consumer: rec.Consumer, Row: rec.Row, Repo: rec.Repo, Forge: rec.Forge, JobDir: run, WorktreeDir: filepath.Join(build, "repo"), Trial: true, TrialRead: rec.TrialRead, TrialLang: rec.TrialLang, RefereeDir: ref.Dir,
			TrialUser: true, TrialCwd: "repo", TrialInputs: map[string]string{"repo": filepath.Join(built, "repo"), "request.json": req}}
		// the launch reads nothing beside its inputs: the build's tree and the
		// request are copied in (TrialInputs), and a read of the worker's
		// root, under the login's home, is refused on a trial user's wall
		began := r.Now() // the case's whole cost: the slot, the resets, the kill, the copies in and out, the run
		res, err := rw.RunWalled(ctx, launch, p.Launch.Argv, nil, []string{"NOVA_SPRINT_REQUEST=" + req, "NOVA_SPRINT_BUILD=" + filepath.Join(run, "repo")}, caseTimeout, maxResp)
		res.Elapsed = max(res.Elapsed, r.Now().Sub(began))
		if verdict, done := candidateFault_internal(err); done {
			return verdict
		}
		launched += res.Elapsed
		if total += len(res.Stdout); total > refereeCapResults { // the candidate's responses over every case's bound together: red (stderr is capped per case only)
			return refereeVerdict{}
		}
		if err := keepResult_internal(filepath.Join(results, c.ID), res, err); err != nil {
			return refereeVerdict{fault: err.Error()}
		}
		r.report("removing a candidate run's scratch", removeTree_internal(run))
	}
	// 5: the judge, with this run's nonce
	nonce, err := newNonce_internal()
	if err != nil {
		return refereeVerdict{fault: err.Error()}
	}
	nonceFile := filepath.Join(secret, "nonce")
	if err := os.WriteFile(nonceFile, []byte(nonce+"\n"), 0o600); err != nil {
		return refereeVerdict{fault: err.Error()}
	}
	res, err = phase("judge", nil, "NOVA_SPRINT_REFEREE_DIR="+staged, "NOVA_SPRINT_NONCE_FILE="+nonceFile)
	if err != nil { // the judge did not run, or ran over the referee's own budget: the bench's
		return refereeVerdict{fault: "the referee's judge: " + err.Error()}
	}
	switch res.ExitCode {
	case 125, 126, 127, 137: // the wall's refusal, a judge it could not run, a kill: the bench's
		return refereeVerdict{fault: fmt.Sprintf("the referee's judge exited %d (the wall's or the kernel's, not a verdict): see the referee log", res.ExitCode)}
	}
	v := refereeVerdict{green: res.ExitCode == 0 && lastLine_internal(res.Stdout) == RefereePass+nonce, cases: len(p.Cases), need: need0}
	if len(p.Cases) > 0 {
		v.overhead = launched / time.Duration(len(p.Cases))
	}
	return v
}

// candidateFault_internal: a walled run the worker could not start (no
// slot, nova-reserve before a slot, a command that never ran) is the
// worker's fault; a timeout or anything the run did is not.
func candidateFault_internal(err error) (refereeVerdict, bool) {
	var own *WallTimeoutError
	if err == nil || errors.As(err, &own) {
		return refereeVerdict{}, false
	}
	return refereeVerdict{fault: "the worker could not run the referee's walled command: " + err.Error()}, true
}

func errOrExit_internal(err error, res WallRunResult) string {
	if err != nil {
		return err.Error()
	}
	return "exit " + strconv.Itoa(res.ExitCode)
}

// keepResult_internal writes one candidate run's result for the judge:
// stdout, stderr, exit ("timeout" when the wall's timeout killed it) and
// truncated ("true" when its output ran over the bound).
func keepResult_internal(dir string, res WallRunResult, err error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	exit := strconv.Itoa(res.ExitCode)
	var own *WallTimeoutError
	if errors.As(err, &own) {
		exit = "timeout"
	}
	for name, data := range map[string][]byte{"stdout": res.Stdout, "stderr": res.Stderr, "exit": []byte(exit + "\n"), "truncated": []byte(strconv.FormatBool(res.Truncated) + "\n")} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// readRefereePlan_internal reads and checks dir/plan.json: a regular file
// within its bound, a build and a launch command, at most refereeMaxCases
// cases, each id unique and plain, each request a plain relative path in
// dir.
func readRefereePlan_internal(dir string) (RefereePlan, error) {
	var p RefereePlan
	f, err := os.OpenFile(filepath.Join(dir, "plan.json"), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return p, err
	}
	defer func() { _ = f.Close() }() // read only
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > refereeMaxPlanBytes {
		return p, fmt.Errorf("plan.json is not a regular file within %d bytes (%v)", refereeMaxPlanBytes, err)
	}
	if err := json.NewDecoder(f).Decode(&p); err != nil {
		return p, fmt.Errorf("plan.json: %w", err)
	}
	switch {
	case len(p.Build.Argv) == 0 || len(p.Launch.Argv) == 0:
		return p, errors.New("plan.json names no build or no launch command")
	case len(p.Cases) > refereeMaxCases:
		return p, fmt.Errorf("plan.json has %d cases, more than %d", len(p.Cases), refereeMaxCases)
	}
	seen := map[string]bool{}
	for _, c := range p.Cases {
		if !refereeCaseIDOK(c.ID) || seen[c.ID] || !filepath.IsLocal(c.Request) {
			return p, fmt.Errorf("plan.json case %q: an id is 1 to 128 of a-z A-Z 0-9 . _ -, unique, not build; a request a path in the plan directory", c.ID)
		}
		seen[c.ID] = true
	}
	return p, nil
}

// copyRegular_internal copies src, a regular file (no link followed) of at
// most max bytes, to dst.
func copyRegular_internal(src, dst string, max int64) error {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // read only
	if fi, err := in.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > max {
		return fmt.Errorf("not a regular file within %d bytes (%v)", max, err)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(in, max))
	return errors.Join(err, out.Close())
}

// newNonce_internal is a run's random nonce.
func newNonce_internal() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("the referee's nonce: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// lastLine_internal is out's last line that is not empty.
func lastLine_internal(out []byte) string {
	lines := strings.Split(strings.TrimRight(string(out), "\r\n \t"), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// refereeAt_internal is rec's kept referee and the directory of it on this
// bench, its wall and git, or why there is none: a configuration's, found
// at staging before the attempt starts (TrialConfigError), and after the
// start only if it changed, then nothing scoreable. ok false with no error:
// the receipt named no referee.
func (r *Runner) refereeAt_internal(rec JobRecord) (ref Referee, refDir string, rw RefereeWall, tg TrialGit, ok bool, err error) {
	ref, ok, err = r.refereeOf_internal(rec.Consumer)
	switch {
	case err != nil:
		return ref, "", nil, nil, false, err
	case !ok && rec.RefereeRequired:
		return ref, "", nil, nil, false, &TrialConfigError{Why: "the take receipt named a referee and none is kept for " + rec.Consumer}
	case !ok:
		return ref, "", nil, nil, false, nil
	}
	rw, okWall := r.Wall.(RefereeWall)
	tg, okGit := r.Git.(TrialGit)
	if r.Wall == nil || r.Git == nil || !okWall || !okGit {
		return ref, "", nil, nil, false, &TrialConfigError{Why: "this worker's wall or git cannot run a referee"}
	}
	dirs := RefereeDirs(ref.Dir)
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return ref, d, rw, tg, true, nil
		}
	}
	return ref, "", nil, nil, false, &TrialConfigError{Why: fmt.Sprintf("no referee directory (%s) is a directory on %s: deploy it there", strings.Join(dirs, ", "), r.Host)}
}

// refereeStage_internal checks rec's referee at staging, before the
// attempt starts, so a configuration's error holds the card instead of
// failing an attempt: the referee kept, its directory on this bench, and,
// with BaseRed, the whole protocol at the untouched base, which must be
// red (green, or a plan over its budget, is a TrialConfigError; a red is
// kept per repository, base and referee for the life of the worker). Any
// other error is the bench's, a fault before the start.
func (r *Runner) refereeStage_internal(ctx context.Context, jobDir string, rec *JobRecord) error {
	ref, refDir, rw, tg, ok, err := r.refereeAt_internal(*rec)
	if err != nil || !ok {
		return err
	}
	info, err := readReceipt_internal(jobDir)
	if err != nil {
		return err
	}
	key := r.refereeKey_internal(*rec, ref, refDir)
	budget := TrialRefereeBudget
	if rec.DeadlineAt > 0 { // the base's run comes out of the attempt's time, never the head's reserve
		budget = min(budget, time.Unix(rec.DeadlineAt, 0).Sub(r.Now())-time.Duration(rec.TrialReserve)*time.Second-r.Timeouts.Push)
	}
	r.mu.Lock()
	_, red := r.trialBase[key]
	r.mu.Unlock()
	if !ref.BaseRed || rec.BaseSHA == "" || red {
		// the plan's fit, at the overhead measured or assumed: the driver's
		// stage and plan alone, no candidate
		// against the referee's own reserve (the head's budget), not the
		// time left now
		b := r.refereeRun_internal(ctx, *rec, ref, refDir, cmp.Or(rec.BaseSHA, rec.PriorHead), info.Brief, info.Paths, rw, tg, TrialRefereeBudget, refereeOpt_internal{overhead: r.caseOverhead_internal(key), planOnly: true})
		switch {
		case b.config:
			return &TrialConfigError{Why: "the referee's plan: " + b.fault}
		case b.fault != "":
			return fmt.Errorf("the referee's plan did not run: %s", b.fault)
		}
		if red {
			rec.RefereeBase = verdictWord_internal(false)
		}
		return nil
	}
	b := r.refereeRun_internal(ctx, *rec, ref, refDir, rec.BaseSHA, info.Brief, info.Paths, rw, tg, budget, refereeOpt_internal{overhead: trialCaseOverhead})
	switch {
	case b.config:
		return &TrialConfigError{Why: "the referee at the base: " + b.fault}
	case b.fault != "":
		return fmt.Errorf("the referee at the base did not run: %s", b.fault)
	case b.green:
		return &TrialConfigError{Why: "the referee is green at the untouched base " + rec.BaseSHA + ", so it does not tell the work from none: fix the referee (" + r.refereeLogPath_internal(*rec) + " on " + r.Host + ")"}
	case b.need+time.Duration(b.cases)*b.overhead > TrialRefereeBudget:
		// the head's run at the overhead the base's measured
		return &TrialConfigError{Why: fmt.Sprintf("the referee's plan needs %s with the %s a case the base's run took beside its bound (%d cases), more than its %s budget", b.need+time.Duration(b.cases)*b.overhead, b.overhead, b.cases, TrialRefereeBudget)}
	}
	rec.RefereeBase = verdictWord_internal(false)
	r.mu.Lock()
	r.trialBase[key] = true
	r.trialOverhead[key] = b.overhead
	r.mu.Unlock()
	return nil
}

// refereeKey_internal keys what the worker keeps of a referee at a base:
// its red there and its measured per-case overhead.
func (r *Runner) refereeKey_internal(rec JobRecord, ref Referee, refDir string) string {
	return "referee\x00" + rec.Repo + "\x00" + rec.BaseSHA + "\x00" + ref.Command + "\x00" + refDir
}

// caseOverhead_internal is the per-case overhead the fit counts: the base's
// run's measure, at least trialCaseOverhead.
func (r *Runner) caseOverhead_internal(key string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return max(r.trialOverhead[key], trialCaseOverhead)
}

// refereeStep_internal runs rec's referee at its head after its DONE-WHENs
// and stream gates (the protocol above); its configuration and the base's
// red were checked at staging (refereeStage_internal). Whatever keeps it
// from a verdict now is a fault the report scores a fail
// (trialFinal_internal): never green without it. red: the attempt is not
// green, and out is its outcome.
func (r *Runner) refereeStep_internal(ctx context.Context, jobDir string, rec *JobRecord) (out Outcome, red bool) {
	fault := func(why string) (Outcome, bool) {
		return Outcome{Result: "fault", Head: rec.PushedHead, Reason: TailBytes([]byte("referee did not run: "+why), MaxReasonBytes)}, true
	}
	ref, refDir, rw, tg, ok, err := r.refereeAt_internal(*rec)
	switch {
	case err != nil:
		return fault(err.Error())
	case !ok:
		return Outcome{}, false
	}
	info, err := readReceipt_internal(jobDir)
	if err != nil {
		return fault(err.Error())
	}
	logPath := r.refereeLogPath_internal(*rec)
	budget := func() time.Duration { // the reserved budget, never past the card's deadline less the push
		if rec.DeadlineAt <= 0 {
			return TrialRefereeBudget
		}
		left := time.Unix(rec.DeadlineAt, 0).Sub(r.Now()) - r.Timeouts.Push
		return min(TrialRefereeBudget, left)
	}
	v := r.refereeRun_internal(ctx, *rec, ref, refDir, rec.Outcome.Head, info.Brief, info.Paths, rw, tg, budget(), refereeOpt_internal{overhead: r.caseOverhead_internal(r.refereeKey_internal(*rec, ref, refDir))})
	if v.fault != "" {
		return fault(v.fault)
	}
	rec.RefereeHead = verdictWord_internal(v.green)
	if !v.green {
		return Outcome{Result: "fail", Head: rec.PushedHead, Reason: "referee red; the DONE-WHENs were green; the referee's log is kept on " + r.Host + " at " + logPath}, true
	}
	return Outcome{}, false
}

func verdictWord_internal(green bool) string {
	if green {
		return "green"
	}
	return "red"
}

// refereeLogPath_internal is where rec's referee output is kept.
func (r *Runner) refereeLogPath_internal(rec JobRecord) string {
	return filepath.Join(r.RootDir, RefereeLogsDir, fmt.Sprintf("%s@%d.log", rec.Consumer, rec.Gen))
}

// keepRefereeLog_internal appends one walled run's output to rec's
// referee log, outside every job directory.
func (r *Runner) keepRefereeLog_internal(rec JobRecord, what, rev string, res WallRunResult) {
	p := r.refereeLogPath_internal(rec)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.report("keeping the referee's log", err)
		return
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		r.report("keeping the referee's log", err)
		return
	}
	_, err = fmt.Fprintf(f, "== %s at %s: exit %d\n%s\n", what, rev, res.ExitCode, res.Output)
	r.report("keeping the referee's log", errors.Join(err, f.Close()))
}

// refereeReserve_internal is the referee's time reserved out of a trial
// card's deadline: its budget, twice with the base's run; none without a
// referee.
func refereeReserve_internal(referee, _ bool) time.Duration {
	if !referee {
		return 0
	}
	return TrialRefereeBudget // the base's run is at staging, out of the attempt's time
}
