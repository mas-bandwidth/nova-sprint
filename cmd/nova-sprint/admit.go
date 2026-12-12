package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/verbs"
)

// Tree is every file at sha in the address's clone under the state dir
// (fetched first, so a base newer than the clone is there).
func (o *origin) Tree(ctx context.Context, url, sha string) ([]string, error) {
	dir, err := o.fetched(ctx, url)
	if err != nil {
		return nil, err
	}
	return o.git.ListTree(ctx, dir, sha)
}

// File is the text of path at sha in the address's clone (fetched first,
// as Tree is).
func (o *origin) File(ctx context.Context, url, sha, path string) (string, error) {
	dir, err := o.fetched(ctx, url)
	if err != nil {
		return "", err
	}
	return o.git.ShowFile(ctx, dir, sha, path)
}

// Commits is every commit on head not on base at origin nor reachable from
// since, in the address's clone under the state dir, fetched first (the
// head and the base are there): one git log.
func (o *origin) Commits(ctx context.Context, url, head, base, since string) ([]git.Commit, error) {
	dir, err := o.fetched(ctx, url)
	if err != nil {
		return nil, err
	}
	return o.git.Commits(ctx, dir, head, "refs/remotes/origin/"+base, since)
}

// Branches is the branches under prefix at the address: one ls-remote.
func (o *origin) Branches(ctx context.Context, url, prefix string) (map[string]string, error) {
	return o.git.Branches(ctx, url, prefix)
}

// hostForge is GitHub as this host's own gh identity (the identity the run
// does the forge work with), as admission reads it: two cheap reads, and a
// commit's checks through the landing's own forge (land, the forge.Client
// the lander reads checks with), so admission and the landing agree on what
// a red base is.
type hostForge struct {
	exec edge.Exec
	land forge.Forge
}

// Checks is the landing forge's read of each sha's check rollup.
func (f hostForge) Checks(ctx context.Context, repo string, shas []string) (map[string]forge.CheckRollup, error) {
	return f.land.Checks(ctx, repo, shas)
}

// Runs is the landing forge's read of repo's unfinished workflow runs.
func (f hostForge) Runs(ctx context.Context, repo string) ([]forge.Run, error) {
	return f.land.Runs(ctx, repo)
}

// actingPermissions are the repository permissions that may push branches
// and open and merge pull requests.
var actingPermissions = []string{"ADMIN", "MAINTAIN", "WRITE"}

func (f hostForge) gh(ctx context.Context, args ...string) (string, error) {
	argv := append([]string{"gh"}, args...)
	// As the run's forge: the host's login, never a credential in the environment.
	res, err := f.exec.Run(ctx, edge.Cmd{Argv: argv, Env: append(forge.HostEnv(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1"), CleanEnv: true, Timeout: 30 * time.Second})
	if err != nil || !res.OK() {
		return "", edge.Failure(argv, nil, res.ExitCode, res.Stdout, res.Stderr, err)
	}
	return res.Stdout, nil
}

// CanAct reads the identity's permission on repo: gh repo view fails for an
// identity that is not logged in or cannot see the repository, and a read
// or triage permission cannot push, open or merge.
func (f hostForge) CanAct(ctx context.Context, repo string) error {
	out, err := f.gh(ctx, "repo", "view", repo, "--json", "viewerPermission", "--jq", ".viewerPermission")
	if err != nil {
		return verbs.RefusalOr(err, &verbs.OperationError{Problem: edge.RedactN("this host's gh cannot read "+repo+": "+err.Error(), edge.CommandMax),
			Fix: "gh auth login on this host as an identity with write access to " + repo + " (gh auth status shows who it is), then add the stream again", Exit: 1})
	}
	perm := strings.TrimSpace(out)
	for _, p := range actingPermissions {
		if perm == p {
			return nil
		}
	}
	return &verbs.OperationError{Problem: "this host's gh identity has " + orNone(perm) + " permission on " + repo + ", and the landing needs write to push, open and merge",
		Fix: "give the identity gh auth status names write access to " + repo + ", then add the stream again", Exit: 1}
}

// RequiredChecks are the status checks the base branch of repo requires, from
// the two places a repository sets them: the branch's protection and the
// rulesets that apply to it. Both are readable with read access; either
// failing is an error (a half read would hide a requirement).
func (f hostForge) RequiredChecks(ctx context.Context, repo, branch string) ([]string, error) {
	rp, err := forge.RepoPath(repo)
	if err != nil {
		return nil, err
	}
	prot, err := f.gh(ctx, "api", "repos/"+rp+"/branches/"+branch, "--jq", ".protection.required_status_checks.contexts // [] | .[]")
	if err != nil {
		return nil, fmt.Errorf("the protection of %s's %s: %w", repo, branch, err)
	}
	rules, err := f.gh(ctx, "api", "repos/"+rp+"/rules/branches/"+branch, "--jq", `.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[].context`)
	if err != nil {
		return nil, fmt.Errorf("the rulesets of %s's %s: %w", repo, branch, err)
	}
	var out []string
	for _, line := range strings.Split(prot+"\n"+rules, "\n") {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out, nil
}

func orNone(s string) string {
	if s == "" {
		return "no"
	}
	return s
}
