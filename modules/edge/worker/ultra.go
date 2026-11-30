package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
)

// The worker's side of ultracode mode (attempts.go): where attempts and
// reviewers live, how each runs, and how the winner is handed to the job.
//
// Each attempt is <root>/attempts/<consumer>/a<k>, a job directory of its
// own (home, tmp, data, repo), staged from the work clone as the job's own
// tree is, run in the wall as the job's harness is, under its own proxy key
// (<consumer>~a<k>). It never pushes and never reports: its seal step
// bundles its commits in its own directory, its tree is put at that head
// (what the harness left outside PATHS discarded), and its DONE-WHENs run
// there. Each reviewer is <root>/attempts/<consumer>/a<k>r<round>s<seat>:
// a read's tree staged at the attempt's start, the attempt's bundle applied
// in the wall, and a read harness run on it. The winner's bundle is applied
// to the job's own tree in the wall, and the job goes on from there exactly
// as a single attempt's: seal, collect, push, stream merge, gates, report.
// Nothing of a group outlives it: every directory is the job's processes'
// (OSKillJob finds them by the wall's marks) and is removed before the
// winner is handed on; a restart sweeps the row's attempts root before it
// hooks in (sweepAttempts_internal).

// AttemptsDir holds the attempt and reviewer directories:
// <root>/attempts/<consumer>/<id>.
const AttemptsDir = "attempts"

// attemptRowFile names, in <root>/attempts/<consumer>, the row whose group
// it is, written by the worker (the wall writes only below it).
const attemptRowFile = "row"

// attemptBundle is the attempt's bundle as copied into a reviewer's or the
// job's directory, for the wall to apply.
const attemptBundle = "attempt.bundle"

// Every attempt but the first gets one of these at the end of its card's
// text, so the attempts differ in how they go about it as well as in their
// sampling (inky samples each request with a fresh seed). Guesses, not
// measured.
var attemptAngles = []string{
	"",
	"Approach for this attempt: before editing, read the tests the DONE-WHEN runs, and plan the smallest change that makes them pass.",
	"Approach for this attempt: first run the DONE-WHEN to see it fail, then fix the cause it shows, not the symptom.",
	"Approach for this attempt: prefer the simplest, most conventional change that fits the code around it, and run the DONE-WHEN again before you finish.",
}

// Each reviewer seat reads with its own focus.
var reviewFocuses = []string{
	"Pre-submit review focus: correctness against the card. Does the diff do everything the card asks, and nothing that breaks what it touches?",
	"Pre-submit review focus: the tests. Do the DONE-WHEN tests exercise this change (would they fail without it), and does the change hold for the cases the card names?",
	"Pre-submit review focus: a cold read. Read the diff as a stranger, without the card's reasoning: look for bugs, unsafe or unrelated edits, and edits outside the card's PATHS.",
}

// LaneReader reads the provider's lanes (inky's /health); ok false when
// they cannot be read.
type LaneReader func(ctx context.Context) (l Lanes, ok bool)

func attemptID_internal(consumer string, k int) string { return fmt.Sprintf("%s~a%d", consumer, k+1) }

func (r *Runner) attemptsRoot_internal(consumer string) string {
	return filepath.Join(r.RootDir, AttemptsDir, consumer)
}

func (r *Runner) attemptDir_internal(consumer string, k int) string {
	return filepath.Join(r.attemptsRoot_internal(consumer), fmt.Sprintf("a%d", k+1))
}

func (r *Runner) reviewDir_internal(consumer string, k, round, seat int) string {
	return filepath.Join(r.attemptsRoot_internal(consumer), fmt.Sprintf("a%dr%ds%d", k+1, round, seat+1))
}

// holdLanes_internal counts the lanes this worker's attempts and reviewers
// hold (freeLanes_internal).
func (r *Runner) holdLanes_internal(d int) {
	r.mu.Lock()
	r.lanesHeld += d
	r.mu.Unlock()
}

func (r *Runner) lanes_internal(ctx context.Context) (Lanes, bool, int) {
	r.mu.Lock()
	held := r.lanesHeld
	r.mu.Unlock()
	if r.Lanes == nil {
		return Lanes{}, false, held
	}
	l, ok := r.Lanes(ctx)
	return l, ok, held
}

// ultraHooks_internal runs one job's attempt group on the worker.
type ultraHooks_internal struct {
	r            *Runner
	ctx          context.Context
	job          Job
	rec          JobRecord
	wantR        int
	autoR        bool
	mu           sync.Mutex
	reviewerDirs map[int][]string // per attempt: its reviewers' directories ever made
	attemptJobs  map[int]Job      // per attempt: its job as staged, for its fix round
}

func (u *ultraHooks_internal) Reviewers() int {
	l, ok, held := u.r.lanes_internal(u.ctx)
	return planReviews_internal(u.wantR, u.autoR, l, ok, held)
}

// attemptJob_internal is attempt k's job: the card's, in its own directory,
// under its own proxy key, with its angle.
func (u *ultraHooks_internal) attemptJob_internal(k int) Job {
	j := u.job
	j.Consumer, j.JobDir = attemptID_internal(u.job.Consumer, k), u.r.attemptDir_internal(u.job.Consumer, k)
	j.WorktreeDir = filepath.Join(j.JobDir, "repo")
	if a := attemptAngles[k%len(attemptAngles)]; a != "" {
		j.Prose = strings.TrimSpace(cmp.Or(j.Prose, j.Brief)) + "\n\n" + a
	}
	return j
}

// Attempt: see attemptHooks. Stage (first run), harness, seal, settle, gates.
func (u *ultraHooks_internal) Attempt(ctx context.Context, k int, finding string) attemptEnd {
	r := u.r
	j := u.attemptJob_internal(k)
	rec := u.rec
	rec.Consumer, rec.State, rec.PID, rec.Nonce, rec.Outcome, rec.Cost = j.Consumer, JobTaken, 0, "", Outcome{}, Cost{}
	if finding == "" {
		if err := u.stage_internal(ctx, &j, &rec); err != nil {
			if ctx.Err() != nil {
				return attemptEnd{}
			}
			return attemptEnd{Out: Outcome{Result: "fault", Reason: "staging fault: " + err.Error()}}
		}
		u.mu.Lock()
		u.attemptJobs[k] = j
		u.mu.Unlock()
	} else {
		u.mu.Lock()
		j = u.attemptJobs[k]
		u.mu.Unlock()
		j.Finding = finding
		if err := writeJobMD_internal(j); err != nil {
			return attemptEnd{Out: Outcome{Result: "fault", Reason: err.Error()}}
		}
	}
	h, err := r.harnessFor_internal(j.HarnessName)
	if err != nil {
		return attemptEnd{Out: Outcome{Result: "fault", Reason: err.Error()}}
	}
	r.holdLanes_internal(1)
	res, runErr := r.runStep_internal(ctx, j, &rec)
	r.holdLanes_internal(-1)
	var cost Cost
	if c, ok := h.Usage(j); ok {
		cost = c
	}
	switch {
	case ctx.Err() != nil:
		return attemptEnd{Cost: cost}
	case errors.Is(runErr, ErrNoSlot):
		return attemptEnd{NoSlot: true, Cost: cost}
	}
	j.ProxyStatus = cmp.Or(j.ProxyStatus, r.Proxy.ConsumeStatus(j.Consumer))
	out := ClassifyJob(h, j, res.ExitCode, res.Elapsed, r.Timeouts.LaunchGrace, res.Output)
	if fault, why := isInfraFault_internal(res, runErr); fault && out.Result != "fault" && (runErr != nil || (out.Result != "ok" && out.Result != "yes" && out.Result != "fix")) {
		out = Outcome{Result: "fault", Reason: why}
	}
	if out.Result == "fault" || card.Refuted(out.Reason) {
		return attemptEnd{Out: out, Cost: cost}
	}
	// The verdict is the head's, as a single attempt's (harvestWorkHead_internal).
	head, end := u.sealAndSettle_internal(ctx, j, rec)
	if end != nil {
		end.Cost = cost
		return *end
	}
	for _, cmd := range rec.DoneWhen {
		if strings.TrimSpace(cmd) == "" || r.Wall == nil {
			continue
		}
		o, red, _ := r.doneWhen_internal(ctx, j, rec, doneWhenGate, cmd)
		if ctx.Err() != nil {
			return attemptEnd{Cost: cost}
		}
		if red {
			o.Head = ""
			return attemptEnd{Out: o, Cost: cost}
		}
	}
	r.logStep_internal(j.Row, j.Consumer, "attempt", "passed its done-whens at "+head, 0)
	return attemptEnd{Passed: true, Head: head, Cost: cost}
}

// stage_internal makes a fresh job directory for j and stages its tree.
func (u *ultraHooks_internal) stage_internal(ctx context.Context, j *Job, rec *JobRecord) error {
	r := u.r
	for _, sub := range []string{"home", "tmp", "data"} {
		if err := os.MkdirAll(filepath.Join(j.JobDir, sub), 0o755); err != nil {
			return err
		}
	}
	if r.Git != nil {
		stageCtx, cancel := context.WithTimeout(ctx, r.Timeouts.Stage)
		staged, err := r.Git.StageWorktree(stageCtx, *j)
		cancel()
		if err != nil {
			return err
		}
		j.PreMerge, rec.PreMerge = staged.Merge, staged.Merge
	}
	if err := writeJobMD_internal(*j); err != nil {
		return err
	}
	rec.State = JobStaged
	return WriteJobRecord(j.JobDir, *rec)
}

// settleScript_internal puts the attempt's tree at the head its seal
// committed, discarding what the harness left outside PATHS (as
// resetArgv_internal does for a job's tree), and prints that head.
const settleScript_internal = `set -e; git checkout -q -f --detach HEAD; git clean -q -f -d; git rev-parse HEAD`

// sealAndSettle_internal is the seal step in the attempt's tree and its
// settle; the head, or how the attempt ended when it has none.
func (u *ultraHooks_internal) sealAndSettle_internal(ctx context.Context, j Job, rec JobRecord) (string, *attemptEnd) {
	r := u.r
	if r.Wall == nil {
		return "", &attemptEnd{Out: Outcome{Result: "fault", Reason: "no wall to run the seal step in"}}
	}
	base := cmp.Or(rec.PriorHead, rec.BaseSHA)
	msg := u.job.Consumer + ": the harness's work, committed by nova-worker\n\nThe harness left its changes uncommitted; the worker's seal step committed those inside the card's PATHS.\n"
	res, err := r.Wall.RunStep(ctx, j, sealArgv_internal(j.JobDir, base, j.CommitName, j.CommitEmail, msg, j.Paths), r.Timeouts.RebaseAndTest)
	if ctx.Err() != nil {
		return "", &attemptEnd{}
	}
	if fault, why := isInfraFault_internal(res, err); fault || res.ExitCode != 0 {
		return "", &attemptEnd{Out: Outcome{Result: "fault", Reason: "seal fault: " + cmp.Or(why, fmt.Sprintf("exit %d: %s", res.ExitCode, TailBytes(res.Output, 512)))}}
	}
	if fi, err := os.Lstat(filepath.Join(j.JobDir, SealNone)); err == nil && fi.Mode().IsRegular() {
		return "", &attemptEnd{Out: Outcome{Result: "fail", Reason: "harness reported ok without advancing HEAD past base_sha and prior_head, and left nothing inside PATHS to commit"}}
	}
	res, err = r.Wall.RunStep(ctx, j, []string{"sh", "-c", settleScript_internal}, r.Timeouts.RebaseAndTest)
	if ctx.Err() != nil {
		return "", &attemptEnd{}
	}
	lines := strings.Fields(string(res.Stdout))
	if fault, why := isInfraFault_internal(res, err); fault || res.ExitCode != 0 || len(lines) == 0 {
		return "", &attemptEnd{Out: Outcome{Result: "fault", Reason: "settle fault: " + cmp.Or(why, fmt.Sprintf("exit %d: %s", res.ExitCode, TailBytes(res.Output, 512)))}}
	}
	return lines[len(lines)-1], nil
}

// Review: see attemptHooks. A read's tree at the attempt's start, the
// attempt's bundle applied, a read harness with the seat's focus.
func (u *ultraHooks_internal) Review(ctx context.Context, k, round, seat int, cand attemptEnd) (end reviewEnd) {
	r := u.r
	dir := r.reviewDir_internal(u.job.Consumer, k, round, seat)
	u.mu.Lock()
	u.reviewerDirs[k] = append(u.reviewerDirs[k], dir)
	u.mu.Unlock()
	defer u.dropDir_internal(dir)
	j := u.job
	j.Kind, j.Consumer, j.JobDir, j.WorktreeDir, j.PreMerge = "read", fmt.Sprintf("%s~a%dr%ds%d", u.job.Consumer, k+1, round, seat+1), dir, filepath.Join(dir, "repo"), nil
	start := cmp.Or(u.job.PriorHead, u.job.BaseSHA)
	j.Head = start
	rec := JobRecord{Consumer: j.Consumer, Producer: j.Producer, Kind: "read", Row: j.Row, Stream: j.Stream, Repo: j.Repo, Base: j.Base,
		BaseSHA: j.BaseSHA, TargetHead: cand.Head, Epoch: j.Epoch, Gen: j.Gen, State: JobTaken, StartedAt: u.rec.StartedAt, DeadlineAt: u.rec.DeadlineAt, Forge: j.Forge, Harness: j.HarnessName}
	fault := func(why string) reviewEnd { return reviewEnd{Verdict: reviewFault, Finding: why} }
	if err := u.stage_internal(ctx, &j, &rec); err != nil {
		return fault("staging fault: " + err.Error())
	}
	if err := copyRegular_internal(filepath.Join(r.attemptDir_internal(u.job.Consumer, k), SealBundle), filepath.Join(dir, attemptBundle)); err != nil {
		return fault(err.Error())
	}
	if r.Wall != nil {
		res, err := r.Wall.RunStep(ctx, j, applyArgv_internal(filepath.Join(dir, attemptBundle)), r.Timeouts.RebaseAndTest)
		if fault2, why := isInfraFault_internal(res, err); fault2 || res.ExitCode != 0 {
			return fault("the attempt's head could not be checked out for review: " + cmp.Or(why, TailBytes(res.Output, 512)))
		}
	}
	j.Head = cand.Head
	j.Prose = strings.TrimSpace(cmp.Or(u.job.Prose, u.job.Brief)) + "\n\n" + reviewFocuses[seat%len(reviewFocuses)] +
		"\nThis is a pre-submit review inside the worker: answer as a read does (yes, or fix with a concrete path:line finding)."
	if err := writeJobMD_internal(j); err != nil {
		return fault(err.Error())
	}
	h, err := r.harnessFor_internal(j.HarnessName)
	if err != nil {
		return fault(err.Error())
	}
	r.holdLanes_internal(1)
	res, runErr := r.runStep_internal(ctx, j, &rec)
	r.holdLanes_internal(-1)
	if c, ok := h.Usage(j); ok {
		end.Cost = c
	}
	if ctx.Err() != nil || runErr != nil {
		end.Verdict = reviewFault
		return end
	}
	j.ProxyStatus = cmp.Or(j.ProxyStatus, r.Proxy.ConsumeStatus(j.Consumer))
	v, out := ReadOutcomeOf(ClassifyJob(h, j, res.ExitCode, res.Elapsed, r.Timeouts.LaunchGrace, res.Output))
	switch v {
	case ReadOK:
		end.Verdict = reviewClear
	case ReadFix:
		if strings.TrimSpace(out.Finding) == "" { // a fix needs a concrete finding
			end.Verdict = reviewFault
		} else {
			end.Verdict, end.Finding = reviewFinding, TailBytes([]byte(out.Finding), MaxReasonBytes)
		}
	default:
		end.Verdict = reviewFault
	}
	r.logStep_internal(j.Row, j.Consumer, "review", end.Verdict, res.Elapsed)
	return end
}

// Drop: see attemptHooks.
func (u *ultraHooks_internal) Drop(k int) {
	u.mu.Lock()
	dirs := u.reviewerDirs[k]
	u.mu.Unlock()
	for _, d := range append(dirs, u.r.attemptDir_internal(u.job.Consumer, k)) {
		u.dropDir_internal(d)
	}
}

// dropDir_internal ends every process of an attempt's or reviewer's
// directory and removes it.
func (u *ultraHooks_internal) dropDir_internal(dir string) {
	r := u.r
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return
	}
	r.endJobTree_internal(dir, JobRecord{Row: u.job.Row, Consumer: filepath.Base(dir)}, "ultracode")
	r.report("removing "+dir, r.removeDir_internal(dir))
}

// copyRegular_internal copies src, a regular file opened with no symbolic
// link followed (a wall-written file), to dst, a new file.
func copyRegular_internal(src, dst string) error {
	f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("the attempt's bundle: %w", err)
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("the attempt's bundle %s is not a regular file (%v)", src, err)
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return errors.Join(err, out.Close())
}

// ultraDeadline_internal is the card's deadline for the group: what is
// left of rec's, less the push bound kept for the handoff and the report
// (doneWhenBound_internal); nil with no timer or no deadline.
func (r *Runner) ultraDeadline_internal(rec JobRecord) <-chan time.Time {
	if r.After == nil || rec.DeadlineAt <= 0 {
		return nil
	}
	return r.After(max(time.Unix(rec.DeadlineAt, 0).Sub(r.Now())-r.Timeouts.Push, 0))
}

// runUltra_internal is runAndHarvest_internal for a work job in ultracode
// mode; used false when the plan is one attempt and no reviewer (the job
// runs as before).
func (r *Runner) runUltra_internal(p *prepared_internal) (used, done bool, err error) {
	ctx := p.ctx
	wantA, wantR, autoA, autoR := r.Ultra.widthFor_internal(p.job.Tier)
	l, ok, held := r.lanes_internal(ctx)
	n := planAttempts_internal(wantA, autoA, l, ok, held)
	if n <= 1 && wantR == 0 {
		return false, false, nil
	}
	root := r.attemptsRoot_internal(p.job.Consumer)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return true, true, err
	}
	if err := os.WriteFile(filepath.Join(root, attemptRowFile), []byte(p.job.Row+"\n"), 0o600); err != nil {
		return true, true, err
	}
	defer func() { r.report("removing "+root, r.removeDir_internal(root)) }()
	p.rec.State = JobRunning
	r.report("job record "+filepath.Base(p.job.JobDir), WriteJobRecord(p.job.JobDir, p.rec))
	u := &ultraHooks_internal{r: r, ctx: ctx, job: p.job, rec: p.rec, wantR: wantR, autoR: autoR,
		reviewerDirs: map[int][]string{}, attemptJobs: map[int]Job{}}
	start := r.Now()
	g := runAttemptGroup_internal(ctx, n, groupOptions{Deadline: r.ultraDeadline_internal(p.rec)}, u)
	r.logStep_internal(p.job.Row, p.job.Consumer, "ultracode", fmt.Sprintf("attempts=%d reviews=%d rounds=%d fixes=%d winner=%d stopped=%v deadline=%v noslot=%v",
		n, wantR, g.Rounds, g.Fixes, g.Winner+1, g.Stopped, g.Deadline, g.NoSlot), r.Now().Sub(start))
	if g.Winner >= 0 {
		defer u.Drop(g.Winner)
	}
	r.mu.Lock()
	withdrawn := r.withdrawn[p.c.ID]
	r.mu.Unlock()
	switch {
	case withdrawn:
		r.withdrawRunningJob_internal(p.rec)
		r.retireJob_internal(p.job.JobDir, p.rec, "consumer withdrawn while its attempts ran")
		return true, true, nil
	case ctx.Err() != nil || g.Stopped:
		return true, true, r.stopped_internal(p)
	case g.NoSlot:
		p.rec.State = JobStaged
		r.report("job record "+filepath.Base(p.job.JobDir), WriteJobRecord(p.job.JobDir, p.rec))
		return true, true, ErrNoSlot
	}
	p.rec.Cost = g.Cost
	if g.Winner < 0 {
		p.rec.Outcome, p.rec.State = g.Out, JobHarvested
		return true, false, WriteJobRecord(p.job.JobDir, p.rec)
	}
	p.rec.Outcome, p.rec.State = r.handOff_internal(ctx, p, g.Winner), JobHarvested
	return true, false, WriteJobRecord(p.job.JobDir, p.rec)
}

// handOff_internal puts the winner's head in the job's own tree (its
// bundle applied in the wall) and harvests it as the job's
// (harvestWorkHead_internal: seal, collect, push).
func (r *Runner) handOff_internal(ctx context.Context, p *prepared_internal, k int) Outcome {
	bundle := filepath.Join(p.job.JobDir, attemptBundle)
	if err := copyRegular_internal(filepath.Join(r.attemptDir_internal(p.job.Consumer, k), SealBundle), bundle); err != nil {
		return Outcome{Result: "fault", Reason: "ultracode handoff fault: " + err.Error()}
	}
	if r.Wall != nil {
		res, err := r.Wall.RunStep(ctx, p.job, applyArgv_internal(bundle), r.Timeouts.RebaseAndTest)
		if fault, why := isInfraFault_internal(res, err); fault || res.ExitCode != 0 {
			return Outcome{Result: "fault", Reason: "ultracode handoff fault: the winner's head could not be checked out in the job's tree: " + cmp.Or(why, TailBytes(res.Output, 512))}
		}
	}
	return r.harvestWorkHead_internal(ctx, p.job, &p.rec, Outcome{Result: "ok"})
}

// sweepAttempts_internal ends and removes, at a start, every attempt and
// reviewer directory a dead worker of row left (tla/AttemptGroup.tla
// Restart): the group is never resumed, and the start gives its card back.
// A consumer's directory names its row; one naming another row is left.
func (r *Runner) sweepAttempts_internal(row string) {
	base := filepath.Join(r.RootDir, AttemptsDir)
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		root := filepath.Join(base, e.Name())
		data, err := os.ReadFile(filepath.Join(root, attemptRowFile))
		if subs, rerr := os.ReadDir(root); e.IsDir() && errors.Is(err, os.ErrNotExist) && rerr == nil && len(subs) == 0 {
			// a start that died between making the root and naming its
			// row: nothing of any row is in it
			r.report("removing "+root, os.Remove(root))
			continue
		}
		if !e.IsDir() || err != nil || strings.TrimSpace(string(data)) != row {
			continue
		}
		subs, _ := os.ReadDir(root)
		for _, s := range subs {
			if s.IsDir() {
				d := filepath.Join(root, s.Name())
				r.endJobTree_internal(d, JobRecord{Row: row, Consumer: e.Name() + "/" + s.Name()}, "start")
			}
		}
		r.report("removing "+root, r.removeDir_internal(root))
		r.logStep_internal(row, e.Name(), "ultracode", "swept at start: the attempts a dead worker left", 0)
	}
}
