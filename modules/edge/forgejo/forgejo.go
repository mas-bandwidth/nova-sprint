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
	"regexp"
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
	// BeforeLock, when set, is called by MergeOnto before it takes the
	// base's lock: a test's window between the gate and the merge.
	BeforeLock func()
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
	bases    map[string]*sync.Mutex // repo + base -> the lock MergeOnto holds
}

var (
	_ forge.Forge      = (*Client)(nil)
	_ forge.BaseMerger = (*Client)(nil)
)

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
	// No redirect is followed: a 3xx is an answer like any other failure,
	// so the Authorization header goes to the API's own address only.
	hc := &http.Client{Transport: tr, Timeout: cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{cfg: cfg, base: u, http: hc, methods: map[string]string{}, bases: map[string]*sync.Mutex{}}, nil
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
	_, err := c.doTotal(ctx, method, p, query, body, out)
	return err
}

// doTotal is do, and the X-Total-Count Forgejo gives a list (-1: none).
func (c *Client) doTotal(ctx context.Context, method, p string, query url.Values, body, out any) (int, error) {
	c.mu.Lock()
	till := c.restTill
	c.mu.Unlock()
	if now := c.cfg.Now(); now < till {
		return -1, &forge.FaultError{Kind: forge.FaultRateLimit, Identity: c.identity(), RetryAfter: till, Reason: "the seat is resting after Forgejo's rate limit"}
	}
	u := *c.base
	// p is escaped already, segment by segment (repoAPI_internal,
	// branchPath_internal): it is the raw path, its slashes as they are
	u.RawPath = c.base.EscapedPath() + p
	unescaped, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return -1, fmt.Errorf("forgejo: %s %s: %w", method, p, err)
	}
	u.Path = unescaped
	u.RawQuery = query.Encode()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return -1, fmt.Errorf("forgejo: encode %s %s: %w", method, p, err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return -1, fmt.Errorf("forgejo: %s %s: %w", method, p, err)
	}
	req.Header.Set("Authorization", "token "+c.cfg.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nova-sprint")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return -1, fmt.Errorf("forgejo: %s %s: %s", method, p, c.redact(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }() // ignored: the body was read in full or abandoned
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return -1, fmt.Errorf("forgejo: %s %s: read the answer: %s", method, p, c.redact(err.Error()))
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		till := c.cfg.Now() + DefaultRateLimitRestSec
		if s, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64); err == nil && s > 0 {
			till = c.cfg.Now() + s
		}
		c.mu.Lock()
		c.restTill = till
		c.mu.Unlock()
		return -1, &forge.FaultError{Kind: forge.FaultRateLimit, Identity: c.identity(), RetryAfter: till, Reason: "Forgejo answered 429 to " + method + " " + p}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var m struct{ Message string }
		msg := strings.SplitN(string(raw), "\n", 2)[0] // a body that is not Forgejo's JSON: its first line
		if json.Unmarshal(raw, &m) == nil && m.Message != "" {
			msg = m.Message
		}
		ae := &APIError{Method: method, Path: p, Status: resp.StatusCode, Message: c.redact(edge.RedactN(msg, edge.FailureMax))}
		if resp.StatusCode == http.StatusNotFound {
			return -1, errors.Join(ErrNotFound, ae)
		}
		return -1, ae
	}
	total := -1
	if n, err := strconv.Atoi(resp.Header.Get("X-Total-Count")); err == nil && n >= 0 {
		total = n
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return total, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return -1, fmt.Errorf("forgejo: decode %s %s: %s", method, p, c.redact(edge.ParseFailure(err, raw)))
	}
	return total, nil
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
// which, whether it blocks a merge of an outdated branch, whether it binds
// repository admins too, and what in it refuses every merge the landing
// makes (GateWarnings).
type Protection struct {
	Rule          string
	StatusCheck   bool
	Contexts      []string
	BlockOutdated bool
	ApplyToAdmins bool
	Approvals     int64
	SignedCommits bool
	RejectedBlock bool
	ProtectedFile string
}

type apiProtection struct {
	BranchName    string   `json:"branch_name"`
	RuleName      string   `json:"rule_name"`
	Priority      *int64   `json:"priority"`
	StatusCheck   bool     `json:"enable_status_check"`
	Contexts      []string `json:"status_check_contexts"`
	BlockOutdated bool     `json:"block_on_outdated_branch"`
	ApplyToAdmins bool     `json:"apply_to_admins"`
	Approvals     int64    `json:"required_approvals"`
	SignedCommits bool     `json:"require_signed_commits"`
	RejectedBlock bool     `json:"block_on_rejected_reviews"`
	ProtectedFile string   `json:"protected_file_patterns"`
}

// ruleSpecial are the characters that make a rule name a glob (Forgejo's
// IsRuleNameSpecial: gobwas/glob syntax).
const ruleSpecial = `*?[]{}\`

// RuleMatches is whether Forgejo's protection rule named rule covers
// branch (models/git/protected_branch.go Match): a plain name equal to it
// in any case, else rule as a gobwas glob with / as the separator ("*" and
// "?" within one path segment, "**" across them, "[...]" a class, "{a,b}"
// alternatives). A glob this matcher cannot read covers nothing.
func RuleMatches(rule, branch string) bool {
	if !strings.ContainsAny(rule, ruleSpecial) {
		return strings.EqualFold(rule, branch)
	}
	re, err := globRegexp_internal(rule)
	return err == nil && re.MatchString(branch)
}

// globRegexp_internal is rule's gobwas glob as an anchored regexp.
func globRegexp_internal(rule string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	depth := 0
	for i := 0; i < len(rule); i++ {
		switch ch := rule[i]; {
		case ch == '\\' && i+1 < len(rule):
			i++
			b.WriteString(regexp.QuoteMeta(rule[i : i+1]))
		case ch == '*' && i+1 < len(rule) && rule[i+1] == '*':
			i++
			b.WriteString(".*")
		case ch == '*':
			b.WriteString("[^/]*")
		case ch == '?':
			b.WriteString("[^/]")
		case ch == '[':
			j := strings.IndexByte(rule[i:], ']')
			if j < 0 {
				return nil, fmt.Errorf("unclosed [ in %q", rule)
			}
			class := rule[i+1 : i+j]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i += j
		case ch == '{':
			depth++
			b.WriteString("(?:")
		case ch == '}' && depth > 0:
			depth--
			b.WriteString(")")
		case ch == ',' && depth > 0:
			b.WriteString("|")
		default:
			b.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("unclosed { in %q", rule)
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// Protection is branch's protection on repo, chosen as Forgejo chooses
// it: a plain rule name that matches first, then the glob rules by
// priority (the instance's priority field, lowest first, when it gives
// one), else in the order the API lists them; false when none covers it.
// Forgejo lets only a repository admin read protections.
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
	slices.SortStableFunc(rules, func(a, b apiProtection) int {
		pa, pb := !strings.ContainsAny(cmp.Or(a.RuleName, a.BranchName), ruleSpecial), !strings.ContainsAny(cmp.Or(b.RuleName, b.BranchName), ruleSpecial)
		switch {
		case pa != pb && pa:
			return -1
		case pa != pb:
			return 1
		case a.Priority != nil && b.Priority != nil:
			return cmp.Compare(*a.Priority, *b.Priority)
		}
		return 0
	})
	for _, r := range rules {
		name := cmp.Or(r.RuleName, r.BranchName)
		if RuleMatches(name, branch) {
			return Protection{Rule: name, StatusCheck: r.StatusCheck, Contexts: slices.Clone(r.Contexts), BlockOutdated: r.BlockOutdated, ApplyToAdmins: r.ApplyToAdmins,
				Approvals: r.Approvals, SignedCommits: r.SignedCommits, RejectedBlock: r.RejectedBlock, ProtectedFile: r.ProtectedFile}, true, nil
		}
	}
	return Protection{}, false, nil
}

// GateWarnings is what in p refuses merges the landing makes, though it
// is no gate (admission warns, never refuses): required approvals (the
// landing approves nothing), signed commits (a merge Forgejo cannot sign
// is refused), rejected reviews blocking, and protected files (a head that
// changes one is refused).
func GateWarnings(p Protection) []string {
	var out []string
	if p.Approvals > 0 {
		out = append(out, fmt.Sprintf("its protection rule %s requires %d approvals, and the landing approves nothing: every merge waits for a person's review", p.Rule, p.Approvals))
	}
	if p.SignedCommits {
		out = append(out, "its protection rule "+p.Rule+" requires signed commits: a merge the instance cannot sign is refused")
	}
	if p.RejectedBlock {
		out = append(out, "its protection rule "+p.Rule+" blocks on rejected reviews: a head with one is refused until it is dismissed")
	}
	if strings.TrimSpace(p.ProtectedFile) != "" {
		out = append(out, "its protection rule "+p.Rule+" protects files ("+p.ProtectedFile+"): a head that changes one is refused")
	}
	return out
}

// DefaultBranch is repo's default branch (where a stream's promotion to
// main lands).
func (c *Client) DefaultBranch(ctx context.Context, repo string) (string, error) {
	rp, err := repoAPI_internal(repo)
	if err != nil {
		return "", err
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.do(ctx, http.MethodGet, rp, nil, nil, &r); err != nil {
		return "", err
	}
	if r.DefaultBranch == "" {
		return "", fmt.Errorf("forgejo: %s names no default branch", repo)
	}
	return r.DefaultBranch, nil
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
	seen := 0
	for page := 1; page <= MaxPages; page++ {
		var prs []apiPull
		q := url.Values{"state": {"open"}, "limit": {strconv.Itoa(PageLimit)}, "page": {strconv.Itoa(page)}}
		total, err := c.doTotal(ctx, http.MethodGet, rp+"/pulls", q, nil, &prs)
		if err != nil {
			return forge.PRInfo{}, false, err
		}
		for _, p := range prs {
			if p.Head.Ref == head && p.Base.Ref == base && (p.Head.Repo == nil || strings.EqualFold(p.Head.Repo.FullName, own)) {
				return p.info(), true, nil
			}
		}
		if seen += len(prs); lastPage_internal(len(prs), seen, total) {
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

// lastPage_internal is whether a list read is done after a page of n items,
// seen in all: an empty page, or every item X-Total-Count says there is
// (total -1: Forgejo gave none). A short page is not the end: an instance
// whose MAX_RESPONSE_ITEMS is below PageLimit answers every page short.
func lastPage_internal(n, seen, total int) bool {
	return n == 0 || total >= 0 && seen >= total
}

// statuses is sha's statuses, the newest of each context (Forgejo keeps
// every status ever posted): every page read, the highest id kept, in the
// order they were posted.
func (c *Client) statuses(ctx context.Context, rp, sha string) ([]apiStatus, error) {
	newest := map[string]apiStatus{}
	var order []string
	seen := 0
	for page := 1; ; page++ {
		if page > MaxPages {
			return nil, fmt.Errorf("forgejo: %s has more statuses than %d pages hold: not every check could be read", sha, MaxPages)
		}
		var st []apiStatus
		q := url.Values{"limit": {strconv.Itoa(PageLimit)}, "page": {strconv.Itoa(page)}}
		total, err := c.doTotal(ctx, http.MethodGet, rp+"/commits/"+url.PathEscape(sha)+"/statuses", q, nil, &st)
		if err != nil {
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
		if seen += len(st); lastPage_internal(len(st), seen, total) {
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

// method is the first merge style repo allows of those whose result has
// the base's tip as its first parent (a merge commit, then a squash), read
// once per repo. A repository that allows only rebasing is refused: its
// merge's first parent cannot be checked against the gated base.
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
	default:
		return "", fmt.Errorf("forgejo refused: %s allows neither merge commits nor squash merges, the two whose result the landing can check lands on the base it gated", repo)
	}
	c.mu.Lock()
	c.methods[repo] = m
	c.mu.Unlock()
	return m, nil
}

// behind is Forgejo's word for a merge onto a base the head does not
// contain: the protection's block-on-outdated-branch ("The head branch is
// behind the base branch", from a count Forgejo stores and updates in the
// background), or the base moved while it merged ("merge push out of
// date").
func behind_internal(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "behind the base branch") || strings.Contains(m, "merge push out of date")
}

// Merge is MergeOnto with no gated base to check (forge.Forge's merge, for
// a caller that has none): the head must still be sha.
func (c *Client) Merge(ctx context.Context, repo string, pr int, sha string) (string, error) {
	return c.merge_internal(ctx, repo, pr, sha, "", "")
}

// lock is the lock of repo's base in this client (one per instance and
// seat in a process: forgejoSeat, keyed on APIKey), so two landings onto
// one base in this process never merge at once. It is keyed on the
// repository's <owner>/<repo> in lower case (Forgejo's names are
// case-insensitive), so its https and ssh clone URLs share one lock.
func (c *Client) lock(repo, base string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, err := RepoPath(repo)
	if err != nil {
		p = repo
	}
	k := strings.ToLower(p) + "\x00" + base
	if c.bases[k] == nil {
		c.bases[k] = &sync.Mutex{}
	}
	return c.bases[k]
}

// branchPath_internal is branch as an API path: each segment escaped, the
// slashes kept (Forgejo's branches/* route takes them; an escaped %2F some
// proxies refuse).
func branchPath_internal(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// MergeOnto merges pull request pr only onto the base tip baseTip the head
// was gated on (forge.BaseMerger). Forgejo's own outdated check reads a
// behind-count it stores and updates in the background after each push, so
// a merge just made by another landing is not yet in it: two landings gated
// on one tip could both merge. So MergeOnto takes the base's lock (merges
// onto one base in this process are serial), reads the base's tip live and
// refuses (forge.ErrBehind) unless it is baseTip, merges, and checks the
// merge commit's first parent is baseTip: one that is not (a merge outside
// this process landed in between) is forge.ErrMergedOffBase, with the
// merge's sha (it is on the base).
func (c *Client) MergeOnto(ctx context.Context, repo string, pr int, sha, base, baseTip string) (string, error) {
	if base == "" || !edge.IsFullSHA(baseTip) {
		return "", fmt.Errorf("forgejo refused: MergeOnto requires the base and its gated 40-hex tip")
	}
	return c.merge_internal(ctx, repo, pr, sha, base, baseTip)
}

func (c *Client) merge_internal(ctx context.Context, repo string, pr int, sha, base, baseTip string) (string, error) {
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
	if base != "" {
		if c.cfg.BeforeLock != nil {
			c.cfg.BeforeLock()
		}
		mu := c.lock(repo, base)
		mu.Lock()
		defer mu.Unlock()
		var b struct {
			Commit struct {
				ID string `json:"id"`
			} `json:"commit"`
		}
		if err := c.do(ctx, http.MethodGet, rp+"/branches/"+branchPath_internal(base), nil, nil, &b); err != nil {
			return "", fmt.Errorf("forgejo: the tip of %s on %s could not be read before the merge: %w", base, repo, err)
		}
		if !strings.EqualFold(b.Commit.ID, baseTip) {
			return "", fmt.Errorf("%w: %s is at %s, not the gated %s", forge.ErrBehind, base, b.Commit.ID, baseTip)
		}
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
		if ae.Status == http.StatusMethodNotAllowed && strings.Contains(strings.ToLower(ae.Message), "try again later") {
			if attempt >= mergeTries {
				return "", fmt.Errorf("%w: %w", forge.ErrNotYet, err)
			}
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
	merge := strings.ToLower(p.MergeCommitSHA)
	if base == "" {
		return merge, nil
	}
	var mc struct {
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := c.do(ctx, http.MethodGet, rp+"/git/commits/"+url.PathEscape(merge), nil, nil, &mc); err != nil {
		return merge, fmt.Errorf("%w: merge %s of pull request #%d on %s: its parents could not be read to check it: %w", forge.ErrMergedOffBase, merge, pr, repo, err)
	}
	if len(mc.Parents) == 0 || !strings.EqualFold(mc.Parents[0].SHA, baseTip) {
		first := "none"
		if len(mc.Parents) > 0 {
			first = mc.Parents[0].SHA
		}
		return merge, fmt.Errorf("%w: merge %s of pull request #%d on %s has first parent %s, not the gated base tip %s: something outside this process moved %s between the live read and the merge", forge.ErrMergedOffBase, merge, pr, repo, first, baseTip, base)
	}
	return merge, nil
}
