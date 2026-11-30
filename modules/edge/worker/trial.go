package worker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
)

// Trial isolation (CARD-CONTRACT "Trial isolation"; Glenn, 2026-11-30: "I
// don't want to reward a cheater"). A work card of a stream whose isolation
// is trial is measured, not only done, so its attempt must not reach another
// implementation, another attempt's result or the score:
//
//   - Staging gives the attempt a plain tree of its start head (StageSnapshot):
//     no .git, no history, no remote, no other branch. The worker's own clone
//     of the job, outside the job directory, holds the commit.
//   - The attempt's wall reads no work clone or mirror (effectiveConfig_internal),
//     reaches only the key proxy (sandboxFlags_internal), writes only its job
//     directory, and never reads the referee's directory (trialWallRefusal_internal).
//   - After the harness, the worker collects outside the wall what the tree
//     changed inside the card's PATHS (CollectSnapshot); a change outside them
//     is never collected (it is reverted: every gate runs on a fresh export of
//     the collected head).
//   - The DONE-WHENs and the stream's gates run on that export, then the
//     referee: its own wall, a scratch copy of the head outside the job
//     directory, the referee's directory readable, no network at all. Green
//     needs the DONE-WHENs and the referee at exit 0; a referee red at the
//     base is never excused. Its output goes to a log outside every job
//     directory and never into the report, so no attempt reads it.

// TrialGit is what a trial stages and collects with, beside GitOps
// (OSGitOps has it; a GitOps without it faults a trial job).
type TrialGit interface {
	// StageSnapshot makes clone, the worker's own clone of j outside its
	// job directory, at j's start (its prior head or base, a retry's
	// stream tip merged in as StageWorktree merges it) and writes that
	// commit's tree into j.WorktreeDir as a plain directory: no .git, no
	// history, no remote. Siblings are staged as StageWorktree stages them.
	StageSnapshot(ctx context.Context, j Job, clone string) (Staged, error)
	// CollectSnapshot commits in clone, over its HEAD, what tree (the
	// attempt's plain directory) changed inside paths, as name and email;
	// outside are the paths changed outside them, never collected. base and
	// merged are as Sealed's: the head adds no gitlink they lack. head is
	// clone's HEAD after it, unchanged when nothing inside paths changed.
	CollectSnapshot(ctx context.Context, c Collected) (head string, outside []string, err error)
	// ExportTree writes rev's tree from clone into dir, emptied first, as a
	// plain directory.
	ExportTree(ctx context.Context, clone, rev, dir string) error
}

// Collected is a trial attempt for CollectSnapshot.
type Collected struct {
	Clone, Tree, Base, Merged, Name, Email, Msg string
	Paths                                       []string
}

// RefereeWall runs a stream's referee (OSReserveWall has it; a wall
// without it faults a trial job with a referee): cmd in j's tree, j.JobDir
// its only write, reads granted beside the wall's toolchains, env added to
// the sanitized environment, the network denied outright.
type RefereeWall interface {
	RunReferee(ctx context.Context, j Job, cmd string, reads, env []string, timeout time.Duration) (WallRunResult, error)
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

// RefereeScratchDir holds each referee run's scratch copy of the head,
// outside every job directory: <root>/referee/<consumer>.
const RefereeScratchDir = "referee"

// RefereeLogsDir keeps each referee run's output, outside every job
// directory: <root>/referee-logs/<consumer>@<gen>.log.
const RefereeLogsDir = "referee-logs"

// trialJob_internal: the record is a work job of a trial stream.
func trialJob_internal(rec JobRecord) bool {
	return rec.Kind == "work" && rec.Isolation == IsolationTrial
}

// IsolationTrial is the take receipt's isolation of a trial stream.
const IsolationTrial = "trial"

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
// outside its job directory but the referee's logs.
func (r *Runner) dropTrial_internal(consumer string) {
	for _, p := range []string{filepath.Join(r.RootDir, RefereesDir, consumer), filepath.Join(r.RootDir, RefereeScratchDir, consumer)} {
		if err := os.RemoveAll(p); err != nil {
			r.report("removing "+p, err)
		}
	}
}

// trialWallRefusal_internal is why j, a trial attempt, may not run in a
// wall of cfg: a harness that reaches its provider with its own login, or
// not through the key proxy; a write outside the job directory (a shared
// config directory holds other sessions); a read or write that reaches the
// referee's directory, or the referee's directory inside the job's. nil:
// none.
func trialWallRefusal_internal(cfg WallConfig, j Job) error {
	switch {
	case j.Needs.NetOpen:
		return fmt.Errorf("trial refused: harness %s reaches its provider with its own login and an open network; a trial attempt reaches only the key proxy: run opencode, or claude through the proxy", cmp.Or(j.HarnessName, "?"))
	case !j.Needs.Proxy || j.ProxyAddr == "":
		return errors.New("trial refused: the harness does not reach its model through the worker's key proxy, the one address a trial attempt's wall opens")
	}
	jobDir := resolvePath_internal(j.JobDir)
	for _, w := range slices.Concat(cfg.WritePaths, j.Needs.Writes) {
		if w != "" && !pathUnder_internal(resolvePath_internal(w), jobDir) {
			return fmt.Errorf("trial refused: the wall would write %s, outside the job directory (another session's state could be read there)", w)
		}
	}
	for _, ref := range RefereeDirs(j.RefereeDir) {
		if overlaps_internal(ref, j.JobDir) {
			return fmt.Errorf("trial refused: the referee's directory %s overlaps the job directory", ref)
		}
		for _, p := range slices.Concat(cfg.ReadPaths, cfg.WritePaths, j.Needs.Writes) {
			if p != "" && overlaps_internal(p, ref) {
				return fmt.Errorf("trial refused: the wall's grant %s reaches the referee's directory %s: move the referee out of every --wall-read", p, ref)
			}
		}
	}
	return nil
}

// trialReads_internal are the directories j's walls read for its
// toolchains, from the stream's allow-list (j.TrialRead, entries absolute or
// ~/), each resolved through its links; an entry absent on this bench is
// left out. Refused: an entry that is an SDK root or holds one (the root
// holds serialize-* and other trees that are not toolchains) or holds the
// home; one that is, holds or lies in a serialize* tree of an SDK root, a
// referee's directory, the work clones or the mirror; and one holding a
// link that leads into any of those (a link elsewhere outside the list is
// left unreadable by the wall).
func trialReads_internal(cfg WallConfig, j Job) ([]string, error) {
	if j.TrialRead == "" {
		return nil, nil
	}
	var roots, closed []string
	for _, root := range cfg.SDKRoots {
		r := resolvePath_internal(root)
		roots = append(roots, filepath.Clean(root), r)
		entries, _ := os.ReadDir(r) // an SDK root that cannot be read holds nothing to close
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "serialize") {
				closed = append(closed, filepath.Join(r, e.Name()))
			}
		}
	}
	closed = append(closed, RefereeDirs(j.RefereeDir)...)
	for _, d := range []string{cfg.WorkRoot, cfg.MirrorRoot} {
		if d != "" {
			closed = append(closed, d)
		}
	}
	home, _ := os.UserHomeDir()
	var out []string
	for _, d := range RefereeDirs(j.TrialRead) {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			continue
		}
		r := resolvePath_internal(d)
		for _, root := range roots {
			if pathUnder_internal(resolvePath_internal(root), r) || pathUnder_internal(root, d) {
				return nil, fmt.Errorf("trial refused: --trial-read %s is the SDK root %s or holds it, and the root holds trees that are no toolchain (serialize-*): name each toolchain's own directory", d, root)
			}
		}
		if home != "" && (pathUnder_internal(resolvePath_internal(home), r) || pathUnder_internal(home, d)) {
			return nil, fmt.Errorf("trial refused: --trial-read %s holds the home: name each toolchain's own directory", d)
		}
		for _, c := range closed {
			if overlaps_internal(d, c) || overlaps_internal(r, c) {
				return nil, fmt.Errorf("trial refused: --trial-read %s reaches %s, which a trial attempt never reads", d, c)
			}
		}
		entries, err := os.ReadDir(r)
		if err != nil {
			return nil, fmt.Errorf("trial refused: --trial-read %s cannot be read: %w", d, err)
		}
		for _, e := range entries {
			if e.Type()&os.ModeSymlink == 0 {
				continue
			}
			target := resolvePath_internal(filepath.Join(r, e.Name()))
			for _, c := range closed {
				if overlaps_internal(target, c) {
					return nil, fmt.Errorf("trial refused: %s in --trial-read %s links into %s, which a trial attempt never reads", e.Name(), d, c)
				}
			}
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// RefereeDirs are the candidate directories a stream's referee_dir names
// on this bench: its ':'-separated entries, each absolute or ~/ (this
// worker's home), in order; the referee runs from the first that is a
// directory here (Linux benches /opt/nova/schema-referee, macOS
// ~/sdk-referee), and the attempt's wall reaches none of them.
func RefereeDirs(spec string) []string {
	var out []string
	home, _ := os.UserHomeDir() // "": a ~/ entry is no candidate
	for _, d := range strings.Split(spec, ":") {
		if rest, ok := strings.CutPrefix(d, "~/"); ok {
			if home == "" {
				continue
			}
			d = filepath.Join(home, rest)
		}
		if filepath.IsAbs(d) {
			out = append(out, filepath.Clean(d))
		}
	}
	return out
}

// overlaps_internal: a is b, under it or holds it, as given or through
// their links (a path that does not exist is compared as given).
func overlaps_internal(a, b string) bool {
	for _, x := range []string{filepath.Clean(a), resolvePath_internal(a)} {
		for _, y := range []string{filepath.Clean(b), resolvePath_internal(b)} {
			if pathUnder_internal(x, y) || pathUnder_internal(y, x) {
				return true
			}
		}
	}
	return false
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
		if err := os.RemoveAll(d); err != nil {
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
	if err := g.ExportTree(ctx, clone, staged.Head, j.WorktreeDir); err != nil {
		return Staged{}, err
	}
	return staged, g.stageSiblings_internal(ctx, j, url, name, work, lock)
}

// ExportTree: see TrialGit. rev's tree is read into an index of its own,
// then checked out under dir: nothing of clone's .git goes with it.
func (g *OSGitOps) ExportTree(ctx context.Context, clone, rev, dir string) error {
	to := g.to_internal(g.Timeouts.WithDefaults().Stage)
	if err := os.RemoveAll(dir); err != nil {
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

// CollectSnapshot: see TrialGit. The tree must be a directory, not a link
// (the attempt could have replaced it with one to anywhere); git reads it
// as the clone's work tree with the worker's own config, never the tree's,
// and records a link as a link, never following it.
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
		if len(e) > 3 {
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

// collectTrial_internal ends a trial attempt's tree: its changes inside
// PATHS committed in the worker's own clone, outside the wall; what it
// changed outside them is named in the step log and never collected.
func (r *Runner) collectTrial_internal(ctx context.Context, job Job, rec JobRecord) (string, error) {
	tg, ok := r.Git.(TrialGit)
	if !ok {
		return "", errors.New("this worker's git cannot collect a trial attempt")
	}
	msg := rec.Consumer + ": the attempt's work, collected by nova-worker\n\nThe attempt edited a plain tree with no git; the worker committed its changes inside the card's PATHS.\n"
	c := Collected{Clone: r.clonePath_internal(rec.Consumer), Tree: filepath.Join(job.JobDir, "repo"), Base: cmp.Or(rec.PriorHead, rec.BaseSHA),
		Name: job.CommitName, Email: job.CommitEmail, Msg: msg, Paths: job.Paths}
	if rec.PreMerge != nil {
		c.Merged = rec.PreMerge.Tip
	}
	start := r.Now()
	head, outside, err := tg.CollectSnapshot(ctx, c)
	note := "ok"
	if err != nil {
		note = "fault: " + err.Error()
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

// refereeEnv_internal is the referee's environment for rec's card: its
// producer and consumer, stream, PATHS, TAGS (whole, and one name per key),
// the referee's directory, the head and the tree it judges.
func refereeEnv_internal(rec JobRecord, brief string, paths []string, dir, head, tree string) []string {
	tags, _ := card.Tags(brief)
	var words []string
	env := []string{"NOVA_SPRINT_CARD=" + rec.Producer, "NOVA_SPRINT_CONSUMER=" + rec.Consumer, "NOVA_SPRINT_STREAM=" + rec.Stream,
		"NOVA_SPRINT_REFEREE_DIR=" + dir, "NOVA_SPRINT_HEAD=" + head, "NOVA_SPRINT_TREE=" + tree}
	env = append(env, "NOVA_SPRINT_PATHS="+strings.Join(paths, ","))
	for _, t := range tags {
		words = append(words, t[0]+"="+t[1])
		env = append(env, "NOVA_SPRINT_TAG_"+t[0]+"="+t[1])
	}
	return append(env, "NOVA_SPRINT_TAGS="+strings.Join(words, " "))
}

// refereeStep_internal runs rec's referee after its DONE-WHENs and stream
// gates, outside the attempt's wall: a fresh export of the head into a
// scratch directory outside the job directory, the referee's directory
// readable, no network; green only at exit 0, whatever it says at the base.
// With BaseRed it is run at the untouched base too, where it must be red:
// green there, the referee tells the work from nothing at all, and the
// attempt is a fault naming that. Its output goes only to a log outside
// every job directory; the report says its exit and where the log is.
// red: the attempt is not green, and out is its outcome.
func (r *Runner) refereeStep_internal(ctx context.Context, jobDir string, rec *JobRecord) (out Outcome, red bool) {
	ref, ok, err := r.refereeOf_internal(rec.Consumer)
	fault := func(why string) (Outcome, bool) {
		return Outcome{Result: "fault", Head: rec.PushedHead, Reason: TailBytes([]byte("referee did not run: "+why), MaxReasonBytes)}, true
	}
	switch {
	case err != nil:
		return fault(err.Error())
	case !ok:
		return Outcome{}, false
	}
	rw, ok := r.Wall.(RefereeWall)
	tg, okGit := r.Git.(TrialGit)
	if !ok || !okGit {
		return fault("this worker's wall or git cannot run a referee")
	}
	dirs := RefereeDirs(ref.Dir)
	i := slices.IndexFunc(dirs, func(d string) bool { fi, err := os.Stat(d); return err == nil && fi.IsDir() })
	if i < 0 {
		return fault(fmt.Sprintf("no referee directory (%s) is a directory on %s: deploy it there", strings.Join(dirs, ", "), r.Host))
	}
	ref.Dir = dirs[i]
	info, err := readReceipt_internal(jobDir)
	if err != nil {
		return fault(err.Error())
	}
	run := func(rev, what string) (exit int, timedOut bool, out Outcome, notRun bool) {
		bound, left, _ := r.doneWhenBound_internal(*rec)
		if bound <= 0 {
			o, _ := fault(fmt.Sprintf("only %s of the card's deadline was left at the referee", left.Round(time.Second)))
			return 0, false, o, true
		}
		scratch := filepath.Join(r.RootDir, RefereeScratchDir, rec.Consumer)
		defer func() { r.report("removing the referee's scratch tree", os.RemoveAll(scratch)) }()
		tree := filepath.Join(scratch, "repo")
		if err := tg.ExportTree(ctx, r.clonePath_internal(rec.Consumer), rev, tree); err != nil {
			o, _ := fault(err.Error())
			return 0, false, o, true
		}
		for _, sub := range []string{"home", "tmp"} {
			if err := os.MkdirAll(filepath.Join(scratch, sub), 0o755); err != nil {
				o, _ := fault(err.Error())
				return 0, false, o, true
			}
		}
		j := Job{Consumer: rec.Consumer, Row: rec.Row, Repo: rec.Repo, Forge: rec.Forge, JobDir: scratch, WorktreeDir: tree, Trial: true, TrialRead: rec.TrialRead}
		res, err := rw.RunReferee(ctx, j, ref.Command, []string{ref.Dir}, refereeEnv_internal(*rec, info.Brief, info.Paths, ref.Dir, rev, tree), bound)
		r.keepRefereeLog_internal(*rec, what, rev, res)
		var own *WallTimeoutError
		if errors.As(err, &own) {
			return -1, true, Outcome{}, false
		}
		if fault2, why := isInfraFault_internal(res, err); fault2 {
			o, _ := fault(fmt.Sprintf("at %s %s: the wall could not run it (exit %d): %s", what, rev, res.ExitCode, strings.SplitN(why, ":", 2)[0]))
			return 0, false, o, true
		}
		return res.ExitCode, false, Outcome{}, false
	}
	exit, timedOut, o, notRun := run(rec.Outcome.Head, "head")
	if notRun {
		return o, true
	}
	rec.RefereeExit = &exit
	logPath := r.refereeLogPath_internal(*rec)
	if timedOut || exit != 0 {
		why := fmt.Sprintf("referee red at the head (exit %d)", exit)
		if timedOut {
			why = "referee red at the head (timed out)"
		}
		return Outcome{Result: "fail", Head: rec.PushedHead, Reason: why + "; the DONE-WHENs were green; its output is withheld from the card and kept on " + r.Host + " at " + logPath}, true
	}
	if ref.BaseRed && rec.BaseSHA != "" {
		bexit, btimed, bo, bnotRun := run(rec.BaseSHA, "base")
		if bnotRun {
			return bo, true
		}
		rec.RefereeBaseExit = &bexit
		if !btimed && bexit == 0 {
			return fault("the referee is green at the untouched base " + rec.BaseSHA + " too, so it does not tell the work from none: fix the referee (" + logPath + " on " + r.Host + ")")
		}
	}
	return Outcome{}, false
}

// refereeLogPath_internal is where rec's referee output is kept.
func (r *Runner) refereeLogPath_internal(rec JobRecord) string {
	return filepath.Join(r.RootDir, RefereeLogsDir, fmt.Sprintf("%s@%d.log", rec.Consumer, rec.Gen))
}

// keepRefereeLog_internal appends one referee run's output to rec's log,
// outside every job directory.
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
	_, err = fmt.Fprintf(f, "== referee at %s %s: exit %d\n%s\n", what, rev, res.ExitCode, res.Output)
	r.report("keeping the referee's log", errors.Join(err, f.Close()))
}
