package git

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
)

var runIDRe = regexp.MustCompile(`/actions/runs/(\d+)`)

// LandOutcome is what one landing pass found (LANDING.md). landed is the
// only automatic move; pending, unfinished, absent, base-moved and
// forge-rested are asked again by the caller (unfinished and absent only
// until the request's wait); every other outcome is a judgement for the
// coordinator.
type LandOutcome string

const (
	OutcomeLanded     LandOutcome = "landed"
	OutcomePending    LandOutcome = "ci_pending"    // checks queued or running
	OutcomeUnfinished LandOutcome = "ci_unfinished" // a check failed while others still run: no verdict yet; the caller bounds the wait
	OutcomeNoVerdict  LandOutcome = "ci_no_verdict" // every failing check was stopped (killed, cancelled, timed out), not failed
	OutcomeAbsent     LandOutcome = "ci_absent"     // no check reported yet: the caller bounds the wait
	OutcomeBaseMoved  LandOutcome = "base_moved"    // base moved after the gate: the pass runs again
	OutcomeRested     LandOutcome = "forge_rested"  // GitHub rate-limited the forge's identity: the pass runs again
	OutcomeRed        LandOutcome = "ci_red"        // a check failed
	OutcomeCIFault    LandOutcome = "ci_fault"      // a check faulted with no stop GitHub names (e.g. never started)
	OutcomeConflict   LandOutcome = "conflict"      // the heads do not merge onto base
	OutcomeRefused    LandOutcome = "merge_refused" // the forge refused the merge
	OutcomeUnopenable LandOutcome = "pr_unopenable" // the PR could not be opened or read
	OutcomeBranch     LandOutcome = "branch_failed" // the group branch could not be created or pushed
	OutcomeMissing    LandOutcome = "missing_head"  // a card's branch is not on origin
	OutcomeMoved      LandOutcome = "head_moved"    // a card's branch is no longer at the head the read passed
	OutcomeBehind     LandOutcome = "base_behind"   // a promotion's base does not contain main's tip
)

// LandRequest is one landing: the stream's heads (in landing order) and the
// card branches they are the tips of. One head is rung 1, more is rung 2.
// Gate is the gate the last pass of this request kept (LandResult.Kept;
// zero: none). LandOnSharedRed (policy's landing(stream).land_on_shared_red)
// merges a red gate whose every failing check is red on the base too
// (LANDING.md, "A red base": sharedRed_internal); false makes every red a
// judgement.
type LandRequest struct {
	RepoDir, Repo, Stream, Base string
	Heads, Branches             []string
	Gate                        Gate
	LandOnSharedRed             bool
	// Quiet is the branches of the stream's other merging cards: no CI
	// on them gates anything, so a pass that pushes a new gate cancels
	// their unfinished runs (quietRuns_internal).
	Quiet []string
	// Fresh gates even one head on the group branch (rung 2), never on the
	// card's own branch: the sprint's landings cancel a merging card's
	// runs (quietRuns_internal), so its own head may carry no verdict, and
	// the group branch's fresh merge always runs CI again (the cold read
	// of 2026-11-15).
	Fresh bool
}

// Gate is what a landing's CI gates: the PR's head branch, the sha, the
// base tip it was built on and its rung. The run keeps a pass's gate for
// the next pass of the same request, so a gate whose CI has no verdict
// yet is read to its verdict and never rebuilt or pushed again because
// the base moved (LANDING.md, "A group in flight").
type Gate struct {
	Branch, SHA, Base string
	Rung              int
}

// LandResult is one pass's outcome with the facts a judgement shows. A red
// one carries BaseFailing, the base tip's own failing checks when the base
// is red too, read from the base's completed checks only: a red base is the
// coordinator's whole-picture judgement, never classified here (LANDING.md
// "A red base"). Stopped names the failing checks GitHub says were stopped
// (killed, cancelled, timed out), apart from FailingCI, the ones that failed
// on their own; Pending is how many checks were still running. Gate is
// the gate the pass read; ConflictHead the head whose merge into the group
// failed, when the group's merge conflicted. SharedRed names the failing
// checks a landing merged over because the base is red on each of them
// too, and SharedProof how each was read red on the base (a landed result
// only; LandRequest.LandOnSharedRed).
type LandResult struct {
	Outcome                                                               LandOutcome
	Rung, Pending                                                         int
	BaseTip, GroupTip, GatedSHA, MergeSHA, PR, CIURL, Reason              string
	LandedHeads, Conflicts, FailingCI, FailingLines, BaseFailing, Stopped []string
	SharedRed                                                             []string
	ConflictHead, SharedProof                                             string
	Gate                                                                  Gate
	// Cancelled is the workflow runs this pass cancelled because they gate
	// no landing: the runs of merging cards' branches and of replaced group
	// heads (LANDING.md, "The landing's CI comes first").
	Cancelled []int64
	// StoppedRuns is the workflow run ids of the stopped checks on the gated
	// head: the run edge reruns them a bounded number of times on no verdict.
	StoppedRuns []int64
	// CancelFault is why a run could not be read or cancelled ("" none): the
	// run says it as an edge fault, and the pass went on.
	CancelFault string
	// OwnRed is whether a red is proven the card's own: a failing check
	// completed on the base tip read complete and was not red there
	// (sharedRed_internal). Only then does the tick send a card alone
	// straight back to fix; any other red stays the coordinator's.
	OwnRed bool
	// Stale is a merge the forge refused as behind a base that had not
	// moved (Forgejo's stored behind-count, updated in the background):
	// the run asks it again until the request's wait, then makes it a
	// fault, never a judgement or an unbounded wait.
	Stale bool
	// Incident is a merge that landed onto a base tip the gate never saw
	// (forge.ErrMergedOffBase): the card is landed, and the run reports it
	// as an edge fault ("" none).
	Incident string
	// BaseRunning is whether LandOnSharedRed could not compare a completed
	// red gate against the base tip because the base tip's checks are still
	// pending or running: the run edge polls until wait before judging.
	BaseRunning bool
}

// Kept is the gate the next pass of the same request reads: this pass's
// while its CI has no verdict yet (pending, unfinished, absent, a rested
// forge, or a red gate waiting for its base tip's checks to finish), else
// none: a verdict ends the request, and a green gate whose base moved is
// built again on the new tip.
func (r LandResult) Kept() Gate {
	switch r.Outcome {
	case OutcomePending, OutcomeUnfinished, OutcomeAbsent, OutcomeRested:
		return r.Gate
	case OutcomeRed:
		if r.BaseRunning {
			return r.Gate
		}
	}
	return Gate{}
}

func lockRepo_internal(ctx context.Context, dir string) (func() error, error) {
	if dir == "" {
		return func() error { return nil }, nil
	}
	lock, err := LockClone(ctx, dir)
	if err != nil {
		return nil, err
	}
	return lock.Close, nil
}

// LandPass is one pass of the landing (LANDING.md, "The ladder"). Heads all
// on base already have landed. Otherwise the PR's head is the one card's
// branch when it is a single head that already contains the base tip (rung
// 1), else the stream's group branch, rebuilt from the base tip with every
// head merged in (rung 2; and one head behind base, so that what CI passes
// contains the base it merges onto). The PR is found or opened against
// base, its checks read at the exact gated sha, and only a green one is
// merged, by the repository's allowed method, while base is still the tip
// it was gated on. A gate the request kept (req.Gate) is read as it is,
// on the base it was built on, while its branch is still at it; GitHub
// saying it conflicts with a base that moved lets it go, and the pass
// builds again on the new tip. Every failure is an outcome naming its
// facts, never a retry here; an error is a fault of git or the forge
// themselves.
func LandPass(ctx context.Context, g Git, fg forge.Forge, req LandRequest) (LandResult, error) {
	if err := checkRequest_internal(req, fg); err != nil {
		return LandResult{}, err
	}
	res := LandResult{Rung: min(len(req.Heads), 2)}
	unlock, err := lockRepo_internal(ctx, req.RepoDir)
	if err != nil {
		return res, err
	}
	baseTip, tips, err := fetchHeads_internal(ctx, g, req)
	if err != nil {
		return res, errors.Join(err, unlock())
	}
	res.BaseTip = baseTip
	for i, b := range req.Branches {
		if tips[i] == "" {
			res.Outcome, res.Reason = OutcomeMissing, fmt.Sprintf("branch %s is not on origin: push it, then answer retry", b)
			return res, unlock()
		}
	}
	all, err := allAncestors_internal(ctx, g, req.RepoDir, req.Heads, baseTip)
	if err = errors.Join(err, unlock()); err != nil || all {
		if all {
			res.Outcome, res.MergeSHA, res.LandedHeads = OutcomeLanded, baseTip, slices.Clone(req.Heads)
		}
		return res, err
	}
	if moved_internal(req, tips, &res) {
		return res, nil
	}
	kept, err := keeps_internal(ctx, g, fg, req, baseTip)
	if err != nil {
		return res, err
	}
	if kept {
		out, err := gateAndMerge_internal(ctx, g, fg, req, req.Gate.Branch, baseTip, keptResult_internal(req.Gate, res))
		if err != nil || out.Outcome != OutcomeConflict || req.Gate.Base == baseTip {
			return out, err
		}

	}
	unlockBuild, err := lockRepo_internal(ctx, req.RepoDir)
	if err != nil {
		return res, err
	}
	prHead, gated, done, err := gatedHead_internal(ctx, g, req, baseTip, &res)
	if err = errors.Join(err, unlockBuild()); err != nil || done {
		return res, err
	}
	res.GatedSHA = gated
	res.Gate = Gate{Branch: prHead, SHA: gated, Base: baseTip, Rung: res.Rung}
	quietRuns_internal(ctx, fg, req, &res)
	return gateAndMerge_internal(ctx, g, fg, req, prHead, baseTip, res)
}

// quietRuns_internal cancels, once per gate pushed, every unfinished
// workflow run that gates no landing, so the landing's own CI is never
// queued behind them (LANDING.md, "The landing's CI comes first"; Glenn
// 2026-11-15): a run on the group branch at any sha but the gate's (a
// replaced group head), and a run on a branch of the request or of the
// stream's other merging cards (req.Quiet) at any sha but the gate's (a
// card that is merging is gated only by its landing's PR). Nothing else is
// touched: not base, not another stream, not a card still being worked. A
// read or a cancel that fails is said in the reason and never stops the
// pass (LandResult.CancelFault: the first failure and how many); a rate
// limit stops the cancelling for this pass, and the next gate asks again.
// At most CancelMax runs are cancelled in one pass.
func quietRuns_internal(ctx context.Context, fg forge.Forge, req LandRequest, res *LandResult) {
	quiet := map[string]bool{GroupBranch(req.Stream): true}
	for _, b := range append(slices.Clone(req.Branches), req.Quiet...) {
		quiet[b] = true
	}
	runs, err := fg.Runs(ctx, req.Repo)
	if err != nil {
		res.CancelFault = "the unfinished runs could not be read to cancel those that gate no landing: " + edge.RedactN(err.Error(), edge.FailureMax)
		return
	}
	first, failed := "", 0
	defer func() {
		if failed > 0 {
			res.CancelFault = fmt.Sprintf("%d runs could not be cancelled; the first: %s", failed, first)
		}
	}()
	for _, r := range runs {
		if !quiet[r.Branch] || (r.Branch == res.Gate.Branch && strings.EqualFold(r.HeadSHA, res.GatedSHA)) {
			continue
		}
		if len(res.Cancelled) >= CancelMax {
			return
		}
		if err := fg.CancelRun(ctx, req.Repo, r.ID); err != nil {
			failed++
			if first == "" {
				first = fmt.Sprintf("run %d on %s: %s", r.ID, r.Branch, edge.RedactN(err.Error(), edge.FailureMax))
			}
			var fe *forge.FaultError
			if errors.As(err, &fe) && fe.Kind == forge.FaultRateLimit {
				return
			}
			continue
		}
		res.Cancelled = append(res.Cancelled, r.ID)
	}
}

// CancelMax is the most runs one pass cancels: a backlog longer than that
// is cancelled over the next gates, so a burst of POSTs never spends the
// forge identity's budget the landing itself reads its checks with.
const CancelMax = 300

// moved_internal is whether a card branch is not at the head the read
// passed, on either rung: a moved branch is the coordinator's judgement,
// never landed at a sha its branch has left (the deployed line's check,
// 2026-11-07).
func moved_internal(req LandRequest, tips []string, res *LandResult) bool {
	for i, tip := range tips {
		if tip != req.Heads[i] {
			res.Outcome = OutcomeMoved
			res.Reason = fmt.Sprintf("branch %s is at %s, not at the head %s the read passed", req.Branches[i], tip, req.Heads[i])
			return true
		}
	}
	return false
}

// keeps_internal is whether the request's kept gate is still the one to
// read: its branch still at it (the card's branch at its one head; the
// group branch, read on origin), and, when the base moved since it was
// built, its CI already started. A gate on a moved base whose CI has not
// started (a run queued at its sha, none in progress) is let go
// (Glenn 2026-11-15: a base move lets the in-flight group go): the pass
// rebuilds it on the new tip and pushes it, and quietRuns_internal cancels
// the replaced head's runs. A gate whose CI a runner has taken is read to
// its verdict, as before: rebuilding it on every move never lets CI finish
// (live 2026-11-10). A run list that cannot be read keeps the gate
// (LANDING.md "A group in flight"; tla/LandEdge.tla Gate1).
func keeps_internal(ctx context.Context, g Git, fg forge.Forge, req LandRequest, baseTip string) (bool, error) {
	switch {
	case req.Gate.SHA == "":
		return false, nil
	case req.Gate.Base != baseTip && queuedOnly_internal(ctx, fg, req):
		return false, nil

	case req.Gate.Branch != GroupBranch(req.Stream):
		return len(req.Heads) == 1 && req.Gate.SHA == req.Heads[0] && req.Gate.Branch == req.Branches[0], nil
	}
	tip, _, err := g.LsRemote(ctx, req.RepoDir, GroupRef(req.Stream))
	return err == nil && tip == req.Gate.SHA, err
}

// queuedOnly_internal is whether the kept gate's CI has not started: its
// sha on its branch has runs (forge.RunsAt: every run there, finished ones
// included, in one read) and every one is queued. A run in progress or
// finished (a check already read) keeps the gate; so do no runs yet (GitHub
// creates them seconds after the push) and a read that fails.
func queuedOnly_internal(ctx context.Context, fg forge.Forge, req LandRequest) bool {
	runs, err := fg.RunsAt(ctx, req.Repo, req.Gate.Branch, req.Gate.SHA)
	if err != nil || len(runs) == 0 {
		return false
	}
	for _, r := range runs {
		if r.Status != "queued" {
			return false
		}
	}
	return true
}

// keptResult_internal is res for a pass that reads the kept gate: its
// rung, the base it was built on, its sha.
func keptResult_internal(gate Gate, res LandResult) LandResult {
	res.Rung, res.BaseTip, res.GatedSHA, res.Gate = gate.Rung, gate.Base, gate.SHA, gate
	if gate.Rung == 2 {
		res.GroupTip = gate.SHA
	}
	return res
}

// PromoteRequest is one promotion of a stream's base to main (LANDING.md,
// "Landed means on main"): Merges are the base merges of the cards on
// base (a card's head where none is recorded).
type PromoteRequest struct {
	RepoDir, Repo, Stream, Base string
	Merges                      []string
}

// PromotePass is one pass of a promotion. Merges already on main's tip are
// landed there (so a base deleted, or a promotion another stream on the
// same base made, is no fault). Otherwise, of the merges on base's tip, a
// base that contains main's tip is gated as rung 1 gates a card's branch:
// the one PR base -> main, its checks at base's tip, merged green by the
// repository's allowed method while main is still the tip it was gated
// on, landing those merges. No merge on base (base force-pushed or reset)
// and a base behind main are the coordinator's judgement; so is anything
// gateAndMerge does not merge, as on rung 1.
func PromotePass(ctx context.Context, g Git, fg forge.Forge, req PromoteRequest) (LandResult, error) {
	if len(req.Merges) == 0 || req.Stream == "" || req.Base == "" || req.Repo == "" {
		return LandResult{}, fmt.Errorf("promote refused: PromotePass needs a repo, a stream, a base and the merges")
	}
	if fg == nil {
		return LandResult{}, fmt.Errorf("promote refused: stream %s has no forge, so nothing lands automatically: land each card by hand with nova-sprint land <card> --reason <why>", req.Stream)
	}
	unlock, err := lockRepo_internal(ctx, req.RepoDir)
	if err != nil {
		return LandResult{}, err
	}
	main, mainTip, onBase, res, done, err := promotePrep_internal(ctx, g, req)
	if err = errors.Join(err, unlock()); err != nil || done {
		return res, err
	}
	return gateAndMerge_internal(ctx, g, fg, LandRequest{RepoDir: req.RepoDir, Repo: req.Repo, Stream: req.Stream, Base: main, Heads: onBase, Branches: []string{req.Base}}, req.Base, mainTip, res)
}

func promotePrep_internal(ctx context.Context, g Git, req PromoteRequest) (string, string, []string, LandResult, bool, error) {
	main, mainTip, err := g.Main(ctx, req.RepoDir)
	if err != nil {
		return "", "", nil, LandResult{}, true, err
	}
	res := LandResult{Rung: 1, BaseTip: mainTip}
	baseTip, based, err := g.LsRemote(ctx, req.RepoDir, "refs/heads/"+req.Base)
	if err != nil {
		return "", "", nil, res, true, err
	}
	refs := []string{"refs/heads/" + main}
	if based {
		refs = append(refs, "refs/heads/"+req.Base)
	}
	if err := g.Fetch(ctx, req.RepoDir, refs...); err != nil {
		return "", "", nil, res, true, err
	}
	on, err := onTip_internal(ctx, g, req.RepoDir, req.Merges, mainTip)
	switch {
	case err != nil:
		return "", "", nil, res, true, err
	case len(on) > 0:
		res.Outcome, res.MergeSHA, res.LandedHeads = OutcomeLanded, mainTip, on
		return "", "", nil, res, true, nil
	case !based:
		return "", "", nil, res, true, fmt.Errorf("promote refused: base branch %s is not on origin", req.Base)
	}
	onBase, err := onTip_internal(ctx, g, req.RepoDir, req.Merges, baseTip)
	if err != nil {
		return "", "", nil, res, true, err
	}
	if len(onBase) == 0 {
		res.Outcome, res.Reason = OutcomeMissing, fmt.Sprintf("none of the merges %s is on %s at %s: was it force-pushed or reset?", strings.Join(req.Merges, ", "), req.Base, baseTip)
		return "", "", nil, res, true, nil
	}
	up, err := g.IsAncestor(ctx, req.RepoDir, mainTip, baseTip)
	if err != nil {
		return "", "", nil, res, true, err
	}
	if !up {
		res.Outcome, res.Reason = OutcomeBehind, fmt.Sprintf("%s at %s does not contain %s at %s: merge %s into it, then answer retry", req.Base, baseTip, main, mainTip, main)
		return "", "", nil, res, true, nil
	}
	res.GatedSHA = baseTip
	return main, mainTip, onBase, res, false, nil
}

// onTip_internal is the shas that are tip or its ancestors.
func onTip_internal(ctx context.Context, g Git, repoDir string, shas []string, tip string) ([]string, error) {
	var on []string
	for _, s := range shas {
		ok, err := g.IsAncestor(ctx, repoDir, s, tip)
		if err != nil {
			return nil, err
		}
		if ok {
			on = append(on, s)
		}
	}
	return on, nil
}

func checkRequest_internal(req LandRequest, fg forge.Forge) error {
	if len(req.Heads) == 0 || len(req.Heads) != len(req.Branches) || req.Stream == "" || req.Base == "" || req.Repo == "" {
		return fmt.Errorf("land refused: LandPass needs a repo, a stream, a base and one branch per head")
	}
	if fg == nil {
		return fmt.Errorf("land refused: stream %s has no forge, so nothing lands automatically: land each card by hand with nova-sprint land <card> --reason <why>", req.Stream)
	}
	for _, b := range req.Branches {
		if err := ValidateCardBranch(req.Stream, b); err != nil {
			return err
		}
	}
	return nil
}

// fetchHeads_internal reads base's tip and each card branch's tip ("" when
// the branch is not on origin), in one multi-ref ls-remote when g supports
// RefsReader, and fetches base and the heads.
func fetchHeads_internal(ctx context.Context, g Git, req LandRequest) (string, []string, error) {
	baseRef := "refs/heads/" + req.Base
	tips := make([]string, len(req.Branches))
	var baseTip string
	if rr, ok := g.(RefsReader); ok {
		refs := make([]string, 0, 1+len(req.Branches))
		refs = append(refs, baseRef)
		for _, b := range req.Branches {
			refs = append(refs, "refs/heads/"+b)
		}
		found, err := rr.LsRemoteRefs(ctx, req.RepoDir, refs...)
		if err != nil {
			return "", nil, err
		}
		baseTip = found[baseRef]
		if baseTip == "" {
			return "", nil, fmt.Errorf("land refused: base branch %s is not on origin", req.Base)
		}
		for i, b := range req.Branches {
			tips[i] = found["refs/heads/"+b]
		}
	} else {
		var ok bool
		var err error
		baseTip, ok, err = g.LsRemote(ctx, req.RepoDir, baseRef)
		if err != nil {
			return "", nil, err
		}
		if !ok {
			return "", nil, fmt.Errorf("land refused: base branch %s is not on origin", req.Base)
		}
		for i, b := range req.Branches {
			if tips[i], _, err = g.LsRemote(ctx, req.RepoDir, "refs/heads/"+b); err != nil {
				return "", nil, err
			}
		}
	}
	if slices.Contains(tips, "") {
		return baseTip, tips, nil
	}
	return baseTip, tips, g.Fetch(ctx, req.RepoDir, append([]string{baseRef}, req.Heads...)...)
}

// gatedHead_internal is the PR's head branch and the sha CI must pass: the
// card's own branch at its head (rung 1, a head containing the base tip),
// else the group branch, rebuilt and pushed (done with its outcome when the
// merge or the push failed).
func gatedHead_internal(ctx context.Context, g Git, req LandRequest, baseTip string, res *LandResult) (string, string, bool, error) {
	if len(req.Heads) == 1 && !req.Fresh {
		up, err := g.IsAncestor(ctx, req.RepoDir, baseTip, req.Heads[0])
		if err != nil {
			return "", "", true, err
		}
		if up {
			return req.Branches[0], req.Heads[0], false, nil
		}
	}
	res.Rung = 2 // the group branch gates, one head or more
	sha, done, err := buildGroup_internal(ctx, g, req, baseTip, res)
	return GroupBranch(req.Stream), sha, done, err
}

// buildGroup_internal merges the heads onto the base tip and pushes the
// result to the group branch (force, leased on its tip as read). The merge
// is deterministic (MergeGroup dates its commits at the base's), so a pass
// that runs again with the same base and heads pushes nothing new and CI is
// not restarted.
func buildGroup_internal(ctx context.Context, g Git, req LandRequest, baseTip string, res *LandResult) (string, bool, error) {
	merged, err := g.MergeGroup(ctx, req.RepoDir, baseTip, req.Heads)
	if err != nil {
		return "", true, err
	}
	if merged.Kind != MergeOK {
		res.Outcome, res.Conflicts, res.ConflictHead = OutcomeConflict, merged.Conflicts, merged.Head
		res.Reason = cmp.Or(merged.Reason, "the heads do not merge onto "+baseTip)
		return "", true, nil
	}
	old, _, err := g.LsRemote(ctx, req.RepoDir, GroupRef(req.Stream))
	if err != nil {
		return "", true, err
	}
	res.GroupTip = merged.SHA
	if old == merged.SHA {
		return merged.SHA, false, nil
	}
	if err := g.Push(ctx, req.RepoDir, merged.SHA, GroupRef(req.Stream), old); err != nil {
		res.Outcome, res.GroupTip = OutcomeBranch, old
		res.Reason = fmt.Sprintf("the group branch %s could not be pushed to %s: %s", GroupBranch(req.Stream), merged.SHA, edge.RedactN(err.Error(), edge.FailureMax))
		return "", true, nil
	}
	return merged.SHA, false, nil
}

// gateAndMerge_internal is the PR against base, its checks at the gated
// sha, and the merge of a green one while base is still the gated tip.
func gateAndMerge_internal(ctx context.Context, g Git, fg forge.Forge, req LandRequest, prHead, passBaseTip string, res LandResult) (LandResult, error) {
	pr, ok, err := fg.PR(ctx, req.Repo, prHead, req.Base)
	if err == nil && !ok {
		pr, err = fg.OpenPR(ctx, req.Repo, prHead, req.Base, fmt.Sprintf("%s: land %d card(s)", req.Stream, len(req.Heads)), "Opened by nova-sprint's landing. "+strings.Join(req.Branches, ", "))
	}
	if err != nil {
		if !rested_internal(err, &res) {
			res.Outcome, res.Reason = OutcomeUnopenable, fmt.Sprintf("the PR %s -> %s could not be opened or read: %s", prHead, req.Base, edge.RedactN(err.Error(), edge.FailureMax))
		}
		return res, nil
	}
	res.PR = cmp.Or(pr.URL, fmt.Sprintf("#%d", pr.Number))
	switch {
	case pr.HeadSHA != "" && !strings.EqualFold(pr.HeadSHA, res.GatedSHA):
		res.Outcome, res.Reason = OutcomePending, "the PR's head is "+pr.HeadSHA+", not yet the gated "+res.GatedSHA
		return res, nil
	case pr.Mergeable == "CONFLICTING":
		now, ok, err := g.LsRemote(ctx, req.RepoDir, "refs/heads/"+req.Base)
		if err != nil || !ok {
			return res, fmt.Errorf("land: ls-remote %s on conflicting PR: %w", req.Base, cmp.Or(err, ErrMissingRef))
		}
		if now != passBaseTip {
			res.Outcome, res.Reason = OutcomeBaseMoved, "base moved from "+passBaseTip+" to "+now+" after the gate"
			return res, nil
		}
		res.Outcome, res.Reason = OutcomeConflict, "GitHub says "+res.PR+" conflicts with "+req.Base
		return res, nil
	}
	if done := readChecks_internal(ctx, fg, req, &res); done {
		return res, nil
	}
	now, ok, err := g.LsRemote(ctx, req.RepoDir, "refs/heads/"+req.Base)
	if err != nil || !ok {
		return res, fmt.Errorf("land: ls-remote %s before the merge: %w", req.Base, cmp.Or(err, ErrMissingRef))
	}
	if now != res.BaseTip {
		res.Outcome, res.Reason = OutcomeBaseMoved, "base moved from "+res.BaseTip+" to "+now+" after the gate"
		return res, nil
	}
	if strings.EqualFold(pr.Mergeable, "UNKNOWN") {
		res.Outcome, res.Reason = OutcomePending, "GitHub is still computing whether "+res.PR+" merges cleanly (mergeable is UNKNOWN)"
		return res, nil
	}
	var sha string
	if bm, ok := fg.(forge.BaseMerger); ok { // Forgejo: serial per base, the base read live, the merge's parent checked
		sha, err = bm.MergeOnto(ctx, req.Repo, pr.Number, res.GatedSHA, req.Base, res.BaseTip)
	} else {
		sha, err = fg.Merge(ctx, req.Repo, pr.Number, res.GatedSHA)
	}
	switch {
	case errors.Is(err, forge.ErrBehind):
		// the base moved (base_moved: gated again on the new tip), or the
		// forge's stored view of it is stale (Stale: asked again until
		// the request's wait, then a fault)
		now, ok, lerr := g.LsRemote(ctx, req.RepoDir, "refs/heads/"+req.Base)
		if lerr != nil || !ok {
			return res, fmt.Errorf("land: ls-remote %s after the forge said the head is behind: %w", req.Base, cmp.Or(lerr, ErrMissingRef))
		}
		res.Outcome = OutcomeBaseMoved
		if now == res.BaseTip {
			res.Stale = true
			res.Reason = "the forge refused the merge of " + res.PR + " as behind " + req.Base + ", which is still at the gated " + res.BaseTip + ": its stored view of the base is stale (it rechecks a pull request in the background): " + edge.RedactN(err.Error(), edge.FailureMax)
		} else {
			res.Reason = "the forge refused the merge of " + res.PR + ": " + req.Base + " moved from " + res.BaseTip + " to " + now + " after the gate: " + edge.RedactN(err.Error(), edge.FailureMax)
		}
		return res, nil
	case errors.Is(err, forge.ErrNotYet):
		res.Outcome, res.Reason = OutcomePending, "the forge is still checking "+res.PR+": "+edge.RedactN(err.Error(), edge.FailureMax)
		return res, nil
	case errors.Is(err, forge.ErrMergedOffBase) && edge.IsFullSHA(sha):
		// it is on the base: landed, and an incident the run says and
		// records in the landed card's reason
		res.Incident = "INCIDENT merge " + sha + " landed off the gated tip " + res.BaseTip
		if oe := (*forge.OffBaseError)(nil); errors.As(err, &oe) {
			res.Incident = oe.Incident()
		}
	case err != nil:
		res.Outcome, res.Reason = OutcomeRefused, "the forge refused the merge of "+res.PR+": "+edge.RedactN(err.Error(), edge.FailureMax)
		return res, nil
	}
	res.Outcome, res.MergeSHA, res.LandedHeads = OutcomeLanded, sha, slices.Clone(req.Heads)
	return res, nil
}

// rested_internal is whether err is GitHub rate-limiting the forge's
// identity (forge.FaultRateLimit), and if so makes res forge_rested: no
// fact about the landing, so the run asks the pass again as it does a
// pending CI (LAYER-4-EDGES "Rate limits": a fault that spends nothing),
// never a judgement per card. Only the reads before the merge come here: a
// merge GitHub did not answer stays merge_refused, the coordinator's.
func rested_internal(err error, res *LandResult) bool {
	var fe *forge.FaultError
	if !errors.As(err, &fe) || fe.Kind != forge.FaultRateLimit {
		return false
	}
	res.Outcome, res.Reason = OutcomeRested, "GitHub rate-limited the forge's identity: "+edge.RedactN(err.Error(), edge.FailureMax)
	return true
}

// readChecks_internal reads the gated sha's checks into res: true (with
// res's outcome) unless they are green. A verdict is taken only from checks
// that have all completed (LANDING.md "A verdict only from completed
// checks"): a failure while others still run is unfinished, asked again
// until the request's wait, and no log is read until its run completed.
func readChecks_internal(ctx context.Context, fg forge.Forge, req LandRequest, res *LandResult) bool {
	rollups, err := fg.Checks(ctx, req.Repo, []string{res.GatedSHA})
	if err != nil {
		if !rested_internal(err, res) {
			res.Outcome, res.Reason = OutcomeCIFault, "the checks of "+res.GatedSHA+" could not be read: "+edge.RedactN(err.Error(), edge.FailureMax)
		}
		return true
	}
	r := rollups[res.GatedSHA]
	res.CIURL, res.FailingCI = r.URL, r.Failing
	res.Reason = cmp.Or(r.Reason, string(r.State))
	switch r.State {
	case forge.CheckGreen:
		return false
	case forge.CheckPending:
		res.Outcome = OutcomePending
	case forge.CheckAbsent, "":
		res.Outcome = OutcomeAbsent
	default:
		if r.Waiting {
			res.Outcome, res.Pending = OutcomeUnfinished, r.Pending
			res.Reason = fmt.Sprintf("%d checks still pending; failing so far: %s", r.Pending, strings.Join(r.Failing, ", "))
			return true
		}
		verdict_internal(ctx, fg, req, res, r)
		return len(res.SharedRed) == 0 // red only on the base's own reds: merged as a green one is
	}
	return true
}

// HandVerdict is whether a hand landing (nova-sprint land, a judgement
// answered land) may merge pr at sha on r, its checks read once at sha: only
// on green, the verdict readChecks_internal merges on. Otherwise ok is false
// with the problem, naming the checks, and the next step. Nothing waits or
// polls: pending checks are a refusal to try again once they complete.
func HandVerdict(pr, sha string, r forge.CheckRollup) (problem, fix string, ok bool) {
	why := cmp.Or(r.Reason, string(r.State))
	switch {
	case r.State == forge.CheckGreen:
		return "", "", true
	case r.State == forge.CheckPending || r.Waiting:
		return fmt.Sprintf("%s's checks at %s have no verdict yet (%d pending; %s)", pr, sha, r.Pending, why),
			"wait for them to complete (gh pr checks " + pr + "), then land it again; land never waits", false
	case r.State == forge.CheckRed || r.State == forge.CheckFault:
		return fmt.Sprintf("%s's checks at %s are %s: %s", pr, sha, r.State, strings.Join(r.Failing, ", ")),
			"send it to fix (nova-sprint judge <judgement> fix --reason \"<why>\"), or make those checks green and land it again", false
	default:
		return fmt.Sprintf("%s's checks at %s give no verdict: %s", pr, sha, cmp.Or(r.Reason, "no check ran green")),
			"make CI run on the branch (a workflow that skips sprint/ branches runs nothing), then land it again; or send it to fix", false
	}
}

// verdict_internal judges the gated sha's completed checks that did not
// pass, read once with how GitHub says each stopped (forge.Failures). A
// stopped check (killed, cancelled, timed out) is no verdict about the code
// and is named apart. Every one stopped is the coordinator's no-verdict
// judgement at once, with the first stopped check's failing lines: the
// sprint never runs CI again (LESSONS-PRIORITY-AND-MERGE W19). Otherwise red (a fault when
// none of the own failures is a failed check) with the first own failure's
// lines and, on red, the base tip's own completed red beside it.
func verdict_internal(ctx context.Context, fg forge.Forge, req LandRequest, res *LandResult, r forge.CheckRollup) {
	fails, err := fg.Failures(ctx, req.Repo, res.GatedSHA)
	if err != nil {
		if rested_internal(err, res) {
			return
		}
		res.Reason += "; how each failing check stopped was not read: " + edge.RedactN(err.Error(), edge.FailureMax)
		fails = nil
	}
	own, stopped := split_internal(fails, r)
	for _, f := range stopped {
		res.Stopped = append(res.Stopped, f.Name+" "+f.Stop)
		if m := runIDRe.FindStringSubmatch(f.URL); len(m) == 2 {
			if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && id > 0 && !slices.Contains(res.StoppedRuns, id) {
				res.StoppedRuns = append(res.StoppedRuns, id)
			}
		}
	}
	if len(own) == 0 {
		res.Outcome, res.FailingCI, res.CIURL = OutcomeNoVerdict, nil, stopped[0].URL
		res.Reason = "every failing check was stopped, not failed (no verdict about the code): " + strings.Join(res.Stopped, ", ")
		res.FailingLines = failedLines_internal(ctx, fg, req.Repo, stopped[0].URL)
		return
	}
	res.FailingCI, res.CIURL = nil, own[0].URL
	for _, f := range own {
		if f.Name != "" {
			res.FailingCI = append(res.FailingCI, f.Name)
		}
	}
	if r.State == forge.CheckFault {
		res.Outcome = OutcomeCIFault
		return
	}
	res.Outcome = OutcomeRed
	res.FailingLines = failedLines_internal(ctx, fg, req.Repo, own[0].URL)
	bc := baseRed_internal(ctx, fg, req, res)
	if req.LandOnSharedRed && res.Outcome == OutcomeRed {
		sharedRed_internal(ctx, fg, req, res, own, bc)
		if len(stopped) > 0 {
			if len(res.SharedRed) > 0 {
				res.SharedRed, res.SharedProof = nil, ""
				res.Outcome = OutcomeNoVerdict
				res.Reason += "; not landed on the base's reds: every non-shared failing check of the head was stopped, not failed (no verdict about it)"
			} else if !strings.Contains(res.Reason, "not landed on the base's reds") {
				res.Reason += "; not landed on the base's reds: a failing check of the head was stopped, not failed (no verdict about it)"
			}
		}
	}
}

// baseChecks_internal is the base tip's checks as baseRed_internal read
// them: complete (every check completed and, when red, how each stopped
// read), its own failures (failing: the stopped ones apart), its stopped
// checks, every check it read (ran), and partial when GitHub's counts
// settled it without every page read (a check missing from ran may have run).
type baseChecks_internal struct {
	complete, partial     bool
	failing, stopped, ran []string
}

// sharedRed_internal is the rule that lands a red gate without the
// coordinator (LANDING.md, "A red base"; tla/LandEdge.tla SharedRedOnly):
// every own failing check of the gate is red on the base it was gated on.
// A check the base tip's own run read red is red on the base. A check the
// base tip's run completed and did not read red (green, or stopped: no
// verdict) is the card's own. A check the base tip's run never ran (one
// that runs only on PRs) is red on the base only when the PR that merged
// the base tip ran it red on a head whose tree is the base tip's tree:
// that run ran the base's exact code. Anything else (the base still
// running or unread, a check with no name, any read that fails, no such
// PR, a head of another tree, that PR's checks not complete) is the
// card's own red, said in the reason, and stays the coordinator's
// judgement. A rate-limited read is forge_rested: asked again.
func sharedRed_internal(ctx context.Context, fg forge.Forge, req LandRequest, res *LandResult, own []forge.Failure, bc baseChecks_internal) {
	no := func(why string) { res.Reason += "; not landed on the base's reds: " + why }
	if !bc.complete {
		no("the base tip's checks were not read complete")
		return
	}
	var names, prOnly []string
	unnamed := false
	for _, f := range own {
		switch {
		case f.Name == "":
			unnamed = true
		case slices.Contains(bc.failing, f.Name):
			names = append(names, f.Name)
		case slices.Contains(bc.ran, f.Name):
			res.OwnRed = !slices.Contains(bc.stopped, f.Name)
			no(f.Name + " is red on the card's head, not on the base tip " + res.BaseTip)
			return
		default:
			prOnly = append(prOnly, f.Name)
			names = append(names, f.Name)
		}
	}
	if unnamed {
		no("a failing check has no name")
		return
	}
	proof := ""
	if shared := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(prOnly, n) }); len(shared) > 0 {
		proof = strings.Join(shared, ", ") + " red on the base tip " + res.BaseTip
	}
	if len(prOnly) > 0 {
		on, why := prPathRed_internal(ctx, fg, req, res, prOnly)
		if why != "" {
			if res.Outcome == OutcomeRed {
				no(why)
			}
			return
		}
		proof = strings.TrimPrefix(proof+"; "+on, "; ")
	}
	res.SharedRed, res.SharedProof = names, proof
}

// prPathRed_internal is how checks the base tip's own run never ran are
// read red on the base (sharedRed_internal): on the PR that merged the
// base tip, at a head with the tip's tree, every one of them failed on its
// own. It is that proof, or why there is none ("" and res forge_rested
// when GitHub rate-limited a read).
func prPathRed_internal(ctx context.Context, fg forge.Forge, req LandRequest, res *LandResult, checks []string) (string, string) {
	which := strings.Join(checks, ", ")
	pr, ok, err := fg.BasePR(ctx, req.Repo, res.BaseTip)
	switch {
	case err != nil && rested_internal(err, res):
		return "", "rested"
	case err != nil:
		return "", "the PR that merged the base tip could not be read (" + edge.RedactN(err.Error(), edge.FailureMax) + "), and " + which + " never ran on the base tip itself"
	case !ok:
		return "", which + " never ran on the base tip " + res.BaseTip + ", and no PR merged it"
	case !pr.SameTree:
		return "", which + " never ran on the base tip " + res.BaseTip + ", and the head of PR " + cmp.Or(pr.URL, fmt.Sprint(pr.Number)) + " that merged it is not its tree"
	}
	at := cmp.Or(pr.URL, fmt.Sprintf("#%d", pr.Number))
	rollups, err := fg.Checks(ctx, req.Repo, []string{pr.HeadSHA})
	if err != nil {
		if rested_internal(err, res) {
			return "", "rested"
		}
		return "", "the checks of " + at + "'s head could not be read: " + edge.RedactN(err.Error(), edge.FailureMax)
	}
	r := rollups[pr.HeadSHA]
	if !r.Waiting && r.State == forge.CheckGreen {
		res.OwnRed = true
		return "", which + " never ran on the base tip " + res.BaseTip + ", and " + at + " that merged it is not red with its checks complete (" + string(r.State) + ")"
	}
	if r.State != forge.CheckRed || r.Waiting {
		return "", which + " never ran on the base tip " + res.BaseTip + ", and " + at + " that merged it is not red with its checks complete (" + string(cmp.Or(r.State, forge.CheckAbsent)) + ")"
	}
	fails, err := fg.Failures(ctx, req.Repo, pr.HeadSHA)
	if err != nil {
		if rested_internal(err, res) {
			return "", "rested"
		}
		return "", "how the checks of " + at + "'s head stopped was not read: " + edge.RedactN(err.Error(), edge.FailureMax)
	}
	red, stopped := split_internal(fails, r)
	for _, c := range checks {
		if !slices.ContainsFunc(red, func(f forge.Failure) bool { return f.Name == c }) {
			if !slices.ContainsFunc(stopped, func(f forge.Failure) bool { return f.Name == c }) && (slices.Contains(r.Ran, c) || !r.RanPartial) {
				res.OwnRed = true
			}
			return "", c + " is red on the card's head; it runs only on PRs, and " + at + " that merged the base tip did not fail it"
		}
	}
	return which + " red on " + at + " at " + pr.HeadSHA + ", the PR that merged the base tip, with its tree", ""
}

// split_internal is a sha's failures as its own (failed) and stopped ones;
// with none read, the rollup's own failing list (maybe none), each failed
// on its own, the first at the rollup's URL.
func split_internal(fails []forge.Failure, r forge.CheckRollup) (own, stopped []forge.Failure) {
	for _, f := range fails {
		if f.Stop != "" {
			stopped = append(stopped, f)
		} else {
			own = append(own, f)
		}
	}
	if len(fails) == 0 {
		own = []forge.Failure{{URL: r.URL}}
		for i, n := range r.Failing {
			if i == 0 {
				own[0].Name = n
			} else {
				own = append(own, forge.Failure{Name: n})
			}
		}
	}
	return own, stopped
}

// baseRed_internal reads the base tip's checks into res.BaseFailing when
// the base is red too, its checks have all completed and some failed on
// their own (D's rule, as for the head: forge.Failures). The base's
// stopped checks are named apart in the reason; a base whose failing
// checks were all stopped is not red; a base whose checks still run is
// said as such, with what is red so far, and never compared; one that
// cannot be read is said in the reason.
func baseRed_internal(ctx context.Context, fg forge.Forge, req LandRequest, res *LandResult) baseChecks_internal {
	base, err := fg.Checks(ctx, req.Repo, []string{res.BaseTip})
	if err != nil {
		if req.LandOnSharedRed && rested_internal(err, res) {
			return baseChecks_internal{} // asked again: a rest is no fact about the base
		}
		res.Reason += "; the checks of the base tip " + res.BaseTip + " could not be read: " + edge.RedactN(err.Error(), edge.FailureMax)
		return baseChecks_internal{}
	}
	b := base[res.BaseTip]
	switch {
	case b.State == forge.CheckPending || b.Waiting:
		if req.LandOnSharedRed {
			res.BaseRunning = true
		}
		red := []string{}
		if b.State == forge.CheckRed {
			red = b.Failing
		}
		res.Reason += fmt.Sprintf("; base CI still running at its tip %s: %d red so far", res.BaseTip, len(red))
		if len(red) > 0 {
			res.Reason += " (" + strings.Join(red, ", ") + ")"
		}
		return baseChecks_internal{}
	case b.State == forge.CheckGreen || b.State == forge.CheckAbsent:
		return baseChecks_internal{complete: true, partial: b.RanPartial, ran: b.Ran}
	case b.State != forge.CheckRed:
		return baseChecks_internal{}
	}
	fails, err := fg.Failures(ctx, req.Repo, res.BaseTip)
	if err != nil {
		if req.LandOnSharedRed && rested_internal(err, res) {
			return baseChecks_internal{}
		}
		res.Reason += "; the base tip " + res.BaseTip + " is red on " + strings.Join(b.Failing, ", ") + ", but how each stopped was not read, so it is not called red: " + edge.RedactN(err.Error(), edge.FailureMax)
		return baseChecks_internal{}
	}
	own, stopped := split_internal(fails, b)
	var names, stoppedNames []string
	for _, f := range stopped {
		names = append(names, f.Name+" "+f.Stop)
		if f.Name != "" {
			stoppedNames = append(stoppedNames, f.Name)
		}
	}
	for _, f := range own {
		if f.Name != "" {
			res.BaseFailing = append(res.BaseFailing, f.Name)
		}
	}
	switch {
	case len(stopped) > 0 && len(res.BaseFailing) == 0:
		res.Reason += "; the base tip's failing checks were all stopped, not failed (no verdict about the base): " + strings.Join(names, ", ")
	case len(stopped) > 0:
		res.Reason += "; on the base tip, stopped, not failed: " + strings.Join(names, ", ")
	}
	ran := slices.Clone(b.Ran)
	for _, f := range fails { // a failure the rollup did not name still ran
		if f.Name != "" && !slices.Contains(ran, f.Name) {
			ran = append(ran, f.Name)
		}
	}
	return baseChecks_internal{complete: true, partial: b.RanPartial, failing: res.BaseFailing, stopped: stoppedNames, ran: ran}
}

// failedLines_internal is the first failing lines of the check at url; a
// log that cannot be read is said in the lines, never dropped.
func failedLines_internal(ctx context.Context, fg forge.Forge, repo, url string) []string {
	lines, err := fg.FailedLines(ctx, repo, url)
	if err != nil {
		return []string{"(the failing log was not read: " + edge.RedactN(err.Error(), edge.FailureMax) + ")"}
	}
	return lines
}

func allAncestors_internal(ctx context.Context, g Git, repoDir string, heads []string, target string) (bool, error) {
	for _, h := range heads {
		if ok, err := g.IsAncestor(ctx, repoDir, h, target); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}
