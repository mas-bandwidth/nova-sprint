package forgejo

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/modules/edge/forge"
)

const (
	// DefaultTimeout bounds one API call.
	DefaultTimeout = 30 * time.Second
	// PageLimit is the page size of a list read (Forgejo's default most).
	PageLimit = 50
	// MaxPages is the most pages one list read takes: 2500 open pull
	// requests, or 2500 statuses of one commit.
	MaxPages = 50
	// maxBody caps one response read.
	maxBody = 8 << 20
	// DefaultRateLimitRestSec is the rest after a 429 that names no
	// Retry-After.
	DefaultRateLimitRestSec = 60
	mergeTries              = 3
	mergeBackoff            = 2 * time.Second
)

// Config is one Forgejo instance as one seat: its API base, the seat's
// token and the token's variable name (for messages; the token is never
// in one). Transport is the HTTP round trip (nil: the process's default);
// a test hands a fake, so no socket is opened.
type Config struct {
	API, Token, TokenName string
	Transport             http.RoundTripper
	Timeout               time.Duration
	Now                   func() int64
	Sleep                 func(context.Context, time.Duration) error
}

// Client is the Forgejo forge: forge.Forge, and admission's CanAct,
// RequiredChecks and Protection.
type Client struct {
	cfg      Config
	base     *url.URL
	http     *http.Client
	mu       sync.Mutex
	restTill int64
	methods  map[string]string
}

var _ forge.Forge = (*Client)(nil)

// New is the client for cfg, refused when the API base is not one CheckAPI
// takes or the token is empty (Seat names the fix).
func New(cfg Config) (*Client, error) {
	u, err := parseAPI_internal(cfg.API)
	if err != nil {
		return nil, err
	}
	if cfg.Token == "" {
		return nil, &MissingTokenError{Name: cmp.Or(cfg.TokenName, TokenPrefix+"<HOST>"), API: cfg.API}
	}
	cfg.Timeout = cmp.Or(cfg.Timeout, DefaultTimeout)
	if cfg.Now == nil {
		cfg.Now = func() int64 { return time.Now().Unix() }
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep_internal
	}
	tr := cfg.Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	// A redirect to another host drops the Authorization header (net/http),
	// so the token never leaves the instance it was made for.
	return &Client{cfg: cfg, base: u, http: &http.Client{Transport: tr, Timeout: cfg.Timeout}, methods: map[string]string{}}, nil
}

func sleep_internal(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// identity is who the client acts as, in messages: the token's variable.
func (c *Client) identity() string {
	return cmp.Or(c.cfg.TokenName, "the Forgejo token") + " at " + c.base.Host
}

// APIError is a Forgejo answer that is not a success: the status and
// Forgejo's message, redacted.
type APIError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("forgejo: %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, cmp.Or(e.Message, http.StatusText(e.Status)))
}

// ErrNotFound is a 404: what was asked for is not there, or this seat
// cannot see it.
var ErrNotFound = errors.New("forgejo: not found")

// do is one API call: method on path (under the API base) with query and
// a JSON body; the decoded answer goes into out (nil: none). A 429 rests
// the client (forge.FaultRateLimit, as GitHub's limits are); a 404 is
// ErrNotFound with the APIError; any other failure is an APIError. No
// message carries the token or the request's headers.
func (c *Client) do(ctx context.Context, method, p string, query url.Values, body, out any) error {
	c.mu.Lock()
	till := c.restTill
	c.mu.Unlock()
	if now := c.cfg.Now(); now < till {
		return &forge.FaultError{Kind: forge.FaultRateLimit, Identity: c.identity(), RetryAfter: till, Reason: "the seat is resting after Forgejo's rate limit"}
	}
	u := *c.base
	u.Path += p
	u.RawQuery = query.Encode()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("forgejo: encode %s %s: %w", method, p, err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return fmt.Errorf("forgejo: %s %s: %w", method, p, err)
	}
	req.Header.Set("Authorization", "token "+c.cfg.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nova-sprint")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("forgejo: %s %s: %s", method, p, c.redact(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }() // ignored: the body was read in full or abandoned
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("forgejo: %s %s: read the answer: %s", method, p, c.redact(err.Error()))
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		till := c.cfg.Now() + DefaultRateLimitRestSec
		if s, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64); err == nil && s > 0 {
			till = c.cfg.Now() + s
		}
		c.mu.Lock()
		c.restTill = till
		c.mu.Unlock()
		return &forge.FaultError{Kind: forge.FaultRateLimit, Identity: c.identity(), RetryAfter: till, Reason: "Forgejo answered 429 to " + method + " " + p}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var m struct{ Message string }
		msg := strings.SplitN(string(raw), "\n", 2)[0] // a body that is not Forgejo's JSON: its first line
		if json.Unmarshal(raw, &m) == nil && m.Message != "" {
			msg = m.Message
		}
		ae := &APIError{Method: method, Path: p, Status: resp.StatusCode, Message: c.redact(edge.RedactN(msg, edge.FailureMax))}
		if resp.StatusCode == http.StatusNotFound {
			return errors.Join(ErrNotFound, ae)
		}
		return ae
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("forgejo: decode %s %s: %s", method, p, edge.ParseFailure(err, raw))
	}
	return nil
}

// redact takes the token out of s, should anything ever echo it.
func (c *Client) redact(s string) string {
	if c.cfg.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.cfg.Token, "<redacted>")
}

// RepoPath is the <owner>/<repo> Forgejo's API names a stream's repository
// by: from a clone URL (https://host/<owner>/<repo>.git,
// ssh://git@host[:port]/<owner>/<repo>.git, or git@host:<owner>/<repo>.git)
// or an <owner>/<repo> as it is. The clone host is not checked against the
// API's: an ssh address may name the instance by another name (an ssh
// config alias), so the stream names its API itself (--api).
func RepoPath(repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	p := repo
	if _, rest, ok := strings.Cut(repo, "://"); ok {
		_, p, _ = strings.Cut(rest, "/")
	} else if at, colon := strings.Index(repo, "@"), strings.Index(repo, ":"); colon > 0 && (at < 0 || at < colon) && !strings.Contains(repo[:colon], "/") {
		p = repo[colon+1:]
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	owner, name, ok := strings.Cut(p, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || strings.ContainsAny(p, " ?#%") {
		return "", fmt.Errorf("forgejo refused: repository %s names no <owner>/<repo> (give its clone URL, https://<host>/<owner>/<repo>.git or ssh://git@<host>/<owner>/<repo>.git)", repo)
	}
	return p, nil
}

// repoAPI is /repos/<owner>/<repo>, escaped.
func repoAPI_internal(repo string) (string, error) {
	p, err := RepoPath(repo)
	if err != nil {
		return "", err
	}
	owner, name, _ := strings.Cut(p, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}

type apiRepo struct {
	FullName    string `json:"full_name"`
	Permissions *struct {
		Admin, Push, Pull bool
	} `json:"permissions"`
	AllowMerge  bool `json:"allow_merge_commits"`
	AllowSquash bool `json:"allow_squash_merge"`
	AllowRebase bool `json:"allow_rebase"`
}

// CanAct is nil when this seat may push, open and merge pull requests on
// repo (push or admin permission); else a refusal naming the fix.
func (c *Client) CanAct(ctx context.Context, repo string) error {
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return err
	}
	var r apiRepo
	if err := c.do(ctx, http.MethodGet, rp, nil, nil, &r); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
			return fmt.Errorf("forgejo refused: %s was refused by %s (HTTP %d): the token is wrong, expired or lacks scope write:repository", c.identity(), c.base.Host, ae.Status)
		}
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("forgejo refused: %s cannot see %s on %s: give this seat's account access to it", c.identity(), repo, c.base.Host)
		}
		return err
	}
	if r.Permissions == nil || !(r.Permissions.Push || r.Permissions.Admin) {
		return fmt.Errorf("forgejo refused: %s has no write permission on %s, and the landing needs it to push, open and merge", c.identity(), repo)
	}
	return nil
}

// Protection is the base branch's protection as the landing reads it: the
// rule that applies (its name), whether it requires status checks and
// which, whether it blocks a merge of an outdated branch, and whether it
// binds repository admins too.
type Protection struct {
	Rule          string
	StatusCheck   bool
	Contexts      []string
	BlockOutdated bool
	ApplyToAdmins bool
}

type apiProtection struct {
	BranchName    string   `json:"branch_name"`
	RuleName      string   `json:"rule_name"`
	StatusCheck   bool     `json:"enable_status_check"`
	Contexts      []string `json:"status_check_contexts"`
	BlockOutdated bool     `json:"block_on_outdated_branch"`
	ApplyToAdmins bool     `json:"apply_to_admins"`
}

// Protection is branch's protection on repo: the rule named exactly
// branch, else the first rule whose glob matches it; false when none
// does. Forgejo lets only a repository admin read protections.
func (c *Client) Protection(ctx context.Context, repo, branch string) (Protection, bool, error) {
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return Protection{}, false, err
	}
	var rules []apiProtection
	if err := c.do(ctx, http.MethodGet, rp+"/branch_protections", nil, nil, &rules); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized) {
			return Protection{}, false, fmt.Errorf("forgejo refused: %s cannot read the branch protections of %s (HTTP %d): Forgejo shows them to repository admins only", c.identity(), repo, ae.Status)
		}
		return Protection{}, false, err
	}
	pick := -1
	for i, r := range rules {
		name := cmp.Or(r.RuleName, r.BranchName)
		if name == branch {
			pick = i
			break
		}
		if ok, _ := path.Match(name, branch); ok && pick < 0 {
			pick = i
		}
	}
	if pick < 0 {
		return Protection{}, false, nil
	}
	r := rules[pick]
	return Protection{Rule: cmp.Or(r.RuleName, r.BranchName), StatusCheck: r.StatusCheck, Contexts: slices.Clone(r.Contexts), BlockOutdated: r.BlockOutdated, ApplyToAdmins: r.ApplyToAdmins}, true, nil
}

// RequiredChecks are the status checks branch's protection requires (none
// when it requires none, or nothing protects it).
func (c *Client) RequiredChecks(ctx context.Context, repo, branch string) ([]string, error) {
	p, ok, err := c.Protection(ctx, repo, branch)
	if err != nil || !ok || !p.StatusCheck {
		return nil, err
	}
	return p.Contexts, nil
}

// GateProblem is why p is not the landing's gate on Forgejo, "" when it
// is: a protection rule on the base that requires at least one status
// check and blocks the merge of an outdated branch. Without the first a
// merge needs no green check from the forge; without the second two
// landings gated on the same base tip could both merge (there is no merge
// queue), the second onto a base its CI never saw.
func GateProblem(p Protection, found bool) string {
	switch {
	case !found:
		return "no branch protection rule covers it"
	case !p.StatusCheck || len(p.Contexts) == 0:
		return "its protection rule " + p.Rule + " requires no status check"
	case !p.BlockOutdated:
		return "its protection rule " + p.Rule + " does not block the merge of an outdated branch"
	}
	return ""
}

type apiBranchRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type apiPull struct {
	Number         int          `json:"number"`
	HTMLURL        string       `json:"html_url"`
	State          string       `json:"state"`
	Mergeable      bool         `json:"mergeable"`
	Merged         bool         `json:"merged"`
	MergeCommitSHA string       `json:"merge_commit_sha"`
	Head           apiBranchRef `json:"head"`
	Base           apiBranchRef `json:"base"`
}

// info is the PR as the landing reads it. Forgejo's mergeable is false
// both while it is still checking and on a conflict, and says neither
// apart: it reads as UNKNOWN (the landing waits), never CONFLICTING. A
// head the landing gates contains the base tip it was gated on, so it
// cannot conflict while that tip stands; a base that moved is the
// landing's own read (base_moved).
func (p apiPull) info() forge.PRInfo {
	state := strings.ToUpper(p.State)
	if p.Merged {
		state = "MERGED"
	}
	m := "MERGEABLE"
	if !p.Mergeable {
		m = "UNKNOWN"
	}
	return forge.PRInfo{Number: p.Number, URL: p.HTMLURL, State: state, HeadRef: p.Head.Ref, HeadSHA: strings.ToLower(p.Head.SHA), BaseRef: p.Base.Ref, Mergeable: m}
}

// PR is the open pull request from head into base on repo, from the
// repository itself (not a fork): read a page of open pulls at a time.
func (c *Client) PR(ctx context.Context, repo, head, base string) (forge.PRInfo, bool, error) {
	if repo == "" || head == "" || base == "" {
		return forge.PRInfo{}, false, fmt.Errorf("forgejo refused: PR lookup requires repo, head, and base")
	}
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return forge.PRInfo{}, false, err
	}
	own, _ := RepoPath(repo)
	for page := 1; page <= MaxPages; page++ {
		var prs []apiPull
		q := url.Values{"state": {"open"}, "limit": {strconv.Itoa(PageLimit)}, "page": {strconv.Itoa(page)}}
		if err := c.do(ctx, http.MethodGet, rp+"/pulls", q, nil, &prs); err != nil {
			return forge.PRInfo{}, false, err
		}
		for _, p := range prs {
			if p.Head.Ref == head && p.Base.Ref == base && (p.Head.Repo == nil || strings.EqualFold(p.Head.Repo.FullName, own)) {
				return p.info(), true, nil
			}
		}
		if len(prs) < PageLimit {
			return forge.PRInfo{}, false, nil
		}
	}
	return forge.PRInfo{}, false, fmt.Errorf("forgejo: %s has more than %d open pull requests: the one from %s could not be looked for in all of them", repo, PageLimit*MaxPages, head)
}

// OpenPR opens the pull request from head into base and returns it.
func (c *Client) OpenPR(ctx context.Context, repo, head, base, title, body string) (forge.PRInfo, error) {
	if repo == "" || head == "" || base == "" || title == "" {
		return forge.PRInfo{}, fmt.Errorf("forgejo refused: OpenPR requires repo, head, base, and title")
	}
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return forge.PRInfo{}, err
	}
	var p apiPull
	err = c.do(ctx, http.MethodPost, rp+"/pulls", nil, map[string]string{"head": head, "base": base, "title": title, "body": body}, &p)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict { // one exists already (opened by a pass that lost its answer)
		pr, ok, rerr := c.PR(ctx, repo, head, base)
		if rerr == nil && ok {
			return pr, nil
		}
	}
	if err != nil {
		return forge.PRInfo{}, err
	}
	return p.info(), nil
}

type apiStatus struct {
	ID          int64  `json:"id"`
	State       string `json:"status"`
	Context     string `json:"context"`
	TargetURL   string `json:"target_url"`
	Description string `json:"description"`
}

// cancelledDescription is the description Forgejo Actions gives a job it
// cancelled (services/actions/commit_status.go): its state is failure,
// but nothing failed.
const cancelledDescription = "Has been cancelled"

// statuses is sha's statuses, the newest of each context (Forgejo keeps
// every status ever posted): every page read, the highest id kept, in the
// order they were posted.
func (c *Client) statuses(ctx context.Context, rp, sha string) ([]apiStatus, error) {
	newest := map[string]apiStatus{}
	var order []string
	for page := 1; ; page++ {
		if page > MaxPages {
			return nil, fmt.Errorf("forgejo: %s has more than %d statuses: not every check could be read", sha, PageLimit*MaxPages)
		}
		var st []apiStatus
		q := url.Values{"limit": {strconv.Itoa(PageLimit)}, "page": {strconv.Itoa(page)}}
		if err := c.do(ctx, http.MethodGet, rp+"/commits/"+url.PathEscape(sha)+"/statuses", q, nil, &st); err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, nil // a commit Forgejo does not have yet: no checks
			}
			return nil, err
		}
		for _, s := range st {
			old, seen := newest[s.Context]
			if !seen {
				order = append(order, s.Context)
			}
			if !seen || s.ID > old.ID {
				newest[s.Context] = s
			}
		}
		if len(st) < PageLimit {
			break
		}
	}
	out := make([]apiStatus, 0, len(order))
	for _, k := range order {
		out = append(out, newest[k])
	}
	slices.SortFunc(out, func(a, b apiStatus) int { return cmp.Compare(a.ID, b.ID) }) // in the order posted
	return out, nil
}

// classify is one status as the landing reads a GitHub check: success
// green; skipped green but nothing ran; pending pending; failure red, or a
// fault when Actions cancelled it; error and warning a fault (no verdict).
// A check whose name carries the not-verified marker is a fault however it
// ended (forge.NotVerified).
func classify_internal(s apiStatus) (forge.CheckState, bool) {
	var st forge.CheckState
	ran := false
	switch strings.ToLower(s.State) {
	case "success":
		st, ran = forge.CheckGreen, true
	case "skipped":
		st = forge.CheckGreen
	case "pending":
		st = forge.CheckPending
	case "failure":
		st = forge.CheckRed
		if strings.EqualFold(strings.TrimSpace(s.Description), cancelledDescription) {
			st = forge.CheckFault
		}
	default: // error, warning, and any state this build does not know
		st = forge.CheckFault
	}
	if _, nv := forge.NotVerified(s.Context); nv && st != forge.CheckPending {
		st = forge.CheckFault
	}
	return st, ran
}

// rollup_internal is sha's statuses as one forge.CheckRollup, by the
// GitHub rollup's own rules: a fault alone is no verdict, a red is red,
// anything pending is pending, nothing at all (or nothing that ran) is
// absent, else green.
func rollup_internal(sha string, sts []apiStatus) forge.CheckRollup {
	var failing, faulted, redURLs, running, ran []string
	var firstRed, firstFault string
	pending, anyRan := 0, false
	for _, s := range sts {
		ran = append(ran, s.Context)
		st, did := classify_internal(s)
		switch st {
		case forge.CheckGreen:
			anyRan = anyRan || did
		case forge.CheckPending:
			pending++
			running = append(running, s.Context)
		case forge.CheckRed:
			failing, firstRed, redURLs = append(failing, s.Context), cmp.Or(firstRed, s.TargetURL), append(redURLs, s.TargetURL)
		case forge.CheckFault:
			faulted, firstFault = append(faulted, s.Context), cmp.Or(firstFault, s.TargetURL)
		}
	}
	r := forge.CheckRollup{SHA: sha, Ran: ran, Waiting: pending > 0, Pending: pending}
	switch {
	case len(failing) > 0:
		r.State, r.Failing, r.URL, r.URLs, r.Reason = forge.CheckRed, failing, firstRed, redURLs, "CI red: "+strings.Join(failing, ", ")
	case len(faulted) > 0:
		r.State, r.Failing, r.URL, r.Reason = forge.CheckFault, faulted, firstFault, "gate did not run: "+strings.Join(faulted, ", ")
	case pending > 0:
		r.State, r.Reason = forge.CheckPending, "checks in progress: "+strings.Join(running, ", ")
	case len(sts) == 0:
		r.State, r.Reason = forge.CheckAbsent, "no check has been reported for this commit"
	case !anyRan:
		r.State, r.Reason = forge.CheckAbsent, "no check ran green: every check was skipped, which is no verdict"
	default:
		r.State = forge.CheckGreen
	}
	return r
}

// Checks is each sha's statuses as a check rollup (one status list read
// per sha, every page).
func (c *Client) Checks(ctx context.Context, repo string, shas []string) (map[string]forge.CheckRollup, error) {
	if len(shas) > forge.MaxChecksBatch {
		return nil, fmt.Errorf("forgejo refused: Checks batch size %d exceeds %d SHAs: split into batches of at most %d", len(shas), forge.MaxChecksBatch, forge.MaxChecksBatch)
	}
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return nil, err
	}
	out := make(map[string]forge.CheckRollup, len(shas))
	for _, sha := range shas {
		if !edge.IsFullSHA(sha) {
			return nil, fmt.Errorf("forgejo refused: invalid SHA %q: pass a 40-character hex commit SHA", sha)
		}
	}
	for _, sha := range shas {
		sts, err := c.statuses(ctx, rp, sha)
		if err != nil {
			return nil, err
		}
		out[sha] = rollup_internal(sha, sts)
	}
	return out, nil
}

// Failures is sha's checks that did not pass, the newest status of each:
// Stop is "cancelled" for a job Actions cancelled, the not-verified
// marker's words for a not-verified check, "" for one that failed.
func (c *Client) Failures(ctx context.Context, repo, sha string) ([]forge.Failure, error) {
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return nil, err
	}
	if !edge.IsFullSHA(sha) {
		return nil, fmt.Errorf("forgejo refused: Failures requires a 40-hex sha")
	}
	sts, err := c.statuses(ctx, rp, sha)
	if err != nil {
		return nil, err
	}
	var out []forge.Failure
	for _, s := range sts {
		st, _ := classify_internal(s)
		if st != forge.CheckRed && st != forge.CheckFault {
			continue
		}
		stop := ""
		switch {
		case strings.EqualFold(strings.TrimSpace(s.Description), cancelledDescription):
			stop = "cancelled"
		case st == forge.CheckFault:
			if words, ok := forge.NotVerified(s.Context); ok {
				stop = words
			}
		}
		out = append(out, forge.Failure{Name: s.Context, URL: s.TargetURL, Stop: stop})
	}
	return out, nil
}

// FailedLines has no Forgejo API to read: Forgejo serves an Actions job's
// log on its web pages only, so the error names the page.
func (c *Client) FailedLines(_ context.Context, _, u string) ([]string, error) {
	return nil, fmt.Errorf("forgejo: the API gives no Actions job log: read it at %s", cmp.Or(u, "the check's page"))
}

// ErrNoRunAPI is a run cancel or rerun: Forgejo's API has neither.
var ErrNoRunAPI = errors.New("forgejo: the API cannot cancel or rerun an Actions run: do it on the run's page")

// Runs is none: Forgejo's API cannot cancel a run, so the landing lists
// none to cancel (LANDING.md, "A stream on Forgejo").
func (c *Client) Runs(context.Context, string) ([]forge.Run, error) { return nil, nil }

// RunsAt is none: a kept gate whose runs cannot be read is kept
// (git.queuedOnly_internal), so the landing reads it to its verdict.
func (c *Client) RunsAt(context.Context, string, string, string) ([]forge.Run, error) {
	return nil, nil
}

// CancelRun is ErrNoRunAPI.
func (c *Client) CancelRun(context.Context, string, int64) error { return ErrNoRunAPI }

// RerunFailed is ErrNoRunAPI.
func (c *Client) RerunFailed(context.Context, string, int64) error { return ErrNoRunAPI }

type apiCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	} `json:"commit"`
}

// BasePR is the merged pull request whose merge commit is sha (Forgejo's
// commits/<sha>/pull), with whether its head's tree is sha's tree.
func (c *Client) BasePR(ctx context.Context, repo, sha string) (forge.BasePR, bool, error) {
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return forge.BasePR{}, false, err
	}
	if !edge.IsFullSHA(sha) {
		return forge.BasePR{}, false, fmt.Errorf("forgejo refused: BasePR requires a 40-hex sha")
	}
	var p apiPull
	if err := c.do(ctx, http.MethodGet, rp+"/commits/"+url.PathEscape(sha)+"/pull", nil, nil, &p); err != nil {
		if errors.Is(err, ErrNotFound) {
			return forge.BasePR{}, false, nil
		}
		return forge.BasePR{}, false, err
	}
	if !p.Merged || !strings.EqualFold(p.MergeCommitSHA, sha) || !edge.IsFullSHA(p.Head.SHA) {
		return forge.BasePR{}, false, nil
	}
	out := forge.BasePR{Number: p.Number, URL: p.HTMLURL, HeadSHA: strings.ToLower(p.Head.SHA)}
	var tip, head apiCommit
	if c.do(ctx, http.MethodGet, rp+"/git/commits/"+url.PathEscape(sha), nil, nil, &tip) == nil &&
		c.do(ctx, http.MethodGet, rp+"/git/commits/"+url.PathEscape(out.HeadSHA), nil, nil, &head) == nil {
		out.SameTree = tip.Commit.Tree.SHA != "" && strings.EqualFold(tip.Commit.Tree.SHA, head.Commit.Tree.SHA)
	}
	return out, true, nil
}

// method is the first merge style repo allows (merge commit, then squash,
// then rebase), read once per repo.
func (c *Client) method(ctx context.Context, repo, rp string) (string, error) {
	c.mu.Lock()
	m, ok := c.methods[repo]
	c.mu.Unlock()
	if ok {
		return m, nil
	}
	var r apiRepo
	if err := c.do(ctx, http.MethodGet, rp, nil, nil, &r); err != nil {
		return "", err
	}
	switch {
	case r.AllowMerge:
		m = "merge"
	case r.AllowSquash:
		m = "squash"
	case r.AllowRebase:
		m = "rebase"
	default:
		return "", fmt.Errorf("forgejo refused: %s allows no merge style (merge commit, squash and rebase are all off)", repo)
	}
	c.mu.Lock()
	c.methods[repo] = m
	c.mu.Unlock()
	return m, nil
}

// behind is Forgejo's word for a merge onto a base the head does not
// contain: the protection's block-on-outdated-branch ("The head branch is
// behind the base branch"), or the base moved while it merged ("merge
// push out of date").
func behind_internal(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "behind the base branch") || strings.Contains(m, "merge push out of date")
}

// Merge merges pull request pr only while its head is sha
// (head_commit_id: Forgejo refuses "head out of date" otherwise) and only
// as the base's protection allows: its required checks green, and the head
// not behind the base. A refusal for a base the head is behind wraps
// forge.ErrBehind (the landing reads it as base_moved and gates again); a
// pull Forgejo is still checking is asked again, at most mergeTries
// times. It returns the merge commit Forgejo recorded.
func (c *Client) Merge(ctx context.Context, repo string, pr int, sha string) (string, error) {
	if pr <= 0 || !edge.IsFullSHA(sha) || repo == "" {
		return "", fmt.Errorf("forgejo refused: Merge requires a repo, pr > 0 and a 40-hex sha")
	}
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return "", err
	}
	m, err := c.method(ctx, repo, rp)
	if err != nil {
		return "", err
	}
	n := strconv.Itoa(pr)
	for attempt := 0; ; attempt++ {
		err = c.do(ctx, http.MethodPost, rp+"/pulls/"+n+"/merge", nil, map[string]any{"Do": m, "head_commit_id": sha}, nil)
		if err == nil {
			break
		}
		var ae *APIError
		if !errors.As(err, &ae) {
			return "", err
		}
		if behind_internal(ae.Message) {
			return "", fmt.Errorf("%w: %w", forge.ErrBehind, err)
		}
		if attempt < mergeTries && ae.Status == http.StatusMethodNotAllowed && strings.Contains(strings.ToLower(ae.Message), "try again later") {
			if serr := c.cfg.Sleep(ctx, mergeBackoff); serr != nil {
				return "", serr
			}
			continue
		}
		return "", err
	}
	var p apiPull
	if err := c.do(ctx, http.MethodGet, rp+"/pulls/"+n, nil, nil, &p); err != nil {
		return "", fmt.Errorf("forgejo: merged pull request #%d on %s but could not read its merge commit: %w", pr, repo, err)
	}
	if !p.Merged || !edge.IsFullSHA(p.MergeCommitSHA) {
		return "", fmt.Errorf("forgejo: the merge of pull request #%d on %s was answered, but it is %s with no merge commit", pr, repo, cmp.Or(p.State, "in no state"))
	}
	return strings.ToLower(p.MergeCommitSHA), nil
}
