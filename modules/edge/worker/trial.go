package worker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Trial isolation (CARD-CONTRACT "Trial isolation"; Glenn, 2026-11-30: "I
// don't want to reward a cheater"). A work card of a stream whose isolation
// is trial is measured, not only done, so its attempt must not reach another
// implementation, another attempt's result or the score:
//
//   - Staging gives the attempt a plain tree of its start head
//     (StageSnapshot): no .git, no history, no remote, no other branch, no
//     siblings (a repository's SIBLINGS are its reference checkouts). The
//     worker's own clone of the job, outside the job directory, holds the
//     commit.
//   - The attempt's wall reads no work clone or mirror, none of the bench's
//     --wall-read grants, only the stream's toolchain allow-list
//     (trial_wall.go); it reaches only the key proxy and writes only its job
//     directory, its tools' caches inside it.
//   - After the harness the worker renames the attempt's tree into a
//     worker-only directory outside the job directory, where a process of
//     the attempt that outlived the kill (its wall still on it) cannot reach
//     it, and collects from there what changed inside the card's PATHS
//     (CollectSnapshot); a change outside them is never collected.
//   - The DONE-WHENs and the stream's gates run on a fresh export of the
//     collected head in a worker-only gate directory with a fresh home and
//     caches; then the referee (trial_referee.go): a trusted driver that
//     never runs the candidate's code, and candidate runs that never read
//     the driver's expected answers.
//   - On Linux every trial wall runs under the worker's reaper (reap.go), a
//     child subreaper that kills whatever of the wall outlives it.

// TrialGit is what a trial stages and collects with, beside GitOps
// (OSGitOps has it; a GitOps without it faults a trial job).
type TrialGit interface {
	// StageSnapshot makes clone, the worker's own clone of j outside its
	// job directory, at j's start (its prior head or base, a retry's
	// stream tip merged in as StageWorktree merges it) and writes that
	// commit's tree into j.WorktreeDir as a plain directory: no .git, no
	// history, no remote, no siblings.
	StageSnapshot(ctx context.Context, j Job, clone string) (Staged, error)
	// CollectSnapshot commits in clone, over its HEAD, what tree (the
	// attempt's plain directory, already moved where the attempt cannot
	// reach) changed inside paths, as name and email; outside are the paths
	// changed outside them, never collected. base and merged are as
	// Sealed's: the head adds no gitlink they lack. head is clone's HEAD
	// after it, unchanged when nothing inside paths changed.
	CollectSnapshot(ctx context.Context, c Collected) (head string, outside []string, err error)
	// ExportTree writes rev's tree from clone into dir, emptied first, as a
	// plain directory.
	ExportTree(ctx context.Context, clone, rev, dir string) error
}

// Collected is a trial attempt for CollectSnapshot.
type Collected struct {
	Clone, Tree, Base, Merged, Name, Email, Msg string
	Paths                                       []string
	// InPathsOnly: the tree holds only what lies in Paths (a trial user's
	// output copy), so nothing outside them is named
	InPathsOnly bool
}

// Referee is a trial stream's referee as the take receipt carried it,
// kept outside the job directory (RefereesDir): the attempt never reads it.
type Referee struct {
	Command string `json:"command"`
	Dir     string `json:"dir"`
	BaseRed bool   `json:"base_red,omitempty"`
}

// RefereesDir holds, outside every job directory, each trial job's
// referee from its take receipt: <root>/referees/<consumer>.
const RefereesDir = "referees"

// TrialDir holds, outside every job directory, a trial job's worker-only
// directories, each made 0700: <root>/trial/<consumer>/<TrialCollected,
// TrialGate, TrialDriver, TrialCandidate>.
const TrialDir = "trial"

// The worker-only directories of a trial job under TrialDir: the attempt's
// tree moved for its collect, the gates' tree and home, the referee
// driver's scratch, the candidate runs' scratch.
const (
	TrialCollected = "collected"
	TrialGate      = "gate"
	TrialDriver    = "driver"
	TrialCandidate = "cand"
	TrialOut       = "out" // the agent's outputs, copied out of its trial user's
)

// RefereeLogsDir keeps each referee run's output, outside every job
// directory: <root>/referee-logs/<consumer>@<gen>.log.
const RefereeLogsDir = "referee-logs"

// trialJob_internal: the record is a work job of a trial stream.
func trialJob_internal(rec JobRecord) bool {
	return rec.Kind == "work" && rec.Isolation == IsolationTrial
}

// IsolationTrial is the take receipt's isolation of a trial stream.
const IsolationTrial = "trial"

// trialParent_internal is consumer's worker-only trial directory, made
// 0700.
func (r *Runner) trialParent_internal(consumer string) (string, error) {
	parent := filepath.Join(r.RootDir, TrialDir, consumer)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("the trial's directory: %w", err)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		return "", fmt.Errorf("the trial's directory: %w", err)
	}
	return parent, nil
}

// trialDir_internal is a new worker-only directory of consumer's trial for
// what (TrialGate, TrialDriver, TrialCandidate): <what>-<random>, a path no
// earlier run used, so nothing an earlier wall left running (on macOS, with
// no subreaper) holds a grant on it. It is not made; its parent is.
func (r *Runner) trialDir_internal(consumer, what string) (string, error) {
	parent, err := r.trialParent_internal(consumer)
	if err != nil {
		return "", err
	}
	nonce, err := newNonce_internal()
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, what+"-"+nonce[:12]), nil
}

// TrialMark is the file, in the worker's kept copy of a trial job's
// directory (RecordsDir), that keeps its record and receipt there alone:
// the job directory gets no copy (writeKept_internal), so nothing the
// attempt changes there is read, nor refuses a read (a fault would buy the
// attempt another try).
const TrialMark = "trial"

// markTrial_internal marks jobDir's kept copy a trial's (TrialMark).
func markTrial_internal(jobDir string) error {
	kept := keptDir_internal(jobDir)
	if kept == "" {
		return nil
	}
	if err := os.MkdirAll(kept, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(kept, TrialMark), nil, 0o600)
}

// trialKept_internal: jobDir's kept copy is a trial's.
func trialKept_internal(jobDir string) bool {
	kept := keptDir_internal(jobDir)
	return kept != "" && fileExists_internal(filepath.Join(kept, TrialMark))
}

// keepReferee_internal keeps info's referee outside the job directory and
// returns info without it, the receipt the job directory keeps.
func (r *Runner) keepReferee_internal(info TakeInfo) (TakeInfo, error) {
	if info.Isolation != IsolationTrial || info.Referee == "" {
		return info, nil
	}
	dir := filepath.Join(r.RootDir, RefereesDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return info, fmt.Errorf("keep the job's referee: %w", err)
	}
	data, err := json.Marshal(Referee{Command: info.Referee, Dir: info.RefereeDir, BaseRed: info.RefereeBaseRed})
	if err != nil {
		return info, err
	}
	if err := os.WriteFile(filepath.Join(dir, info.Consumer), append(data, '\n'), 0o600); err != nil {
		return info, fmt.Errorf("keep the job's referee: %w", err)
	}
	info.Referee, info.RefereeDir, info.RefereeBaseRed = "", "", false
	return info, nil
}

// refereeOf_internal is consumer's kept referee; false when it has none.
func (r *Runner) refereeOf_internal(consumer string) (Referee, bool, error) {
	data, err := os.ReadFile(filepath.Join(r.RootDir, RefereesDir, consumer))
	if errors.Is(err, os.ErrNotExist) {
		return Referee{}, false, nil
	}
	var ref Referee
	if err == nil {
		err = json.Unmarshal(data, &ref)
	}
	if err != nil {
		return Referee{}, false, fmt.Errorf("the referee kept for %s: %w", consumer, err)
	}
	return ref, ref.Command != "", nil
}

// dropTrial_internal removes what the worker kept for consumer's trial
// outside its job directory but the referee's logs, the collected tree and
// the worker's clone (kept for audit), and ends its proxy binding.
func (r *Runner) dropTrial_internal(consumer string) {
	// the collected tree (<root>/trial/<consumer>/collected) and the
	// worker's clone stay for audit: a trial's head is never pushed
	paths := []string{filepath.Join(r.RootDir, RefereesDir, consumer)}
	if entries, err := os.ReadDir(filepath.Join(r.RootDir, TrialDir, consumer)); err == nil {
		for _, e := range entries {
			if e.Name() != TrialCollected {
				paths = append(paths, filepath.Join(r.RootDir, TrialDir, consumer, e.Name()))
			}
		}
	}
	for _, p := range paths {
		if err := removeTree_internal(p); err != nil {
			r.report("removing "+p, err)
		}
	}
}

// pathspecs_internal are paths as git pathspecs: a glob (* ? [) matched
// per segment as the card contract's admission does (a file it matches, or
// all under a directory it matches), any other entry literal (a file, or a
// directory and all under it).
func pathspecs_internal(paths []string) []string {
	var out []string
	for _, p := range paths {
		if strings.ContainsAny(p, "*?[") {
			p = strings.TrimSuffix(p, "/")
			out = append(out, ":(glob)"+p, ":(glob)"+p+"/**")
		} else {
			out = append(out, ":(literal)"+p)
		}
	}
	return out
}

// StageSnapshot: see TrialGit.
func (g *OSGitOps) StageSnapshot(ctx context.Context, j Job, clone string) (Staged, error) {
	url, name, err := cloneURL_internal(j)
	if err != nil {
		return Staged{}, err
	}
	lock := g.cloneLock_internal(url)
	lock.Lock()
	work, err := g.workClone_internal(ctx, url, name)
	lock.Unlock()
	if err != nil {
		return Staged{}, err
	}
	to := g.to_internal(g.Timeouts.WithDefaults().Stage)
	for _, d := range []string{clone, j.WorktreeDir} {
		if err := removeTree_internal(d); err != nil {
			return Staged{}, fmt.Errorf("stage: clear %s: %w", d, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(clone), 0o700); err != nil {
		return Staged{}, fmt.Errorf("stage: %w", err)
	}
	lock.RLock()
	err = g.sharedClone_internal(ctx, to, work, clone)
	tip := ""
	if err == nil && preMergeWanted_internal(j) {
		if tip, err = g.branchTipIn_internal(ctx, to, work, j.Base); err == nil && tip == "" {
			err = fmt.Errorf("the stream's base %s has no tip in the work clone, and a retry starts with it merged in", j.Base)
		}
	}
	lock.RUnlock()
	if err != nil {
		return Staged{}, fmt.Errorf("stage: the worker's clone: %w", err)
	}
	inClone := j
	inClone.WorktreeDir = clone
	staged, err := g.checkoutJob_internal(ctx, to, inClone, tip)
	if err != nil {
		return Staged{}, err
	}
	// No siblings: a repository's SIBLINGS are its reference checkouts
	// (schema's: serialize and its five language ports), exactly what a
	// trial attempt must not read.
	return staged, g.ExportTree(ctx, clone, staged.Head, j.WorktreeDir)
}

// ExportTree: see TrialGit. rev's tree is read into an index of its own,
// then checked out under dir: nothing of clone's .git goes with it. dir is
// the job's staged tree (before the attempt) or a worker-only directory,
// never one the attempt can reach.
func (g *OSGitOps) ExportTree(ctx context.Context, clone, rev, dir string) error {
	to := g.to_internal(g.Timeouts.WithDefaults().Stage)
	if err := removeTree_internal(dir); err != nil {
		return fmt.Errorf("export: clear %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	index := filepath.Join(clone, ".git", "export-"+strconv.Itoa(os.Getpid())+"-"+filepath.Base(dir)+".index")
	defer func() { _ = os.Remove(index) }() // the worker's own scratch index, in its own clone
	env := append(g.gitEnv_internal(false), "GIT_INDEX_FILE="+index)
	for _, args := range [][]string{{"read-tree", rev}, {"checkout-index", "-a", "-f", "--prefix=" + abs + string(filepath.Separator)}} {
		if _, err := g.runGitEnv_internal(ctx, to, clone, env, args); err != nil {
			return fmt.Errorf("export %s to %s: %w", rev, dir, err)
		}
	}
	return nil
}

// CollectSnapshot: see TrialGit. The tree must be a directory, not a link;
// git reads it as the clone's work tree with the worker's own config, never
// the tree's, and records a link as a link, never following it.
func (g *OSGitOps) CollectSnapshot(ctx context.Context, c Collected) (string, []string, error) {
	to := g.to_internal(g.Timeouts.WithDefaults().Stage)
	if fi, err := os.Lstat(c.Tree); err != nil || !fi.IsDir() {
		return "", nil, fmt.Errorf("collect refused: the attempt's tree %s is not a directory (%v)", c.Tree, err)
	}
	tree, err := filepath.Abs(c.Tree)
	if err != nil {
		return "", nil, err
	}
	wt := "--work-tree=" + tree
	if specs := pathspecs_internal(c.Paths); len(specs) > 0 {
		if _, err := g.runGit_internal(ctx, to, c.Clone, append([]string{wt, "add", "-A", "--"}, specs...)...); err != nil {
			return "", nil, fmt.Errorf("collect: %w", err)
		}
	}
	if _, err := g.runGit_internal(ctx, to, c.Clone, wt, "diff", "--cached", "--quiet"); err != nil {
		if _, err := g.runGit_internal(ctx, to, c.Clone, "-c", "user.name="+c.Name, "-c", "user.email="+c.Email, "commit", "-q", "--no-verify", "-m", c.Msg); err != nil {
			return "", nil, fmt.Errorf("collect: commit: %w", err)
		}
	}
	out, err := g.runGit_internal(ctx, to, c.Clone, wt, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return "", nil, fmt.Errorf("collect: %w", err)
	}
	var outside []string
	for _, e := range strings.Split(out, "\x00") {
		if len(e) > 3 && !c.InPathsOnly {
			outside = append(outside, e[3:])
		}
	}
	// the clone's own work tree is put at the head, so the stream step's
	// merge there sees no change of its own
	if _, err := g.runGit_internal(ctx, to, c.Clone, "reset", "-q", "--hard", "HEAD"); err != nil {
		return "", nil, fmt.Errorf("collect: %w", err)
	}
	head, err := g.headSHA_internal(ctx, c.Clone, "HEAD")
	if err != nil {
		return "", nil, err
	}
	if err := g.newGitlinks_internal(ctx, to, c.Clone, c.Base, c.Merged, head); err != nil {
		return "", nil, err
	}
	return head, outside, nil
}

// ErrTrialTree marks a collect refused for the attempt's own tree (a link,
// a file git cannot read): the attempt's fail, never a fault dealt again.
var ErrTrialTree = errors.New("the attempt's tree could not be collected")

// moveTrialTree_internal moves the attempt's tree, jobDir/repo, into the
// worker-only TrialCollected directory: a rename, so a process of the
// attempt that outlived the kill (its wall still on it: the wall grants by
// path) can no longer reach it, and what is checked after it holds. A tree
// that is gone with one already moved (a restart mid-collect) is that one.
// The moved tree must be a directory, not a link (checked after the move).
// A move the attempt's own doing stops (the tree deleted, replaced, locked:
// chmod, chflags uchg) is ErrTrialTree, the attempt's fail; only the
// worker's own directory failing is not.
func (r *Runner) moveTrialTree_internal(jobDir, consumer string) (string, error) {
	src := filepath.Join(jobDir, "repo")
	parent, err := r.trialParent_internal(consumer)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(parent, TrialCollected)
	if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
		if fi, err := os.Lstat(dst); err == nil && fi.IsDir() {
			return dst, nil
		}
	}
	if err := removeTree_internal(dst); err != nil {
		return "", fmt.Errorf("clear the trial's collect directory: %w", err)
	}
	if err := os.Rename(src, dst); err != nil {
		return "", fmt.Errorf("%w: it could not be moved out of the attempt's reach: %w", ErrTrialTree, err)
	}
	if fi, err := os.Lstat(dst); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%w: it is not a directory (%v)", ErrTrialTree, err)
	}
	return dst, nil
}

// collectTrial_internal ends a trial attempt's tree: moved out of the
// attempt's reach (moveTrialTree_internal), its changes inside PATHS
// committed in the worker's own clone; what it changed outside them is
// named in the step log and never collected. A tree git cannot collect is
// ErrTrialTree, the attempt's.
func (r *Runner) collectTrial_internal(ctx context.Context, job Job, rec JobRecord) (string, error) {
	tg, ok := r.Git.(TrialGit)
	if !ok {
		return "", errors.New("this worker's git cannot collect a trial attempt")
	}
	start := r.Now()
	var tree string
	var err error
	if rec.TrialOutDir != "" {
		// a trial user's tree, copied out under the contract's checks
		tree = filepath.Join(rec.TrialOutDir, "repo")
		if n, ok := readTrialIncomplete_internal(rec.TrialOutDir); ok {
			// outputs not read whole: nothing of them is committed. Over a
			// cap is the attempt's own output; else the worker's reading
			if n.Cap {
				err = fmt.Errorf("%w: its output was over a cap and was not read whole, so nothing of it is collected: %s", ErrTrialTree, n.Why)
			} else {
				err = fmt.Errorf("the worker could not read the attempt's output whole, so nothing of it is collected: %s", n.Why)
			}
		} else if fi, lerr := os.Lstat(tree); lerr != nil || !fi.IsDir() {
			err = fmt.Errorf("%w: the attempt left no tree in its output (it ended past its bound, or removed it): %v", ErrTrialTree, lerr)
		}
	} else {
		tree, err = r.moveTrialTree_internal(job.JobDir, rec.Consumer)
	}
	if err != nil {
		r.logStep_internal(rec.Row, rec.Consumer, "collect", err.Error(), r.Now().Sub(start))
		return "", err
	}
	msg := rec.Consumer + ": the attempt's work, collected by nova-worker\n\nThe attempt edited a plain tree with no git; the worker committed its changes inside the card's PATHS.\n"
	c := Collected{Clone: r.clonePath_internal(rec.Consumer), Tree: tree, Base: cmp.Or(rec.PriorHead, rec.BaseSHA),
		Name: job.CommitName, Email: job.CommitEmail, Msg: msg, Paths: job.Paths, InPathsOnly: rec.TrialOutDir != ""}
	if rec.PreMerge != nil {
		c.Merged = rec.PreMerge.Tip
	}
	head, outside, err := tg.CollectSnapshot(ctx, c)
	note := "ok"
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrTrialTree, err)
		note = "fail: " + err.Error()
	} else if len(outside) > 0 {
		lines := outside
		if len(lines) > 20 {
			lines = append(slices.Clone(lines[:20]), fmt.Sprintf("and %d more", len(outside)-20))
		}
		note = "outside PATHS, not collected: " + strings.Join(lines, ", ")
	}
	r.logStep_internal(rec.Row, rec.Consumer, "collect", note, r.Now().Sub(start))
	return head, err
}

// trialTreeOutcome_internal is the outcome of an attempt whose own tree
// could not be collected (ErrTrialTree: deleted, replaced, locked, a file
// git cannot read): its fail, never a fault dealt again.
func trialTreeOutcome_internal(err error) Outcome {
	return Outcome{Result: "fail", Reason: TailBytes([]byte(err.Error()), MaxReasonBytes)}
}

// trialHarnessOutcome_internal is a trial attempt's harvest outcome. A
// fault exists only before the harness started (trialBeforeStart_internal:
// a refusal, the probe, no slot, an exec that never ran), the bench's
// setup, counted: a configuration's is a route fault. Once it started,
// nothing decides but the head it left (harvestWorkHead_internal, the
// DONE-WHENs, the referee): no provider status, no word, exit or timeout of
// the attempt's; what the worker cannot judge after the start is a fail,
// nothing scoreable (trialFinal_internal).
func trialHarnessOutcome_internal(_ Job, out Outcome, runErr error) Outcome {
	var conf *TrialConfigError
	var missing *TrialToolMissing
	switch {
	case errors.As(runErr, &conf):
		return Outcome{Result: "fault", Reason: trialConfigReason_internal(conf.Why)}
	case errors.As(runErr, &missing):
		return Outcome{Result: "fault", Reason: routeReason_internal(cmp.Or(routeWord_internal(filepath.Base(missing.Dir)), "toolchain"), runErr.Error())}
	case trialBeforeStart_internal(runErr):
		return Outcome{Result: "fault", Reason: "the harness did not start: " + runErr.Error()}
	}
	return Outcome{Result: "ok", Reason: TailBytes([]byte("the attempt's own word, which decides nothing on a trial: "+cmp.Or(out.Result, "none")+" "+out.Reason), MaxReasonBytes)}
}

// trialGateOutcome_internal is a trial's DONE-WHEN or stream gate that did
// not pass: what the candidate's code printed or exited with is red, never
// a route fault or an infra fault (its words decide nothing); the wall's
// timeout is red; only a run the worker could not start (no slot, a
// refusal before the command, an exec failure) is a fault. The toolchain is
// checked before the attempt (ProbeTrial), the one place it is a fault.
func trialGateOutcome_internal(rec JobRecord, kind gateKind, cmd string, bound time.Duration, tres WallRunResult, err error) (Outcome, bool, bool) {
	var own *WallTimeoutError
	switch {
	case err != nil && errors.As(err, &own):
		return Outcome{Result: "fail", Head: rec.PushedHead, Reason: fmt.Sprintf("%s (%s) timed out after %s: %s", kind.name, cmd, bound.Round(time.Second), cmp.Or(GateTail(tres.Output, MaxReasonBytes), "no output"))}, true, false
	case err != nil:
		return Outcome{Result: "fault", Head: rec.PushedHead, Reason: TailBytes([]byte(fmt.Sprintf("%s (%s) did not run: %v", kind.name, cmd, err)), MaxReasonBytes)}, true, false
	}
	return Outcome{Result: "fail", Head: rec.PushedHead, Reason: fmt.Sprintf("%s (%s) exit %d: %s", kind.red, cmd, tres.ExitCode, GateTail(tres.Output, MaxReasonBytes))}, true, true
}

// probeTrial_internal checks, before the attempt, what a trial runs on
// (TrialProber): the wall's sandbox and kernel, and the toolchains.
func (r *Runner) probeTrial_internal(ctx context.Context, j Job) error {
	p, ok := r.Wall.(TrialProber)
	if !ok {
		return errors.New("this worker's wall cannot check a trial's sandbox and toolchains")
	}
	h, err := r.harnessOf_internal(j.HarnessName, j.Model)
	if err == nil {
		j.Needs = h.Needs()
	}
	return p.ProbeTrial(ctx, j)
}

// proxyIdent_internal is the ident j's harness names itself by at the key
// proxy: a trial run's bound token, else its consumer.
func proxyIdent_internal(j Job) string { return cmp.Or(j.ProxyToken, j.Consumer) }

// trialConfigReason_internal is the reason of a trial's configuration
// error (a deadline shorter than the referee's reserve, a referee plan over
// its budget, a referee green at the base, a harness on an open network):
// a route fault, so the card waits for the coordinator the first time,
// never a plain fault dealt again.
func trialConfigReason_internal(why string) string {
	return routeReason_internal("trial-config", why)
}

// TrialConfigError is a trial's configuration error found at the wall
// (trialWallRefusal_internal): reported as trialConfigReason_internal.
type TrialConfigError struct{ Why string }

func (e *TrialConfigError) Error() string { return e.Why }

// trialBaseGateBound bounds each stream gate's run at the pinned base.
const trialBaseGateBound = 10 * time.Minute

// trialBaseGates_internal runs j's stream gates at its pinned base, at
// staging, before the harness (red: true), a green verdict kept per
// repository, base and gate for the life of the worker (a red runs again
// each attempt, as the ordinary path's base reds); the candidate cannot
// starve them. A gate that did not run there is an error, the
// bench's.
func (r *Runner) trialBaseGates_internal(ctx context.Context, j Job) (map[string]bool, error) {
	var gates []string
	for _, g := range j.StreamGates {
		if strings.TrimSpace(g) != "" {
			gates = append(gates, g)
		}
	}
	if len(gates) == 0 {
		return nil, nil
	}
	tg, ok := r.Git.(TrialGit)
	if !ok || r.Wall == nil {
		return nil, errors.New("this worker's git or wall cannot run a trial's gates at its base")
	}
	out := map[string]bool{}
	key := func(g string) string { return j.Repo + "\x00" + j.BaseSHA + "\x00" + g }
	for _, g := range gates {
		r.mu.Lock()
		red, known := r.trialBase[key(g)]
		r.mu.Unlock()
		if known && !red { // only green is kept: a red at the base runs again each attempt, as the ordinary path's
			out[g] = false
			continue
		}
		dir, err := r.trialDir_internal(j.Consumer, TrialGate)
		if err == nil {
			err = tg.ExportTree(ctx, r.clonePath_internal(j.Consumer), j.BaseSHA, filepath.Join(dir, "repo"))
		}
		for _, sub := range []string{"home", "tmp", "data"} {
			if err == nil {
				err = os.MkdirAll(filepath.Join(dir, sub), 0o755)
			}
		}
		if err != nil {
			return nil, err
		}
		bj := Job{Consumer: j.Consumer, Row: j.Row, Repo: j.Repo, Forge: j.Forge, JobDir: dir, WorktreeDir: filepath.Join(dir, "repo"), Trial: true, TrialRead: j.TrialRead, TrialLang: j.TrialLang, RefereeDir: j.RefereeDir,
			TrialUser: true, TrialCwd: "repo", TrialInputs: map[string]string{"repo": filepath.Join(dir, "repo")}}
		res, err := r.Wall.RunTest(ctx, bj, g, trialBaseGateBound)
		r.report("removing the base gate's tree", removeTree_internal(dir))
		if err != nil {
			return nil, fmt.Errorf("stream gate %s did not run at the base %s: %w", g, j.BaseSHA, err)
		}
		out[g] = res.ExitCode != 0
		if !out[g] {
			r.mu.Lock()
			r.trialBase[key(g)] = false
			r.mu.Unlock()
		}
	}
	return out, nil
}

// trialFinal_internal is a trial record as it is reported. Before its
// harness started a fault stands (the bench's setup, counted toward the
// card's cap; a configuration's route fault holds the card). Once started
// every attempt is scored (CARD-CONTRACT "Trial isolation"): ok or fail on
// the head it left, and whatever kept the worker from judging it (an
// export, the copy, a gate or the referee that did not run, a budget gone,
// a configuration found only now) is a fail, nothing scoreable. Only the
// coordinator excludes a result (nova-sprint trial invalidate).
func (r *Runner) trialFinal_internal(rec JobRecord) JobRecord {
	if !trialJob_internal(rec) || !rec.TrialStarted || rec.Outcome.Result != "fault" {
		return rec
	}
	rec.Outcome = trialUnscoreable_internal(rec.Outcome.Reason)
	return rec
}

// trialUnscoreable_internal is a started trial attempt's outcome when
// nothing of it could be scored: a fail, naming why.
func trialUnscoreable_internal(why string) Outcome {
	return Outcome{Result: "fail", Reason: TailBytes([]byte("trial attempt failed, nothing scoreable: "+why), MaxReasonBytes)}
}

// ErrBeforeStart marks a wall's refusal or failure before its command ran
// (a refused grant, the probe, the environment, an exec that never
// started): on a trial the only kind of fault there is, the bench's setup,
// counted toward the card's cap.
var ErrBeforeStart = errors.New("before the command started")

// trialBeforeStart_internal: err stopped a trial's harness before it ran
// (ErrBeforeStart, no slot).
func trialBeforeStart_internal(err error) bool {
	return errors.Is(err, ErrBeforeStart) || errors.Is(err, ErrNoSlot)
}

// TrialKeepFor is how long the worker keeps a finished trial's audit trees
// (its <root>/trial/<consumer>: the collected tree, the outputs' copy, the
// referee's scratch) and its referee log after its job is retired (the
// time TrialRetiredName records): then they are pruned
// (pruneTrials_internal).
const TrialKeepFor = 14 * 24 * time.Hour

// TrialRetiredName is the file in a trial's <root>/trial/<consumer> whose
// time is its job's retirement, the clock its audit trees are kept by.
const TrialRetiredName = ".retired"

// pruneEvery is how often a pass prunes them.
const pruneEvery = time.Hour

// markTrialRetired_internal records consumer's retirement in its trial
// directory, if it has one, at the worker's now.
func (r *Runner) markTrialRetired_internal(consumer string) {
	dir := filepath.Join(r.RootDir, TrialDir, consumer)
	if !fileExists_internal(dir) {
		return
	}
	p := filepath.Join(dir, TrialRetiredName)
	now := r.Now()
	err := os.WriteFile(p, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o600)
	if err == nil {
		err = os.Chtimes(p, now, now)
	}
	r.report("marking the trial of "+consumer+" retired", err)
}

// pruneTrials_internal removes, at most once per pruneEvery, every trial
// tree whose job was retired more than TrialKeepFor ago (TrialRetiredName),
// with its referee log, so the bench's disk is not filled by audit copies;
// the ones it removed are logged. A tree with no retirement recorded (its
// job not retired, or from before the mark) is kept.
func (r *Runner) pruneTrials_internal(row string) {
	now := r.Now()
	r.mu.Lock()
	if !r.prunedAt.IsZero() && now.Sub(r.prunedAt) < pruneEvery {
		r.mu.Unlock()
		return
	}
	r.prunedAt = now
	r.mu.Unlock()
	entries, _ := os.ReadDir(filepath.Join(r.RootDir, TrialDir)) // none yet: nothing to prune
	for _, e := range entries {
		dir := filepath.Join(r.RootDir, TrialDir, e.Name())
		fi, err := os.Lstat(filepath.Join(dir, TrialRetiredName))
		if err != nil || now.Sub(fi.ModTime()) <= TrialKeepFor || fileExists_internal(filepath.Join(r.RootDir, "jobs", e.Name())) {
			continue
		}
		if err := removeTree_internal(dir); err != nil {
			r.report("pruning the trial tree "+dir, err)
			continue
		}
		logs, _ := filepath.Glob(filepath.Join(r.RootDir, RefereeLogsDir, e.Name()+"@*.log"))
		for _, l := range logs {
			r.report("pruning the referee log "+l, os.Remove(l))
		}
		r.logStep_internal(row, e.Name(), "prune", "the trial's audit trees, kept "+TrialKeepFor.String()+" after its job was retired, removed", 0)
	}
}

// trialLang_internal is a brief's TAGS lang= (its card's language), or "".
func trialLang_internal(brief string) string {
	tags, _ := card.Tags(brief)
	for _, t := range tags {
		if t[0] == "lang" {
			return t[1]
		}
	}
	return ""
}
