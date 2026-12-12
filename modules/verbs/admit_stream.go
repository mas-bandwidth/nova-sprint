package verbs

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// Admission (intent rule 34, defect 49; CORRECT-USE "Admission"): what can
// be found when a stream, a card or a row is added is found then, each
// refusal naming its one fix, and check re-proves it on demand.

// Forge is the stream's forge as admission proves it, with the host's own
// gh identity (the identity the run does the forge work with): it can act
// on a repository, and a pull request's state.
type Forge interface {
	// CanAct is nil when the identity may push, open and merge pull
	// requests on repo; else a refusal naming its fix.
	CanAct(ctx context.Context, repo string) error
	// RequiredChecks are the names of the status checks the base branch
	// of repo requires to merge (branch protection and rulesets).
	RequiredChecks(ctx context.Context, repo, branch string) ([]string, error)
	// Checks is each sha's check rollup, read by the forge the landing reads
	// them with (forge.Forge.Checks); a sha with no checks has no entry.
	Checks(ctx context.Context, repo string, shas []string) (map[string]forge.CheckRollup, error)
	// Runs is repo's unfinished workflow runs (forge.Forge.Runs): check
	// says how many of them a landing PR's runs wait behind.
	Runs(ctx context.Context, repo string) ([]forge.Run, error)
}

// ForgejoForge is a Forgejo instance as admission proves it, as this
// process's seat: Forge's reads, and the base branch's protection, which
// on Forgejo is the landing's gate (forgejo.GateProblem).
type ForgejoForge interface {
	Forge
	Protection(ctx context.Context, repo, branch string) (forgejo.Protection, bool, error)
	DefaultBranch(ctx context.Context, repo string) (string, error)
}

// forgeOf is stream s's forge as admission reads it: the host's gh
// identity for github, this seat's Forgejo for forgejo (at the stream's
// API), nil for a stream with no forge.
func (e *Engine) forgeOf(s store.Stream) (Forge, error) {
	switch s.Forge {
	case "":
		return nil, nil
	case forgejo.Kind:
		if e.Forgejo == nil {
			return nil, errors.New("the forgejo forge is not configured")
		}
		return e.Forgejo(s.ForgeAPI)
	}
	if e.Forge == nil {
		return nil, errors.New("the forge is not configured")
	}
	return e.Forge, nil
}

// baseRed is a github stream's base tip read by the landing's own rule
// (forge.CheckRed, what makes the landing say "the base itself is red": a
// check completed in failure, other checks still running or not), through
// the forge the landing reads checks with, in one read: the failing checks
// when it is red, none otherwise (pending, no checks, green, a gate fault),
// and an error when the read failed (not red, as the landing reads it). A
// stream with no forge has no checks to read. Nothing is refused on it: the
// cards that make the base green must be admitted too (Rowan, 2026-11-08);
// add and stream add print BASE RED and check a CHECK RED line, because on
// 2026-11-08 171 cards went onto a base red on 155 of 205 jobs unseen and
// none landed for an hour.
func (e *Engine) baseRed(ctx context.Context, s store.Stream, tip string) ([]string, error) {
	fg, err := e.forgeOf(s)
	if err != nil || fg == nil {
		return nil, err
	}
	rollups, err := fg.Checks(ctx, s.Repo, []string{tip})
	if err != nil {
		return nil, err
	}
	if r := rollups[tip]; r.State == forge.CheckRed {
		return r.Failing, nil
	}
	return nil, nil
}

// baseRedLine is add's and stream add's line for stream s at tip: BASE RED
// when the base is red, a WARN when its checks could not be read, else "".
func (e *Engine) baseRedLine(ctx context.Context, s store.Stream, tip string) string {
	failing, err := e.baseRed(ctx, s, tip)
	at := shortSHA(tip)
	switch {
	case err != nil:
		return "WARN stream " + s.Name + ": the checks of " + s.Repo + "'s " + s.Base + " at " + at + " cannot be read (" + oneLine(errText(err)) + "), so it is not known green: " +
			"if it is red, no card of it lands until it is green (" + readerHint(s) + ")"
	case len(failing) > 0:
		return "BASE RED " + s.Repo + " " + s.Base + " at " + at + ": " + steps.RedChecks(failing) + "; cards land only once it is green: make it green first (cards for that are admitted)"
	}
	return ""
}

// admitStream is stream add's admission, and check's of each stream: the
// repository clones at its address and has the base (one ls-remote), the
// card branches sprint/<stream>/<card> are creatable there (git's rules for
// a ref name, and no branch sprint or sprint/<stream> at origin, which git's
// leaf/directory rule makes their parent), and with forge github the host's
// gh identity can act on it. It returns the base tip. The three reads at
// origin are independent and run at once.
func (e *Engine) admitStream(ctx context.Context, s store.Stream, again string) (string, error) {
	if why := cardBranchProblem(s); why != "" {
		return "", refuse("stream "+s.Name+": the card branches sprint/"+s.Name+"/<card> cannot be created: "+why, "name the stream or the base otherwise, then "+again)
	}
	var tip string
	errs := make([]error, 3)
	var wg sync.WaitGroup
	wg.Go(func() { tip, errs[0] = e.baseTip(ctx, s, again) })
	wg.Go(func() { errs[1] = e.noParentBranches(ctx, s, again) })
	wg.Go(func() { errs[2] = e.forgeActs(ctx, s, again) })
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return "", err
		}
	}
	return tip, nil
}

// cardBranchProblem is why sprint/<stream>/<card> cannot be a branch name
// (git check-ref-format, and a base that is its parent), or "".
func cardBranchProblem(s store.Stream) string {
	if why := refNameProblem("sprint/" + s.Name + "/card"); why != "" {
		return why
	}
	if s.Base == "sprint" || s.Base == "sprint/"+s.Name {
		return "the base " + s.Base + " is a branch, so git cannot create a branch under it"
	}
	return ""
}

// refNameProblem is why name breaks git's ref-name rules
// (git check-ref-format), or "".
func refNameProblem(name string) string {
	if name == "@" || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return name + " is not a git ref name (no .., @{, or trailing / or .)"
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return name + " is not a git ref name (a part " + clip(part) + " is empty, starts with . or ends with .lock)"
		}
	}
	if strings.ContainsAny(name, " ~^:?*[\\\x7f") || strings.IndexFunc(name, func(r rune) bool { return r < 0x20 }) >= 0 {
		return name + " is not a git ref name (no space, ~ ^ : ? * [ \\ or control character)"
	}
	return ""
}

// noParentBranches refuses a branch sprint or sprint/<stream> at origin:
// git keeps a branch as a file, so either makes sprint/<stream>/<card>
// uncreatable (the 2026-11-07 dogfood met a base named sprint/<stream>).
func (e *Engine) noParentBranches(ctx context.Context, s store.Stream, again string) error {
	url, err := streamURL(s)
	if err != nil {
		return err
	}
	if e.Origin == nil {
		return broken("the git edge is not configured", "nova-sprint check")
	}
	for _, b := range []string{"sprint", "sprint/" + s.Name} {
		_, ok, err := e.Origin.Tip(ctx, url, b)
		if err != nil {
			return RefusalOr(err, broken("git ls-remote of "+url+" failed ("+errText(err)+")", "make "+url+" readable from this host, then "+again))
		}
		if ok {
			return refuse("branch "+b+" is at "+s.Repo+"'s origin, so git cannot create the card branches sprint/"+s.Name+"/<card> under it",
				"rename or delete branch "+b+" at origin (git push origin --delete "+b+"), then "+again)
		}
	}
	return nil
}

// forgeActs is the stream's forge able to act on its repository: for
// github the host's gh identity; for forgejo this seat's token at the
// stream's API, with write access, and the base protected as the landing's
// gate (required status checks, outdated branches blocked:
// forgejo.GateProblem). A stream with no forge needs none.
func (e *Engine) forgeActs(ctx context.Context, s store.Stream, again string) error {
	switch s.Forge {
	case "":
		return nil
	case forgejo.Kind:
		return e.forgejoActs(ctx, s, again)
	}
	if e.Forge == nil {
		return broken("the forge is not configured", "take it to the project's own tracker with this line")
	}
	if err := e.Forge.CanAct(ctx, s.Repo); err != nil {
		return RefusalOr(err, broken("gh cannot act on "+s.Repo+" ("+errText(err)+")", "gh auth login on this host as an identity with write access to "+s.Repo+", then "+again))
	}
	return nil
}

// forgejoActs is forgeActs for a forgejo stream: the seat's token, its
// write access, and the base's protection, each a refusal naming its fix.
func (e *Engine) forgejoActs(ctx context.Context, s store.Stream, again string) error {
	if e.Forgejo == nil {
		return broken("the forgejo forge is not configured", "take it to the project's own tracker with this line")
	}
	fj, err := e.Forgejo(s.ForgeAPI)
	var miss *forgejo.MissingTokenError
	switch {
	case errors.As(err, &miss):
		return refuse(err.Error(), miss.Fix()+", then "+again)
	case err != nil:
		return RefusalOr(err, refuse(errText(err), "give --api https://<host>/api/v1, then "+again))
	}
	if err := fj.CanAct(ctx, s.Repo); err != nil {
		return RefusalOr(err, refuse(errText(err), "give this seat's Forgejo account write access to "+s.Repo+" (its token with scope write:repository), then "+again))
	}
	p, found, err := fj.Protection(ctx, s.Repo, s.Base)
	if err != nil {
		return RefusalOr(err, refuse(errText(err), "make this seat's Forgejo account an admin of "+s.Repo+" (Forgejo shows branch protections to admins only), then "+again))
	}
	protect := func(branch string) string {
		return "protect " + branch + " in the repository's settings (Branches): enable status checks listing the checks its workflows post, named as the commit's checks show them (\"<workflow> / <job> (<event>)\", e.g. \"ci / test (pull_request)\"), and block merge on outdated branch; then " + again
	}
	if why := forgejo.GateProblem(p, found); why != "" {
		return refuse("stream "+s.Name+"'s base "+s.Base+" on "+s.Repo+" is not gated by Forgejo: "+why+" (Forgejo has no merge queue: its protection is the landing's gate)", protect(s.Base))
	}
	main, promoted, err := e.forgejoPromotion(ctx, fj, s)
	if err != nil {
		return RefusalOr(err, refuse(errText(err), "make "+s.Repo+"'s default branch readable to this seat, then "+again))
	}
	if promoted {
		p, found, err := fj.Protection(ctx, s.Repo, main)
		if err != nil {
			return RefusalOr(err, refuse(errText(err), "make this seat's Forgejo account an admin of "+s.Repo+", then "+again))
		}
		if why := forgejo.GateProblem(p, found); why != "" {
			return refuse("stream "+s.Name+"'s cards are promoted from "+s.Base+" to "+main+" on "+s.Repo+" (it lands on main), and "+main+" is not gated by Forgejo: "+why,
				protect(main)+"; or land the stream on its base (--land base)")
		}
	}
	return nil
}

// forgejoPromotion is the branch a forgejo stream's cards are promoted to
// (the repository's default branch), and whether they are: a stream that
// lands on main with another base.
func (e *Engine) forgejoPromotion(ctx context.Context, fj ForgejoForge, s store.Stream) (string, bool, error) {
	if s.Land == store.StreamLandBase {
		return "", false, nil
	}
	main, err := fj.DefaultBranch(ctx, s.Repo)
	if err != nil {
		return "", false, err
	}
	return main, main != s.Base, nil
}

// forgejoWarnings are WARN lines for a forgejo stream whose base's (or,
// promoted, main's) protection refuses merges the landing makes
// (forgejo.GateWarnings); none for another forge, or when they cannot be
// read (admission said so already).
func (e *Engine) forgejoWarnings(ctx context.Context, s store.Stream) []string {
	if s.Forge != forgejo.Kind || e.Forgejo == nil {
		return nil
	}
	fj, err := e.Forgejo(s.ForgeAPI)
	if err != nil {
		return nil
	}
	branches := []string{s.Base}
	if main, promoted, err := e.forgejoPromotion(ctx, fj, s); err == nil && promoted {
		branches = append(branches, main)
	}
	var out []string
	for _, b := range branches {
		if p, found, err := fj.Protection(ctx, s.Repo, b); err == nil && found {
			for _, w := range forgejo.GateWarnings(p) {
				out = append(out, "WARN stream "+s.Name+": "+b+" on "+s.Repo+": "+w)
			}
		}
	}
	return out
}

// readerHint is who reads stream s's checks, for a message.
func readerHint(s store.Stream) string {
	if s.Forge == forgejo.Kind {
		if name, err := forgejo.TokenEnv(s.ForgeAPI); err == nil {
			return "this process reads them as " + name
		}
		return "this process reads them with its Forgejo token"
	}
	return "gh auth status on this host shows who reads them"
}
