package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/verbs"
)

// lander is verbs.Lander: the hand landing and the stream's group branch,
// as the host's gh identity (intent rule 32). Its clones are its own (a
// directory apart from run's), since a hand merge checks a commit out.
type lander struct {
	clones  *origin
	forge   forge.Forge
	forgejo func(api string) (forge.Forge, error) // a forgejo stream's, as this seat
}

// locked is the stream's clone under its lock with refs fetched
// (origin.locked); the caller closes the lock after its last write.
func (l *lander) locked(ctx context.Context, s store.Stream, refs ...string) (string, *os.File, error) {
	url, err := git.CloneURL(s.Repo, s.Forge)
	if err != nil {
		return "", nil, err
	}
	return l.clones.locked(ctx, url, refs...)
}

// Heads is every branch at the stream's origin.
func (l *lander) Heads(ctx context.Context, s store.Stream) (map[string]string, error) {
	url, err := git.CloneURL(s.Repo, s.Forge)
	if err != nil {
		return nil, err
	}
	return l.clones.git.Heads(ctx, url)
}

// CreateGroup pushes sha to the stream's group branch, leased on its
// absence: a branch made meanwhile is not overwritten.
func (l *lander) CreateGroup(ctx context.Context, s store.Stream, sha string) error {
	dir, lock, err := l.locked(ctx, s, "refs/heads/"+s.Base)
	if err != nil {
		return err
	}
	return errors.Join(l.clones.git.Push(ctx, dir, sha, git.GroupRef(s.Name), ""), lock.Close())
}

// OnMain is whether sha is on the default branch at the stream's origin
// (git.Client.Main), read in the clone after a fetch of origin's refs.
func (l *lander) OnMain(ctx context.Context, s store.Stream, sha string) (bool, error) {
	dir, lock, err := l.locked(ctx, s)
	if err != nil {
		return false, err
	}
	_, tip, err := l.clones.git.Main(ctx, dir)
	on := false
	if err == nil {
		on, err = l.clones.git.IsAncestor(ctx, dir, sha, tip)
	}
	return on, errors.Join(err, lock.Close())
}

// OnBase is whether sha is on the stream's base at origin, read in the
// clone after a fetch of the base: a merge recorded on base is checked on
// the base the stream has now, never trusted from the record.
func (l *lander) OnBase(ctx context.Context, s store.Stream, sha string) (bool, error) {
	dir, lock, err := l.locked(ctx, s, "refs/heads/"+s.Base)
	if err != nil {
		return false, err
	}
	tip, ok, err := l.clones.git.LsRemote(ctx, dir, "refs/heads/"+s.Base)
	on := false
	if err == nil && ok {
		on, err = l.clones.git.IsAncestor(ctx, dir, sha, tip)
	}
	return on, errors.Join(err, lock.Close())
}

// Land merges head (the tip of branch) into the stream's base: base's tip
// when head is on it already; else the PR branch -> base merged by the
// repository's allowed method (opened when there is none) only when its
// checks at head are green (git.HandVerdict), or, with no forge and no CI
// in the repository (noCI_internal), head merged onto base's tip and
// pushed fast-forward.
// One lock on the clone is held from the fetch through the push (a merge
// with no forge checks out and merges in the clone's work tree).
func (l *lander) Land(ctx context.Context, s store.Stream, branch, head string) (string, string, error) {
	dir, lock, err := l.locked(ctx, s, "refs/heads/"+s.Base, "refs/heads/"+branch)
	if err != nil {
		return "", "", err
	}
	var incident strings.Builder
	sha, err := l.land_internal(ctx, dir, s, branch, head, &incident)
	sha, err = landResult(os.Stderr, sha, err, lock.Close())
	return sha, strings.TrimSpace(incident.String()), err
}

// landResult is a landing's outcome: a merge that succeeded is landed at
// sha whatever the lock's release says (that error is written to w apart);
// a merge that failed carries both errors.
func landResult(w io.Writer, sha string, err, closeErr error) (string, error) {
	if err == nil && closeErr != nil {
		fmt.Fprintf(w, "nova-sprint: landed %s; the clone's lock did not release: %s\n", sha, edge.RedactN(closeErr.Error(), edge.CommandMax))
		return sha, nil
	}
	return sha, errors.Join(err, closeErr)
}

func (l *lander) land_internal(ctx context.Context, dir string, s store.Stream, branch, head string, w io.Writer) (string, error) {
	g := l.clones.git
	tip, ok, err := g.LsRemote(ctx, dir, "refs/heads/"+s.Base)
	if err == nil && !ok {
		err = fmt.Errorf("base branch %s is not on origin", s.Base)
	}
	if err != nil {
		return "", err
	}
	if on, err := g.IsAncestor(ctx, dir, head, tip); err != nil || on {
		return tip, err
	}
	if s.Forge == "" {
		if err := l.noCI_internal(ctx, dir, s, branch, tip, head); err != nil {
			return "", err
		}
		return l.pushBase_internal(ctx, dir, s, tip, head)
	}
	return l.mergePR_internal(ctx, dir, s, branch, head, tip, w)
}

// forgeOf is the forge stream s lands through, as this process acts:
// GitHub as the host's gh login, Forgejo as this seat's token.
func (l *lander) forgeOf(s store.Stream) (forge.Forge, error) {
	if s.Forge == forgejo.Kind {
		if l.forgejo == nil {
			return nil, &verbs.OperationError{Problem: "stream " + s.Name + " names forge forgejo but this process has no forgejo forge", Fix: "take it to the project's own tracker with this line", Exit: 2}
		}
		fg, err := l.forgejo(s.ForgeAPI)
		var miss *forgejo.MissingTokenError
		if errors.As(err, &miss) {
			return nil, &verbs.OperationError{Problem: miss.Error() + ", so nothing was merged", Fix: miss.Fix() + ", then land it again", Exit: 1}
		}
		return fg, err
	}
	if l.forge == nil {
		return nil, &verbs.OperationError{Problem: "stream " + s.Name + " names forge " + s.Forge + " but this process has no forge", Fix: "run the land from a host whose gh is logged in", Exit: 2}
	}
	return l.forge, nil
}

// mergePR_internal merges branch's PR at head on green. On a forge whose
// own outdated check cannot be trusted (forge.BaseMerger: Forgejo's reads a
// count it updates in the background) the head must contain tip, the base
// tip this landing read, and the merge goes through MergeOnto: the base
// read live just before the merge call, and the merge's first parent
// checked. A hand landing runs in its own process, so the run's landings
// onto the same base are not serial with it: a merge of theirs between the
// live read and the merge lands this one off the gated tip, which is said
// on w as an INCIDENT (the head is on the base: landed).
func (l *lander) mergePR_internal(ctx context.Context, dir string, s store.Stream, branch, head, tip string, w io.Writer) (string, error) {
	fg, err := l.forgeOf(s)
	if err != nil {
		return "", err
	}
	bm, onto := fg.(forge.BaseMerger)
	if onto {
		up, err := l.clones.git.IsAncestor(ctx, dir, tip, head)
		if err != nil {
			return "", err
		}
		if !up {
			return "", &verbs.OperationError{Problem: head + " does not contain " + s.Base + "'s tip " + tip + ", so its checks never ran on what the merge would make (Forgejo's own outdated check reads a stale count); nothing was merged",
				Fix: "merge " + s.Base + " into " + branch + ", let its checks pass, then land it again", Exit: 1}
		}
	}
	pr, ok, err := fg.PR(ctx, s.Repo, branch, s.Base)
	if err == nil && !ok {
		pr, err = fg.OpenPR(ctx, s.Repo, branch, s.Base, s.Name+": land "+branch+" by hand", "Landed by hand with nova-sprint land.")
	}
	if err != nil {
		return "", fmt.Errorf("the PR %s -> %s could not be opened or read: %w", branch, s.Base, err)
	}
	if pr.HeadSHA != "" && !strings.EqualFold(pr.HeadSHA, head) {
		return "", &verbs.OperationError{Problem: fmt.Sprintf("PR %s's head is %s, not the card's head %s", pr.URL, pr.HeadSHA, head), Fix: "send the card to fix (its branch moved after the read), or push its branch back to " + head, Exit: 1}
	}
	// the merge is taken only on green, read once at head (git.HandVerdict)
	rollups, err := fg.Checks(ctx, s.Repo, []string{head})
	if err != nil {
		return "", verbs.RefusalOr(err, &verbs.OperationError{Problem: "the checks of " + head + " on " + s.Repo + " could not be read, so nothing was merged: " + edge.RedactN(err.Error(), edge.FailureMax), Fix: "make " + s.Repo + "'s checks readable from this host (gh auth status; for forgejo, its FORGEJO_TOKEN_<HOST>), then land it again", Exit: 2})
	}
	if problem, fix, ok := git.HandVerdict(cmp.Or(pr.URL, fmt.Sprintf("#%d", pr.Number)), head, rollups[head]); !ok {
		return "", &verbs.OperationError{Problem: problem + "; nothing was merged", Fix: fix, Exit: 1}
	}
	var sha string
	if onto {
		sha, err = bm.MergeOnto(ctx, s.Repo, pr.Number, head, s.Base, tip)
	} else {
		sha, err = fg.Merge(ctx, s.Repo, pr.Number, head)
	}
	switch {
	case errors.Is(err, forge.ErrBehind):
		return "", &verbs.OperationError{Problem: s.Base + " moved since " + head + " was gated (or the forge still counts it behind), and the forge refuses to merge a head behind its base; nothing was merged: " + edge.RedactN(err.Error(), edge.FailureMax),
			Fix: "merge " + s.Base + " into " + branch + ", let its checks pass, then land it again", Exit: 1}
	case errors.Is(err, forge.ErrNotYet):
		return "", &verbs.OperationError{Problem: "the forge is still checking whether " + cmp.Or(pr.URL, fmt.Sprintf("#%d", pr.Number)) + " merges; nothing was merged", Fix: "land it again in a minute", Exit: 1}
	case errors.Is(err, forge.ErrMergedOffBase) && edge.IsFullSHA(sha):
		// the head is on the base: landed, and the incident goes to the
		// card's record (w is the landing's incident)
		line := "INCIDENT merge " + sha + " of " + head + " landed off the gated tip " + tip
		if oe := (*forge.OffBaseError)(nil); errors.As(err, &oe) {
			line = oe.Incident()
		}
		fmt.Fprint(w, line)
		return sha, nil
	}
	return sha, err
}

// ciPaths are the CI configuration a repository's tree can carry: a file
// at one of these paths, or under one ending in "/".
var ciPaths = []string{".github/workflows/", ".gitlab-ci.yml", ".circleci/", ".travis.yml", "Jenkinsfile",
	"azure-pipelines.yml", "bitbucket-pipelines.yml", ".buildkite/", ".drone.yml", ".woodpecker.yml", ".woodpecker/",
	"appveyor.yml", ".appveyor.yml", ".gitea/workflows/", ".forgejo/workflows/"}

// noCI_internal refuses a push straight onto base, which reads no check,
// for a repository whose base tip or head carries CI configuration, and
// when either tree cannot be listed (it cannot tell). Its remedy names the
// two ways that land: the forge, when the repository has one, or a merge
// by hand once someone has seen it green, which land then records (a head
// already on base is landed with no push: land_internal).
func (l *lander) noCI_internal(ctx context.Context, dir string, s store.Stream, branch, tip, head string) error {
	byHand := "if the repository has a forge, give it to the stream (nova-sprint stream set " + s.Name + " --forge github; or, on a Forgejo instance, whose Actions run this same .github/workflows/, --forge forgejo --api https://<host>/api/v1) so the landing merges only on green; " +
		"if not, merge " + branch + " onto " + s.Base + " yourself once you have seen it green, push " + s.Base + ", and nova-sprint land <card> --reason \"<why>\" records the head already on " + s.Base
	for _, rev := range []string{tip, head} {
		paths, err := l.clones.git.ListTree(ctx, dir, rev)
		if err != nil {
			return verbs.RefusalOr(err, &verbs.OperationError{Problem: "stream " + s.Name + " names no forge, and nova-sprint cannot tell whether " + s.Repo + " has CI (its tree at " + rev + " could not be listed: " + edge.RedactN(err.Error(), edge.FailureMax) + "), so nothing was pushed onto " + s.Base, Fix: "fix what it names and land it again; or " + byHand, Exit: 2})
		}
		for _, p := range paths {
			for _, c := range ciPaths {
				if p == c || strings.HasSuffix(c, "/") && strings.HasPrefix(p, c) {
					return &verbs.OperationError{Problem: "stream " + s.Name + " names no forge, but " + s.Repo + " has CI (" + p + " at " + rev + "): a push straight onto " + s.Base + " reads no check, so nothing was pushed", Fix: byHand, Exit: 1}
				}
			}
		}
	}
	return nil
}

func (l *lander) pushBase_internal(ctx context.Context, dir string, s store.Stream, tip, head string) (string, error) {
	g := l.clones.git
	merged, err := g.MergeGroup(ctx, dir, tip, []string{head})
	if err != nil {
		return "", err
	}
	if merged.Kind != git.MergeOK {
		return "", &verbs.OperationError{Problem: fmt.Sprintf("head %s does not merge onto %s at %s: %s %s", head, s.Base, tip, merged.Reason, strings.Join(merged.Conflicts, ", ")), Fix: "merge it into " + s.Base + " yourself and push, then land it again (a head on base records at once)", Exit: 1}
	}
	if err := g.Push(ctx, dir, merged.SHA, "refs/heads/"+s.Base, tip); err != nil {
		return "", err
	}
	return merged.SHA, nil
}
