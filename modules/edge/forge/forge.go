// Package forge is the GitHub edge of layer 4 (docs/LAYER-4-EDGES.md).
package forge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type CheckState string
type FaultKind string

const (
	MaxChecksBatch                     = 100
	DefaultTimeout                     = 30 * time.Second
	DefaultRateLimitRestSec            = 60
	CheckGreen              CheckState = "green"
	CheckRed                CheckState = "red"
	CheckPending            CheckState = "pending"
	// CheckAbsent is a commit with no check rollup at all: no workflow has
	// even queued a job for it. Queued and running jobs are pending; a
	// rollup that stays absent means no CI listens to the branch (defect 40).
	// Checks that all completed with none run green (every one skipped or
	// neutral, or none under a SUCCESS rollup) are absent too: no verdict,
	// never green.
	CheckAbsent    CheckState = "absent"
	CheckFault     CheckState = "fault"
	FaultRateLimit FaultKind  = "rate_limit"
	FaultGate      FaultKind  = "gate_fault"
)

var (
	jobRe        = regexp.MustCompile(`/job/(\d+)`)
	failLineRe   = regexp.MustCompile(`(?i)(error|fail|panic)`)
	retryAfterRe = regexp.MustCompile(`(?i)retry-after[:\s]+(\d+)`)
)

type ExecFunc func(ctx context.Context, cmd edge.Cmd) (edge.Result, error)

func (f ExecFunc) Run(ctx context.Context, cmd edge.Cmd) (edge.Result, error) { return f(ctx, cmd) }

// CheckRollup is a commit's checks: State, the failing checks with the
// first one's URL (and each one's, in URLs), and Waiting, some check still
// queued or running (a red or faulted rollup can still be waiting:
// directive 76), Pending of them. A red rollup that is still waiting is no
// verdict yet: the landing reads it as unfinished, never as red (LANDING.md
// "A verdict only from completed checks"). Ran names every check read on
// the commit, in any state. Checks reads every page, so it never sets
// RanPartial; a rollup that has it (one not read in full) may be missing
// from Ran a check that ran, so the landing then never calls a check
// "not run" (LANDING.md, "A red base").
type CheckRollup struct {
	SHA, URL, Reason string
	State            CheckState
	Failing, URLs    []string
	Ran              []string
	Waiting          bool
	RanPartial       bool
	Pending          int
}

// BasePR is the merged PR whose merge commit is a base tip: its number,
// URL and head, and SameTree, whether the head's tree is the tip's tree
// (so a check the PR ran on its head ran on the tip's exact code).
type BasePR struct {
	Number       int
	URL, HeadSHA string
	SameTree     bool
}

// Failure is one completed check of a commit that did not pass, as GitHub
// recorded it: its name, its URL, and Stop, how GitHub says it was stopped
// rather than failing on its own ("" when nothing says so). The landing
// reads only GitHub's own words (StopOf), never a fleet's: a job killed at
// a time limit, by the out-of-memory killer or by anything else that sends
// SIGKILL all read "killed (exit code 137)", and a run cancelled because a
// newer one superseded it reads like one cancelled by hand.
type Failure struct{ Name, URL, Stop string }

// PRInfo is an open PR as gh pr list prints it. Mergeable is GitHub's
// MERGEABLE, CONFLICTING or UNKNOWN (still computing).
type PRInfo struct {
	Number    int
	URL       string `json:"url"`
	State     string `json:"state"`
	HeadRef   string `json:"headRefName"`
	HeadSHA   string `json:"headRefOid"`
	BaseRef   string `json:"baseRefName"`
	Mergeable string `json:"mergeable"`
}

// ErrBehind is a merge the forge refused because the head does not
// contain the base's tip: the base moved after the gate (Forgejo's
// block-on-outdated-branch protection says so; GitHub's merge never
// does). The landing reads it as base_moved and gates again on the new
// tip, never as a refusal for the coordinator (LANDING.md, "A stream on
// Forgejo").
var ErrBehind = errors.New("the head is behind the base: the base moved after the gate")

// ErrNotYet is a merge the forge put off because it is still computing
// whether the pull request merges (Forgejo's "Please try again later"):
// no fact about the head, so the landing asks again (pending).
var ErrNotYet = errors.New("the forge is still checking whether the pull request merges")

// ErrMergedOffBase is a merge that happened, but not onto the base tip the
// head was gated on: something outside this process moved the base between
// the forge's last check and its merge. The head is on the base (landed);
// the run reports it as an incident, since the base now holds a merge its
// CI never saw.
var ErrMergedOffBase = errors.New("the merge landed onto a base tip the gate never saw")

// OffBaseError is a merge that landed onto a base tip the gate never saw
// (Is ErrMergedOffBase): the merge, the base, the merge's first parent
// ("" when it could not be read) and the tip the head was gated on.
type OffBaseError struct {
	Merge, Base, Parent, Gated string
	Cause                      error // why the parent could not be read, if it could not
}

func (e *OffBaseError) Error() string { return ErrMergedOffBase.Error() + ": " + e.Incident() }

// Is makes an OffBaseError an ErrMergedOffBase.
func (e *OffBaseError) Is(target error) bool { return target == ErrMergedOffBase }

// Incident is the line a landing's record carries for it, shas whole.
func (e *OffBaseError) Incident() string {
	if e.Parent == "" {
		return fmt.Sprintf("INCIDENT merge %s on %s could not be checked against the gated tip %s (its parents could not be read: %v)", e.Merge, e.Base, e.Gated, e.Cause)
	}
	return fmt.Sprintf("INCIDENT merge %s landed on %s onto %s, not the gated tip %s: another merge landed between the live read and this merge, so the base holds a merge its CI never saw", e.Merge, e.Base, e.Parent, e.Gated)
}

// BaseMerger is a forge that merges only onto the base tip the gate read
// (Forgejo, whose outdated check reads a stored count a background task
// updates): MergeOnto serialises the merges onto one base in this process,
// reads the base's tip live under that lock and refuses (ErrBehind) unless
// it is baseTip, merges pr at sha, and checks the merge commit's first
// parent is baseTip (ErrMergedOffBase, with the merge's sha, otherwise).
type BaseMerger interface {
	MergeOnto(ctx context.Context, repo string, pr int, sha, base, baseTip string) (string, error)
}

type FaultError struct {
	Kind             FaultKind
	Identity, Reason string
	RetryAfter       int64
}

func (e *FaultError) Error() string {
	return fmt.Sprintf("forge fault (%s) for %s until %d: %s", e.Kind, e.Identity, e.RetryAfter, e.Reason)
}

// Forge is the landing's GitHub (LANDING.md): a PR and its checks, the
// merge by the repository's allowed method at the exact head CI passed, and
// the first failing lines of a red check for the coordinator's judgement.
type Forge interface {
	PR(ctx context.Context, repo, head, base string) (PRInfo, bool, error)
	OpenPR(ctx context.Context, repo, head, base, title, body string) (PRInfo, error)
	Checks(ctx context.Context, repo string, shas []string) (map[string]CheckRollup, error)
	// Merge merges PR pr only while its head is sha, and returns the merge
	// commit base now has.
	Merge(ctx context.Context, repo string, pr int, sha string) (string, error)
	FailedLines(ctx context.Context, repo, url string) ([]string, error)
	// Failures is every completed check of sha that did not pass, each
	// with how GitHub says it was stopped, if it was: one read, made only
	// once sha's checks have all completed.
	Failures(ctx context.Context, repo, sha string) ([]Failure, error)
	// BasePR is the merged PR whose merge commit is sha, if there is one:
	// how the landing reads a base tip's checks that run only on PRs
	// (LANDING.md, "A red base").
	BasePR(ctx context.Context, repo, sha string) (BasePR, bool, error)
	// Runs is the repo's unfinished workflow runs (the newest RunsPage
	// queued and the newest RunsPage in progress); CancelRun cancels one.
	// The landing cancels the runs that gate no landing, so its own CI is
	// never queued behind them (LANDING.md, "The landing's CI comes first").
	Runs(ctx context.Context, repo string) ([]Run, error)
	// RunsAt is every run of branch at sha, finished or not, in one read:
	// whether a kept gate's CI has started (git.queuedOnly_internal).
	RunsAt(ctx context.Context, repo, branch, sha string) ([]Run, error)
	CancelRun(ctx context.Context, repo string, id int64) error
	RerunFailed(ctx context.Context, repo string, id int64) error
}

// Identity is who the forge acts as: the host's own gh login (the run on
// the coordinator's host, deliberately: the one identity that can act on
// every stream repository, intent rule 32), unless Token is set, an
// optional override that gh gets as GH_TOKEN. Name is for the refusals: it
// names the choice (HostLogin or TokenEnv), never a login it expects.
type Identity struct{ Name, Token string }

// HostLogin names the host identity in messages.
const HostLogin = "this host's gh login"

// credentialEnv lists the environment that would make gh act as someone
// other than the identity chosen: the host's login is gh's own config
// under the user's home, so none of these may reach it (directive 59: a
// GH_CONFIG_DIR in the environment defeated the host identity).
var credentialEnv = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_CONFIG_DIR"}

// HostEnv is the process's environment without any GitHub credential of
// its own, so gh run in it acts as the host's own login.
func HostEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(credentialEnv, k)
	})
}

// Unset is credentialEnv as env(1)'s -u arguments: a command run through
// env with them sees no GitHub credential of the process.
func Unset() []string {
	var out []string
	for _, k := range credentialEnv {
		out = append(out, "-u", k)
	}
	return out
}

// TokenEnv is the optional override's environment variable: when it is set
// in nova-sprint's process, the forge and git act as that token instead of
// the host's gh login.
const TokenEnv = "GH_GATE_TOKEN"

type Config struct {
	Identity Identity
	Binary   string
	Exec     edge.Exec
	Timeout  time.Duration
	Now      func() int64
	Sleep    func(context.Context, time.Duration) error
}
type Client struct {
	cfg      Config
	mu       sync.Mutex
	restTill map[string]int64  // bucket (BucketGraphQL, BucketCore) -> rested until
	methods  map[string]string // repo -> the merge method it allows
}

// The two rate-limit buckets GitHub keeps per identity: GraphQL (gh api
// graphql, and gh pr and gh repo, which call it) and REST (core: gh run, gh
// api on a REST path). A limit on one rests only that one.
const (
	BucketGraphQL = "graphql"
	BucketCore    = "core"
)

func New(cfg Config) *Client { return NewClient(cfg.Exec, cfg) }
func NewClient(ex edge.Exec, cfg Config) *Client {
	cfg.Binary = cmp.Or(cfg.Binary, "gh")
	cfg.Exec = cmp.Or[edge.Exec](ex, cmp.Or[edge.Exec](cfg.Exec, edge.NewOSExec()))
	cfg.Timeout = cmp.Or(cfg.Timeout, DefaultTimeout)
	if cfg.Now == nil {
		cfg.Now = func() int64 { return time.Now().Unix() }
	}
	if cfg.Sleep == nil {
		cfg.Sleep = defaultSleep_internal
	}
	return &Client{cfg: cfg, methods: map[string]string{}, restTill: map[string]int64{}}
}

func defaultSleep_internal(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// RestedUntil is the latest time either bucket rests until.
func (c *Client) RestedUntil() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(c.restTill[BucketGraphQL], c.restTill[BucketCore])
}

// bucket_internal is the rate-limit bucket a gh call spends: REST for gh
// run and gh api on a REST path, GraphQL for gh api graphql and the rest
// (gh pr and gh repo call GraphQL).
func bucket_internal(argv []string) string {
	switch {
	case len(argv) > 0 && argv[0] == "run":
		return BucketCore
	case len(argv) > 1 && argv[0] == "api" && argv[1] != "graphql":
		return BucketCore
	}
	return BucketGraphQL
}

// env_internal is gh's environment: the process's without any GitHub
// credential of its own (HostEnv: the host's gh login), with GH_TOKEN set
// to the override when there is one.
func (c *Client) env_internal() []string {
	env := append(HostEnv(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	if c.cfg.Identity.Token != "" {
		env = append(env, "GH_TOKEN="+c.cfg.Identity.Token)
	}
	return env
}

// resting_internal refuses a call while its bucket rests after GitHub
// rate-limited it (rest_internal sets restTill).
func (c *Client) resting_internal(bucket string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if till := c.restTill[bucket]; c.cfg.Now() < till {
		return &FaultError{Kind: FaultRateLimit, Identity: c.cfg.Identity.Name, RetryAfter: till, Reason: "identity is resting after GitHub rate limit (" + bucket + ")"}
	}
	return nil
}
func (c *Client) runGH_internal(ctx context.Context, argv ...string) (string, string, error) {
	return c.runGHBytes_internal(ctx, 0, argv...)
}

// runGHBytes_internal is runGH_internal with stdout capped at maxBytes (0:
// edge.DefaultMaxBytes).
func (c *Client) runGHBytes_internal(ctx context.Context, maxBytes int, argv ...string) (string, string, error) {
	bucket := bucket_internal(argv)
	if err := c.resting_internal(bucket); err != nil {
		return "", "", err
	}
	cmd := edge.Cmd{Argv: append([]string{c.cfg.Binary}, argv...), Env: c.env_internal(), CleanEnv: true, Timeout: c.cfg.Timeout, MaxBytes: maxBytes}
	res, err := c.cfg.Exec.Run(ctx, cmd)
	if err == nil && res.OK() {
		return res.Stdout, res.Stderr, nil
	}
	// The failure names none of the environment (it may hold a token).
	failed := edge.Failure(cmd.Argv, nil, res.ExitCode, res.Stdout, res.Stderr, err)
	if retrySec, ok := detectRateLimit_internal(res.Stderr); ok {
		till := c.rest_internal(ctx, bucket, retrySec)
		return res.Stdout, res.Stderr, &FaultError{Kind: FaultRateLimit, Identity: c.cfg.Identity.Name, RetryAfter: till, Reason: failed.Error()}
	}
	return res.Stdout, res.Stderr, failed
}

// rest_internal rests bucket after a rate limit and returns until when:
// retrySec when GitHub said (Retry-After, a secondary limit), else until
// the bucket's reset as gh api rate_limit reads it (gh's message for a
// primary limit carries no time) when its remaining is 0, else
// DefaultRateLimitRestSec (a limit the reset does not explain, or a read
// that failed). The rate_limit read is one call, made outside the rest and
// never classified itself, so it cannot loop.
func (c *Client) rest_internal(ctx context.Context, bucket string, retrySec int64) int64 {
	now := c.cfg.Now()
	till := now + retrySec
	if retrySec == 0 {
		till = now + DefaultRateLimitRestSec
		if reset, ok := c.reset_internal(ctx, bucket); ok && reset > now {
			till = reset
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restTill[bucket] = till
	return till
}

// reset_internal is bucket's reset time from gh api rate_limit, when its
// remaining is 0.
func (c *Client) reset_internal(ctx context.Context, bucket string) (int64, bool) {
	cmd := edge.Cmd{Argv: []string{c.cfg.Binary, "api", "rate_limit"}, Env: c.env_internal(), CleanEnv: true, Timeout: c.cfg.Timeout}
	res, err := c.cfg.Exec.Run(ctx, cmd)
	if err != nil || !res.OK() {
		return 0, false
	}
	var v struct {
		Resources map[string]struct{ Remaining, Reset int64 }
	}
	if json.Unmarshal([]byte(res.Stdout), &v) != nil {
		return 0, false
	}
	r, ok := v.Resources[bucket]
	return r.Reset, ok && r.Remaining == 0 && r.Reset > 0
}

// detectRateLimit_internal is whether stderr is a GitHub rate limit, and the
// seconds GitHub said to wait (0: it did not say).
func detectRateLimit_internal(s string) (int64, bool) {
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "http 429") && !strings.Contains(lower, "status 429") &&
		!strings.Contains(lower, "rate limit") && !strings.Contains(lower, "secondary rate limit") &&
		!(strings.Contains(lower, "http 403") && strings.Contains(lower, "limit")) {
		return 0, false
	}
	if m := retryAfterRe.FindStringSubmatch(s); len(m) == 2 {
		if sec, err := strconv.ParseInt(m[1], 10, 64); err == nil && sec > 0 {
			return sec, true
		}
	}
	return 0, true
}
func (c *Client) PR(ctx context.Context, repo, head, base string) (PRInfo, bool, error) {
	if repo == "" || head == "" || base == "" {
		return PRInfo{}, false, fmt.Errorf("forge refused: PR lookup requires repo, head, and base")
	}
	stdout, _, err := c.runGH_internal(ctx, "pr", "list", "--repo", repo, "--head", head, "--base", base, "--state", "open", "--json", "number,url,headRefName,headRefOid,baseRefName,state,mergeable")
	if err != nil {
		return PRInfo{}, false, err
	}
	var prs []PRInfo
	if err := json.Unmarshal([]byte(stdout), &prs); err != nil {
		return PRInfo{}, false, fmt.Errorf("forge: decode gh pr list --json: %s", edge.ParseFailure(err, []byte(stdout)))
	}
	if len(prs) == 0 {
		return PRInfo{}, false, nil
	}
	return prs[0], true, nil
}
func (c *Client) OpenPR(ctx context.Context, repo, head, base, title, body string) (PRInfo, error) {
	if repo == "" || head == "" || base == "" || title == "" {
		return PRInfo{}, fmt.Errorf("forge refused: OpenPR requires repo, head, base, and title")
	}
	if _, _, err := c.runGH_internal(ctx, "pr", "create", "--repo", repo, "--head", head, "--base", base, "--title", title, "--body", body); err != nil {
		return PRInfo{}, err
	}
	pr, ok, err := c.PR(ctx, repo, head, base)
	if err != nil {
		return PRInfo{}, fmt.Errorf("forge: opened PR for %s -> %s on %s but could not find it: %w", head, base, repo, err)
	}
	if !ok {
		return PRInfo{}, fmt.Errorf("forge: opened PR for %s -> %s on %s but gh pr list shows no open PR for it", head, base, repo)
	}
	return pr, nil
}
func (c *Client) Checks(ctx context.Context, repo string, shas []string) (map[string]CheckRollup, error) {
	if len(shas) > MaxChecksBatch {
		return nil, fmt.Errorf("forge refused: Checks batch size %d exceeds %d SHAs: split into batches of at most %d", len(shas), MaxChecksBatch, MaxChecksBatch)
	}
	path, err := RepoPath(repo)
	if err != nil {
		return nil, err
	}
	owner, name, ok := strings.Cut(path, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("forge refused: invalid repository %q: expected org/repo", repo)
	}
	for _, sha := range shas {
		if !edge.IsFullSHA(sha) {
			return nil, fmt.Errorf("forge refused: invalid SHA %q: pass a 40-character hex commit SHA", sha)
		}
	}
	if len(shas) == 0 {
		return map[string]CheckRollup{}, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "query { repository(owner: %q, name: %q) {", owner, name)
	for i, sha := range shas {
		fmt.Fprintf(&b, ` c%d: object(oid: %q) { ... on Commit { oid statusCheckRollup { state contexts(first: 100) { pageInfo { hasNextPage endCursor } nodes { __typename ... on CheckRun { name status conclusion detailsUrl } ... on StatusContext { context state targetUrl } } } } } }`, i, sha)
	}
	b.WriteString(" } }")
	stdout, _, err := c.runGH_internal(ctx, "api", "graphql", "-f", "query="+b.String())
	if err != nil {
		return nil, err
	}
	return c.parseChecksGraphQL_internal(ctx, owner, name, stdout, shas)
}

type gqlNode struct {
	Typename                                             string `json:"__typename"`
	Name, Status, Conclusion, DetailsURL, Context, State string
	TargetURL                                            string
}
type gqlPageInfo struct {
	HasNextPage bool
	EndCursor   string
}
type gqlContexts struct {
	PageInfo gqlPageInfo
	Nodes    []gqlNode
}
type gqlChecksEnvelope struct {
	Data struct {
		Repository map[string]*struct {
			OID               string
			StatusCheckRollup *struct {
				State    string
				Contexts gqlContexts
			}
		}
	}
}

func (c *Client) parseChecksGraphQL_internal(ctx context.Context, owner, name, raw string, shas []string) (map[string]CheckRollup, error) {
	var env gqlChecksEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return nil, fmt.Errorf("forge: decode gh api graphql checks: %s", edge.ParseFailure(err, []byte(raw)))
	}
	out := make(map[string]CheckRollup, len(shas))
	for i, sha := range shas {
		commit := env.Data.Repository[fmt.Sprintf("c%d", i)]
		if commit == nil || commit.StatusCheckRollup == nil {
			out[sha] = CheckRollup{SHA: sha, State: CheckAbsent, Reason: "no check has been reported for this commit"}
			continue
		}
		if commit.OID != "" && !strings.EqualFold(commit.OID, sha) {
			out[sha] = CheckRollup{SHA: sha, State: CheckFault, Reason: fmt.Sprintf("graphql returned oid %s for requested sha %s", commit.OID, sha)}
			continue
		}
		// Every page is read whenever there is a next one. GitHub's per-state
		// counts never stand in for the pages: a not-verified check concludes
		// SUCCESS and is counted green, so only reading it by name keeps it
		// from being read as green.
		nodes, pi := commit.StatusCheckRollup.Contexts.Nodes, commit.StatusCheckRollup.Contexts.PageInfo
		for pi.HasNextPage {
			if pi.EndCursor == "" {
				return nil, fmt.Errorf("forge: checks of %s: GitHub says there is a next page but gave no cursor: not every check could be read", sha)
			}
			more, nextPI, err := c.fetchMoreContexts_internal(ctx, owner, name, sha, pi.EndCursor)
			if err != nil {
				return nil, err
			}
			nodes, pi = append(nodes, more...), nextPI
		}
		out[sha] = classifyRollup_internal(sha, commit.StatusCheckRollup.State, nodes)
	}
	return out, nil
}
func (c *Client) fetchMoreContexts_internal(ctx context.Context, owner, name, sha, cursor string) ([]gqlNode, gqlPageInfo, error) {
	q := fmt.Sprintf(`query { repository(owner: %q, name: %q) { c0: object(oid: %q) { ... on Commit { oid statusCheckRollup { state contexts(first: 100, after: %q) { pageInfo { hasNextPage endCursor } nodes { __typename ... on CheckRun { name status conclusion detailsUrl } ... on StatusContext { context state targetUrl } } } } } } } }`, owner, name, sha, cursor)
	stdout, _, err := c.runGH_internal(ctx, "api", "graphql", "-f", "query="+q)
	if err != nil {
		return nil, gqlPageInfo{}, err
	}
	var env gqlChecksEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		return nil, gqlPageInfo{}, fmt.Errorf("forge: decode gh api graphql check contexts after %s: %s", cursor, edge.ParseFailure(err, []byte(stdout)))
	}
	if commit := env.Data.Repository["c0"]; commit != nil && commit.StatusCheckRollup != nil {
		return commit.StatusCheckRollup.Contexts.Nodes, commit.StatusCheckRollup.Contexts.PageInfo, nil
	}
	return nil, gqlPageInfo{}, fmt.Errorf("forge: checks of %s after %s: GitHub gave no page: not every check could be read", sha, cursor)
}
func classifyNode_internal(n gqlNode) (CheckState, string, string) {
	if n.Typename == "StatusContext" || (n.Context != "" && n.Name == "") {
		switch strings.ToUpper(n.State) {
		case "SUCCESS":
			return CheckGreen, n.Context, n.TargetURL
		case "PENDING", "EXPECTED":
			return CheckPending, n.Context, n.TargetURL
		case "ERROR":
			return CheckFault, n.Context, n.TargetURL
		default:
			return CheckRed, n.Context, n.TargetURL
		}
	}
	if !strings.EqualFold(n.Status, "COMPLETED") {
		return CheckPending, n.Name, n.DetailsURL
	}
	switch strings.ToUpper(n.Conclusion) {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		if _, ok := NotVerified(n.Name); ok { // green, but its legs did not all finish: no verdict, run again
			return CheckFault, n.Name, n.DetailsURL
		}
		return CheckGreen, n.Name, n.DetailsURL
	case "FAILURE":
		return CheckRed, n.Name, n.DetailsURL
	case "CANCELLED", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED", "STALE":
		return CheckFault, n.Name, n.DetailsURL
	default:
		return CheckPending, n.Name, n.DetailsURL
	}
}
func classifyRollup_internal(sha, rollupState string, nodes []gqlNode) CheckRollup {
	r := classifyStates_internal(sha, rollupState, nodes)
	for _, n := range nodes {
		if _, name, _ := classifyNode_internal(n); name != "" && !slices.Contains(r.Ran, name) {
			r.Ran = append(r.Ran, name)
		}
	}
	return r
}

func classifyStates_internal(sha, rollupState string, nodes []gqlNode) CheckRollup {
	var failing, faulted, redURLs, running []string
	var firstRedURL, firstFaultURL string
	pending, ran := 0, false
	for _, n := range nodes {
		st, name, url := classifyNode_internal(n)
		switch st {
		case CheckPending:
			pending++
			if name != "" {
				running = append(running, name)
			}
		case CheckGreen:
			ran = ran || !strings.EqualFold(n.Conclusion, "SKIPPED") && !strings.EqualFold(n.Conclusion, "NEUTRAL")
		case CheckRed:
			failing, firstRedURL, redURLs = append(failing, name), cmp.Or(firstRedURL, url), append(redURLs, url)
		case CheckFault:
			faulted, firstFaultURL = append(faulted, name), cmp.Or(firstFaultURL, url)
		}
	}
	switch {
	case len(faulted) > 0 && len(failing) == 0:
		return CheckRollup{SHA: sha, State: CheckFault, Failing: faulted, URL: firstFaultURL, Waiting: pending > 0, Pending: pending, Reason: "gate did not run: " + strings.Join(faulted, ", ")}
	case len(failing) > 0:
		return CheckRollup{SHA: sha, State: CheckRed, Failing: failing, URL: firstRedURL, URLs: redURLs, Waiting: pending > 0, Pending: pending, Reason: "CI red: " + strings.Join(failing, ", ")}
	case strings.EqualFold(rollupState, "FAILURE") || strings.EqualFold(rollupState, "ERROR"):
		return CheckRollup{SHA: sha, State: CheckRed, Failing: []string{"statusCheckRollup"}, Reason: "statusCheckRollup state " + rollupState}
	case pending > 0 || strings.EqualFold(rollupState, "PENDING") || strings.EqualFold(rollupState, "EXPECTED") || len(nodes) == 0:
		if strings.EqualFold(rollupState, "SUCCESS") && len(nodes) == 0 {
			return CheckRollup{SHA: sha, State: CheckAbsent, Reason: "no check ran green: GitHub reports SUCCESS with no check at all, which is no verdict"}
		}
		return CheckRollup{SHA: sha, State: CheckPending, Pending: pending, Reason: strings.TrimSuffix("checks in progress: "+strings.Join(running, ", "), ": ")}
	case !ran: // skipped (or neutral) alone ran nothing: no verdict, never green
		return CheckRollup{SHA: sha, State: CheckAbsent, Reason: "no check ran green: every check was skipped or neutral, which is no verdict"}
	default:
		return CheckRollup{SHA: sha, State: CheckGreen}
	}
}

// Merge merges PR pr by the repository's allowed method (merge commit,
// then squash, then rebase, the first it allows), refused by GitHub unless
// the PR's head is still sha (--match-head-commit), and returns the merge
// commit GitHub recorded. A PR left open (a merge queue took it) is a
// refusal: the landing records only a merge it saw.
const (
	mergeUnknownTries   = 3
	mergeUnknownBackoff = 2 * time.Second
)

func (c *Client) Merge(ctx context.Context, repo string, pr int, sha string) (string, error) {
	if pr <= 0 || !edge.IsFullSHA(sha) || repo == "" {
		return "", fmt.Errorf("forge refused: Merge requires a repo, pr > 0 and a 40-hex sha")
	}
	method, err := c.method_internal(ctx, repo)
	if err != nil {
		return "", err
	}
	n := strconv.Itoa(pr)
	for attempt := 0; ; attempt++ {
		_, stderr, err := c.runGH_internal(ctx, "pr", "merge", n, "--repo", repo, "--"+method, "--match-head-commit", sha)
		if err == nil {
			break
		}
		if attempt < mergeUnknownTries && strings.Contains(strings.ToLower(stderr), "is not mergeable") && c.mergeableUnknown_internal(ctx, repo, n) {
			if serr := c.cfg.Sleep(ctx, mergeUnknownBackoff); serr != nil {
				return "", serr
			}
			continue
		}
		return "", err
	}
	stdout, _, err := c.runGH_internal(ctx, "pr", "view", n, "--repo", repo, "--json", "state,mergeCommit")
	if err != nil {
		return "", fmt.Errorf("forge: merged PR #%d on %s but could not read its merge commit: %w", pr, repo, err)
	}
	var v struct {
		State       string `json:"state"`
		MergeCommit *struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		return "", fmt.Errorf("forge: decode gh pr view --json state,mergeCommit: %s", edge.ParseFailure(err, []byte(stdout)))
	}
	if v.State != "MERGED" || v.MergeCommit == nil || !edge.IsFullSHA(v.MergeCommit.OID) {
		return "", fmt.Errorf("forge: gh pr merge %d on %s returned, but the PR is %s with no merge commit (a merge queue or an auto-merge holds it)", pr, repo, cmp.Or(v.State, "in no state"))
	}
	return strings.ToLower(v.MergeCommit.OID), nil
}

func (c *Client) mergeableUnknown_internal(ctx context.Context, repo, pr string) bool {
	stdout, _, err := c.runGH_internal(ctx, "pr", "view", pr, "--repo", repo, "--json", "mergeable")
	if err != nil {
		return false
	}
	var v struct {
		Mergeable string `json:"mergeable"`
	}
	return json.Unmarshal([]byte(stdout), &v) == nil && strings.EqualFold(v.Mergeable, "UNKNOWN")
}

// method_internal is the first merge method repo allows, read once per repo.
func (c *Client) method_internal(ctx context.Context, repo string) (string, error) {
	c.mu.Lock()
	m, ok := c.methods[repo]
	c.mu.Unlock()
	if ok {
		return m, nil
	}
	stdout, _, err := c.runGH_internal(ctx, "repo", "view", repo, "--json", "mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed")
	if err != nil {
		return "", err
	}
	var v struct{ MergeCommitAllowed, SquashMergeAllowed, RebaseMergeAllowed bool }
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		return "", fmt.Errorf("forge: decode gh repo view --json merge methods: %s", edge.ParseFailure(err, []byte(stdout)))
	}
	switch {
	case v.MergeCommitAllowed:
		m = "merge"
	case v.SquashMergeAllowed:
		m = "squash"
	case v.RebaseMergeAllowed:
		m = "rebase"
	default:
		return "", fmt.Errorf("forge refused: %s allows no merge method (merge commit, squash and rebase are all off)", repo)
	}
	c.mu.Lock()
	c.methods[repo] = m
	c.mu.Unlock()
	return m, nil
}

// FailedLines is the first failing lines of the GitHub Actions job a red
// check's url names (gh run view --job <id> --log-failed): the first five
// lines that say error, fail or panic, else the last five. A url that names
// no job has no lines to read.
func (c *Client) FailedLines(ctx context.Context, repo, url string) ([]string, error) {
	m := jobRe.FindStringSubmatch(url)
	if m == nil {
		return nil, fmt.Errorf("forge: %s names no Actions job, so its log cannot be read", cmp.Or(url, "the check's url"))
	}
	stdout, _, err := c.runGH_internal(ctx, "run", "view", "--repo", repo, "--job", m[1], "--log-failed")
	if err != nil {
		return nil, err
	}
	return FirstFailing(stdout, 5), nil
}

// notVerifiedMark opens the marker a check puts in its own title when the
// legs it stands for did not all finish: nexus's -everywhere checks
// (.github/everywhere.py), as "app-ui-kit-everywhere (not verified: 1 timed
// out at 2m, 2 did not run)". A timeout is never a failure, so such a check
// ends green; it is no verdict about the code either.
const notVerifiedMark = " (not verified: "

// NotVerified is whether a check's name carries the not-verified marker,
// and the marker's words ("not verified: 2 did not run"). A check so named
// is never read as passed and never as red: it is stopped, to be run again.
func NotVerified(name string) (string, bool) {
	i := strings.LastIndex(name, notVerifiedMark)
	if i < 0 || !strings.HasSuffix(name, ")") {
		return "", false
	}
	return name[i+2 : len(name)-1], true
}

// stopLines are GitHub's own words for a job stopped rather than failed,
// as its failure annotations say them, and what the landing calls each.
// Exit codes 137 and 143 are the runner's report of a step killed by
// SIGKILL and SIGTERM: a time-limit killer, the out-of-memory killer and a
// kill by hand all say the same.
var stopLines = []struct {
	re   *regexp.Regexp
	stop string
}{
	{regexp.MustCompile(`exit code 137\b`), "killed (exit code 137)"},
	{regexp.MustCompile(`exit code 143\b`), "terminated (exit code 143)"},
	{regexp.MustCompile(`(?i)exceeded the maximum execution time`), "timed out (the job's time limit)"},
	{regexp.MustCompile(`(?i)has timed out after`), "timed out (a step's time limit)"},
	{regexp.MustCompile(`(?i)the (operation|run) was cancel+ed`), "cancelled"},
}

// StopOf is how GitHub says a completed check that did not pass was
// stopped: its conclusion CANCELLED or TIMED_OUT, or one of stopLines when
// that line is its one failure annotation; "" when it failed on its own.
// Any step can write a stop line (::error::, a problem matcher), so a check
// with any other failure annotation failed: a test that fails and then
// hangs to a kill is red, never "killed".
func StopOf(conclusion string, failureAnnotations []string) string {
	switch strings.ToUpper(conclusion) {
	case "CANCELLED":
		return "cancelled"
	case "TIMED_OUT":
		return "timed out"
	}
	if len(failureAnnotations) != 1 {
		return ""
	}
	for _, l := range stopLines {
		if l.re.MatchString(failureAnnotations[0]) {
			return l.stop
		}
	}
	return ""
}

type gqlFailNode struct {
	gqlNode
	Annotations struct {
		Nodes []struct{ Message, AnnotationLevel string }
	}
}

// Failures reads sha's completed checks that did not pass with their
// failure annotations (one gh api graphql call per 100 checks) and says
// how each was stopped, if GitHub says it was (StopOf).
func (c *Client) Failures(ctx context.Context, repo, sha string) ([]Failure, error) {
	path, err := RepoPath(repo)
	if err != nil {
		return nil, err
	}
	owner, name, ok := strings.Cut(path, "/")
	if !ok || !edge.IsFullSHA(sha) {
		return nil, fmt.Errorf("forge refused: Failures requires an org/repo and a 40-hex sha")
	}
	var out []Failure
	after := ""
	for {
		page := ""
		if after != "" {
			page = fmt.Sprintf(", after: %q", after)
		}
		q := fmt.Sprintf(`query { repository(owner: %q, name: %q) { c0: object(oid: %q) { ... on Commit { statusCheckRollup { contexts(first: 100%s) { pageInfo { hasNextPage endCursor } nodes { __typename ... on CheckRun { name status conclusion detailsUrl annotations(first: 10) { nodes { message annotationLevel } } } ... on StatusContext { context state targetUrl } } } } } } } }`, owner, name, sha, page)
		stdout, _, err := c.runGH_internal(ctx, "api", "graphql", "-f", "query="+q)
		if err != nil {
			return nil, err
		}
		var env struct {
			Data struct {
				Repository map[string]*struct {
					StatusCheckRollup *struct {
						Contexts struct {
							PageInfo gqlPageInfo
							Nodes    []gqlFailNode
						}
					}
				}
			}
		}
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			return nil, fmt.Errorf("forge: decode gh api graphql failures: %s", edge.ParseFailure(err, []byte(stdout)))
		}
		commit := env.Data.Repository["c0"]
		if commit == nil || commit.StatusCheckRollup == nil {
			return out, nil
		}
		for _, n := range commit.StatusCheckRollup.Contexts.Nodes {
			st, nm, url := classifyNode_internal(n.gqlNode)
			if st != CheckRed && st != CheckFault {
				continue
			}
			var msgs []string
			for _, a := range n.Annotations.Nodes {
				if strings.EqualFold(a.AnnotationLevel, "FAILURE") {
					msgs = append(msgs, a.Message)
				}
			}
			stop := StopOf(n.Conclusion, msgs)
			if words, ok := NotVerified(nm); ok && st == CheckFault {
				stop = words
			}
			out = append(out, Failure{Name: nm, URL: url, Stop: stop})
		}
		pi := commit.StatusCheckRollup.Contexts.PageInfo
		if !pi.HasNextPage || pi.EndCursor == "" {
			return out, nil
		}
		after = pi.EndCursor
	}
}

// BasePR is the merged PR whose merge commit is sha (one gh api graphql
// call): of the PRs GitHub associates with sha, the one merged with sha as
// its merge commit, with whether its head's tree is sha's tree. None is
// (BasePR{}, false, nil): sha was pushed, not merged from a PR.
func (c *Client) BasePR(ctx context.Context, repo, sha string) (BasePR, bool, error) {
	path, err := RepoPath(repo)
	if err != nil {
		return BasePR{}, false, err
	}
	owner, name, ok := strings.Cut(path, "/")
	if !ok || !edge.IsFullSHA(sha) {
		return BasePR{}, false, fmt.Errorf("forge refused: BasePR requires an org/repo and a 40-hex sha")
	}
	q := fmt.Sprintf(`query { repository(owner: %q, name: %q) { c0: object(oid: %q) { ... on Commit { oid tree { oid } associatedPullRequests(first: 10) { nodes { number url merged headRefOid mergeCommit { oid } commits(last: 1) { nodes { commit { oid tree { oid } } } } } } } } } }`, owner, name, sha)
	stdout, _, err := c.runGH_internal(ctx, "api", "graphql", "-f", "query="+q)
	if err != nil {
		return BasePR{}, false, err
	}
	return parseBasePR_internal(stdout, sha)
}

type gqlOID struct{ OID string }

// parseBasePR_internal is BasePR's answer from gh's output.
func parseBasePR_internal(raw, sha string) (BasePR, bool, error) {
	var env struct {
		Data struct {
			Repository map[string]*struct {
				OID                    string
				Tree                   gqlOID
				AssociatedPullRequests struct {
					Nodes []struct {
						Number      int
						URL         string
						Merged      bool
						HeadRefOid  string
						MergeCommit *gqlOID
						Commits     struct {
							Nodes []struct {
								Commit struct {
									OID  string
									Tree gqlOID
								}
							}
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return BasePR{}, false, fmt.Errorf("forge: decode gh api graphql base PR: %s", edge.ParseFailure(err, []byte(raw)))
	}
	commit := env.Data.Repository["c0"]
	if commit == nil {
		return BasePR{}, false, nil
	}
	for _, pr := range commit.AssociatedPullRequests.Nodes {
		if !pr.Merged || pr.MergeCommit == nil || !strings.EqualFold(pr.MergeCommit.OID, sha) || !edge.IsFullSHA(pr.HeadRefOid) {
			continue
		}
		out := BasePR{Number: pr.Number, URL: pr.URL, HeadSHA: strings.ToLower(pr.HeadRefOid)}
		if n := pr.Commits.Nodes; len(n) == 1 && strings.EqualFold(n[0].Commit.OID, pr.HeadRefOid) {
			out.SameTree = commit.Tree.OID != "" && strings.EqualFold(n[0].Commit.Tree.OID, commit.Tree.OID)
		}
		return out, true, nil
	}
	return BasePR{}, false, nil
}

// FirstFailing is the first n lines of log that say error, fail or panic,
// else its last n lines, each trimmed.
func FirstFailing(log string, n int) []string {
	var all, hits []string
	for _, l := range strings.Split(log, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		all = append(all, l)
		if len(hits) < n && failLineRe.MatchString(l) {
			hits = append(hits, l)
		}
	}
	if len(hits) > 0 {
		return hits
	}
	return all[max(0, len(all)-n):]
}

// RepoPath is the <owner>/<repo> a forge API path names repo by. A stream
// may keep its repository as a clone URL (https://github.com/<owner>/<repo>.git,
// ssh://git@github.com/..., or git@github.com:<owner>/<repo>.git); pasted
// into repos/<r> that is no path at all. A URL of any host but github.com
// is refused, naming it: its owner/repo is not github.com's. An owner/repo
// is returned as it is, and so is anything that names no host (a local path).
func RepoPath(repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	host, path := "", ""
	if _, rest, ok := strings.Cut(repo, "://"); ok {
		host, path, _ = strings.Cut(rest, "/")
	} else if at, colon := strings.Index(repo, "@"), strings.Index(repo, ":"); at >= 0 && colon > at {
		host, path = repo[:colon], repo[colon+1:]
	} else {
		return repo, nil
	}
	if _, h, ok := strings.Cut(host, "@"); ok {
		host = h
	}
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	if !strings.EqualFold(host, "github.com") {
		return "", fmt.Errorf("forge refused: repository %s is not on github.com, the one forge the sprint's API calls reach", repo)
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if owner, name, ok := strings.Cut(path, "/"); ok && owner != "" && name != "" && !strings.Contains(name, "/") {
		return path, nil
	}
	return "", fmt.Errorf("forge refused: repository %s names no <owner>/<repo> on github.com", repo)
}
