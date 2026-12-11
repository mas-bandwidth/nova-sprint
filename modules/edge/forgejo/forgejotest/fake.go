// Package forgejotest is a Forgejo instance in memory, for tests: an
// http.RoundTripper (no socket, no clock) that answers the part of
// Forgejo's /api/v1 the forgejo edge uses, and enforces on a merge what
// Forgejo enforces (routers/api/v1/repo/pull.go MergePullRequest,
// services/pull CheckPullBranchProtections), in Forgejo's order: the base's
// protection's required status checks must be success on the head ("Not
// all required status checks successful"); with block-on-outdated-branch
// the pull's stored behind-count must be 0 ("The head branch is behind the
// base branch"); the head must still be head_commit_id ("head out of
// date"). The behind-count is Forgejo's: computed when the pull is opened
// and again only by Recheck (Forgejo's background task after a push), never
// live, so it can be stale either way. A merge is a merge commit whose
// first parent is the base's tip as it is then.
package forgejotest

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Git is a repository's history as the fake reads it: a branch's tip,
// ancestry, a merge of head onto base's tip (the new tip, which the fake
// sets as base's tip) and a commit's tree.
type Git interface {
	Tip(branch string) (string, bool)
	IsAncestor(ancestor, descendant string) bool
	Merge(base, head string) (string, error)
	Tree(sha string) string
	Parents(sha string) []string
}

// Rule is a branch protection rule.
type Rule struct {
	Name          string
	StatusCheck   bool
	Contexts      []string
	BlockOutdated bool
	ApplyToAdmins bool
	Approvals     int
	SignedCommits bool
}

// Status is one commit status as Forgejo Actions posts it.
type Status struct {
	State, Context, TargetURL, Description string
}

// Pull is a pull request: its head and base branches, and once merged its
// merge commit.
type Pull struct {
	Number         int
	Head, Base     string
	Open, Merged   bool
	MergeCommitSHA string
	Checking       int  // merges answered "Please try again later" before it is mergeable
	Behind         bool // Forgejo's stored commits-behind > 0: set when opened and by Recheck only
}

// Repo is one repository.
type Repo struct {
	Admin, Push, Pull                    bool
	AllowMerge, AllowSquash, AllowRebase bool
	Rules                                []Rule
	Pulls                                []*Pull
	Statuses                             map[string][]Status // sha -> every status posted, oldest first
	Git                                  Git
	// NoProtectionRead answers 403 to a protection read (a seat that is
	// not a repository admin).
	NoProtectionRead bool
	// DefaultBranch is the repository's default branch ("" is main).
	DefaultBranch string
	// Merges is every merge the fake made: "<pr> <head sha> -> <merge sha>".
	Merges []string
}

// Server is the instance: its token, its repositories by owner/name, and
// every call made ("METHOD path").
type Server struct {
	mu     sync.Mutex
	Token  string
	Repos  map[string]*Repo
	Calls  []string
	Before func(method, path string) (int, string, bool) // a fault to answer instead (status, message, ok), or a window before the answer
	// MaxItems caps every list page below the limit asked (Forgejo's
	// MAX_RESPONSE_ITEMS); 0 is no cap. Lists say X-Total-Count.
	MaxItems int
	// Redirect, when set, answers every call 302 to it.
	Redirect string
}

// New is an empty instance that takes token.
func New(token string) *Server { return &Server{Token: token, Repos: map[string]*Repo{}} }

// Recheck recomputes the stored behind-count of every open pull of repo
// whose head branch is head ("" every one), as Forgejo's background task
// does after a push.
func (s *Server) Recheck(repo, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.Repos[repo]
	for _, pr := range r.Pulls {
		if pr.Open && (head == "" || pr.Head == head) {
			pr.Behind = behind_internal(r, pr)
		}
	}
}

// behind_internal is whether pr's head is behind its base, live.
func behind_internal(r *Repo, pr *Pull) bool {
	h, _ := r.Git.Tip(pr.Head)
	b, _ := r.Git.Tip(pr.Base)
	return !r.Git.IsAncestor(b, h)
}

// Post records a status on sha, as Actions posts one.
func (s *Server) Post(repo, sha string, st Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.Repos[repo]
	if r.Statuses == nil {
		r.Statuses = map[string][]Status{}
	}
	r.Statuses[sha] = append(r.Statuses[sha], st)
}

// CallsOf is the calls made so far.
func (s *Server) CallsOf() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.Calls)
}

type answer struct {
	status int
	body   any
	total  int // X-Total-Count, -1 none
}

func msg(status int, m string) answer { return answer{status, map[string]string{"message": m}, -1} }

func okJSON(body any) answer { return answer{200, body, -1} }

// RoundTrip answers one request. Before, when set, is called first and
// outside the server's lock, so it may make requests of its own (a test
// runs another landing in the window before a merge is answered).
func (s *Server) RoundTrip(req *http.Request) (*http.Response, error) {
	p := strings.TrimPrefix(req.URL.EscapedPath(), "/api/v1")
	s.mu.Lock()
	s.Calls = append(s.Calls, req.Method+" "+p)
	before, authorized := s.Before, req.Header.Get("Authorization") == "token "+s.Token
	s.mu.Unlock()
	var a answer
	fault := false
	if before != nil && authorized {
		if st, m, ok := before(req.Method, p); ok {
			a, fault = msg(st, m), true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !fault {
		a = s.answer_internal(req, p)
	}
	var raw []byte
	if a.body != nil {
		raw, _ = json.Marshal(a.body) // the fake's own values always encode
	}
	h := http.Header{"Content-Type": {"application/json"}}
	if a.total >= 0 {
		h.Set("X-Total-Count", strconv.Itoa(a.total))
	}
	if a.status == http.StatusFound {
		h.Set("Location", s.Redirect)
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(bytes.NewReader(raw)), Request: req}, nil
}

func (s *Server) answer_internal(req *http.Request, p string) answer {
	if s.Redirect != "" {
		return msg(http.StatusFound, "moved")
	}
	if req.Header.Get("Authorization") != "token "+s.Token {
		return msg(http.StatusUnauthorized, "token is required")
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i := range parts {
		parts[i], _ = url.PathUnescape(parts[i])
	}
	if len(parts) < 3 || parts[0] != "repos" {
		return msg(http.StatusNotFound, "not found")
	}
	name := parts[1] + "/" + parts[2]
	r, ok := s.Repos[name]
	if !ok {
		return msg(http.StatusNotFound, "repository not found")
	}
	rest, q := parts[3:], req.URL.Query()
	switch {
	case len(rest) == 0 && req.Method == http.MethodGet:
		return okJSON(map[string]any{"full_name": name, "default_branch": cmp.Or(r.DefaultBranch, "main"), "permissions": map[string]bool{"admin": r.Admin, "push": r.Push, "pull": r.Pull},
			"allow_merge_commits": r.AllowMerge, "allow_squash_merge": r.AllowSquash, "allow_rebase": r.AllowRebase})
	case len(rest) == 1 && rest[0] == "branch_protections" && req.Method == http.MethodGet:
		if r.NoProtectionRead {
			return msg(http.StatusForbidden, "user should be an owner or a collaborator with admin write of a repository")
		}
		out := []map[string]any{}
		for _, ru := range r.Rules {
			out = append(out, map[string]any{"rule_name": ru.Name, "branch_name": ru.Name, "enable_status_check": ru.StatusCheck, "status_check_contexts": ru.Contexts,
				"block_on_outdated_branch": ru.BlockOutdated, "apply_to_admins": ru.ApplyToAdmins, "required_approvals": ru.Approvals, "require_signed_commits": ru.SignedCommits})
		}
		return okJSON(out)
	case len(rest) >= 2 && rest[0] == "branches" && req.Method == http.MethodGet:
		// branches/* takes the branch's slashes as they are; an escaped
		// %2F is refused, as some proxies in front of Forgejo refuse it
		if strings.Contains(strings.ToLower(req.URL.EscapedPath()), "%2f") {
			return msg(http.StatusBadRequest, "an escaped slash in the path")
		}
		b := strings.Join(rest[1:], "/")
		tip, found := r.Git.Tip(b)
		if !found {
			return msg(http.StatusNotFound, "branch not found")
		}
		return okJSON(map[string]any{"name": b, "commit": map[string]string{"id": tip}})
	case len(rest) == 1 && rest[0] == "pulls" && req.Method == http.MethodGet:
		var open []any
		for _, pr := range r.Pulls {
			if pr.Open && (q.Get("state") != "open" || pr.Open) {
				open = append(open, s.pullJSON_internal(name, r, pr))
			}
		}
		return s.page_internal(open, q)
	case len(rest) == 1 && rest[0] == "pulls" && req.Method == http.MethodPost:
		var in struct{ Head, Base, Title, Body string }
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil || in.Head == "" || in.Base == "" {
			return msg(http.StatusUnprocessableEntity, "invalid pull request")
		}
		for _, pr := range r.Pulls {
			if pr.Open && pr.Head == in.Head && pr.Base == in.Base {
				return msg(http.StatusConflict, "pull request already exists for these targets")
			}
		}
		if _, ok := r.Git.Tip(in.Head); !ok {
			return msg(http.StatusNotFound, "head branch does not exist")
		}
		pr := &Pull{Number: len(r.Pulls) + 1, Head: in.Head, Base: in.Base, Open: true}
		pr.Behind = behind_internal(r, pr) // computed when opened (services/pull NewPullRequest)
		r.Pulls = append(r.Pulls, pr)
		return answer{201, s.pullJSON_internal(name, r, pr), -1}
	case len(rest) == 2 && rest[0] == "pulls" && req.Method == http.MethodGet:
		if pr := pull_internal(r, rest[1]); pr != nil {
			return okJSON(s.pullJSON_internal(name, r, pr))
		}
		return msg(http.StatusNotFound, "pull request not found")
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "merge" && req.Method == http.MethodPost:
		return s.merge_internal(req, r, pull_internal(r, rest[1]))
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "statuses" && req.Method == http.MethodGet:
		var all []any
		for i, st := range r.Statuses[rest[1]] {
			all = append(all, map[string]any{"id": i + 1, "status": st.State, "context": st.Context, "target_url": st.TargetURL, "description": st.Description})
		}
		slices.Reverse(all) // newest first, as Forgejo lists them
		return s.page_internal(all, q)
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "pull" && req.Method == http.MethodGet:
		for _, pr := range r.Pulls {
			if pr.Merged && pr.MergeCommitSHA == rest[1] {
				return okJSON(s.pullJSON_internal(name, r, pr))
			}
		}
		return msg(http.StatusNotFound, "pull request not found")
	case len(rest) == 3 && rest[0] == "git" && rest[1] == "commits" && req.Method == http.MethodGet:
		var parents []map[string]string
		for _, p := range r.Git.Parents(rest[2]) {
			parents = append(parents, map[string]string{"sha": p})
		}
		return okJSON(map[string]any{"sha": rest[2], "parents": parents, "commit": map[string]any{"tree": map[string]string{"sha": r.Git.Tree(rest[2])}}})
	}
	return msg(http.StatusNotFound, "not found")
}

func pull_internal(r *Repo, n string) *Pull {
	i, err := strconv.Atoi(n)
	if err != nil || i < 1 || i > len(r.Pulls) {
		return nil
	}
	return r.Pulls[i-1]
}

// page_internal is one page of all, the limit asked capped at MaxItems,
// with the whole list's length as X-Total-Count.
func (s *Server) page_internal(all []any, q url.Values) answer {
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, _ := strconv.Atoi(q.Get("page"))
	limit, page = max(limit, 1), max(page, 1)
	if s.MaxItems > 0 {
		limit = min(limit, s.MaxItems)
	}
	lo := min((page-1)*limit, len(all))
	out := all[lo:min(lo+limit, len(all))]
	if out == nil {
		out = []any{}
	}
	return answer{200, out, len(all)}
}

func (s *Server) pullJSON_internal(name string, r *Repo, pr *Pull) map[string]any {
	head, _ := r.Git.Tip(pr.Head)
	base, _ := r.Git.Tip(pr.Base)
	state := "open"
	if !pr.Open {
		state = "closed"
	}
	return map[string]any{"number": pr.Number, "html_url": fmt.Sprintf("https://forgejo.test/%s/pulls/%d", name, pr.Number), "state": state,
		"mergeable": pr.Checking == 0, "merged": pr.Merged, "merge_commit_sha": pr.MergeCommitSHA,
		"head": map[string]any{"ref": pr.Head, "sha": head, "repo": map[string]string{"full_name": name}},
		"base": map[string]any{"ref": pr.Base, "sha": base, "repo": map[string]string{"full_name": name}}}
}

// newest is each context's newest status on sha.
func newest_internal(r *Repo, sha string) map[string]Status {
	out := map[string]Status{}
	for _, st := range r.Statuses[sha] {
		out[st.Context] = st
	}
	return out
}

// rule is the protection that covers branch: the exact rule, else the
// first glob that matches.
func rule_internal(r *Repo, branch string) (Rule, bool) {
	for _, ru := range r.Rules {
		if ru.Name == branch {
			return ru, true
		}
	}
	for _, ru := range r.Rules {
		if ok, _ := path.Match(ru.Name, branch); ok {
			return ru, true
		}
	}
	return Rule{}, false
}

func (s *Server) merge_internal(req *http.Request, r *Repo, pr *Pull) answer {
	if pr == nil || !pr.Open {
		return msg(http.StatusNotFound, "")
	}
	if !r.Push && !r.Admin {
		return msg(http.StatusMethodNotAllowed, "User not allowed to merge PR")
	}
	var in struct {
		Do           string
		HeadCommitID string `json:"head_commit_id"`
		ForceMerge   bool   `json:"force_merge"`
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil || in.Do == "" {
		return msg(http.StatusUnprocessableEntity, "Do is required")
	}
	if pr.Checking > 0 {
		pr.Checking--
		return msg(http.StatusMethodNotAllowed, "Please try again later")
	}
	head, _ := r.Git.Tip(pr.Head)
	if ru, ok := rule_internal(r, pr.Base); ok && !(in.ForceMerge && r.Admin && !ru.ApplyToAdmins) {
		if ru.StatusCheck {
			got := newest_internal(r, head)
			for _, c := range ru.Contexts {
				if got[c].State != "success" {
					return msg(http.StatusMethodNotAllowed, "not allowed to merge [reason: Not all required status checks successful]")
				}
			}
		}
		if ru.BlockOutdated && pr.Behind { // the stored count, as Forgejo reads it: possibly stale
			return msg(http.StatusMethodNotAllowed, "not allowed to merge [reason: The head branch is behind the base branch]")
		}
	}
	if in.HeadCommitID != "" && in.HeadCommitID != head {
		return msg(http.StatusConflict, "head out of date")
	}
	sha, err := r.Git.Merge(pr.Base, head)
	if err != nil {
		return msg(http.StatusConflict, "merge push out of date: "+err.Error())
	}
	pr.Open, pr.Merged, pr.MergeCommitSHA = false, true, sha
	r.Merges = append(r.Merges, fmt.Sprintf("%d %s -> %s", pr.Number, head, sha))
	return okJSON(nil)
}

// MapGit is a Git in memory: commits with their parents, branches.
type MapGit struct {
	Parent   map[string][]string // sha -> its parents, first parent first
	Branches map[string]string
	n        int
}

// NewMapGit is a history of one commit, root, the tip of base.
func NewMapGit(base string) (*MapGit, string) {
	g := &MapGit{Parent: map[string][]string{}, Branches: map[string]string{}}
	root := g.Commit()
	g.Branches[base] = root
	return g, root
}

// Commit adds a commit with parents and returns its sha.
func (g *MapGit) Commit(parents ...string) string {
	g.n++
	sum := sha256.Sum256(fmt.Appendf(nil, "commit %d %v", g.n, parents))
	sha := hex.EncodeToString(sum[:])[:40]
	g.Parent[sha] = parents
	return sha
}

// Tip is branch's tip.
func (g *MapGit) Tip(b string) (string, bool) { sha, ok := g.Branches[b]; return sha, ok }

// IsAncestor is whether a is d or reachable from it.
func (g *MapGit) IsAncestor(a, d string) bool {
	if a == "" || d == "" {
		return false
	}
	seen := map[string]bool{}
	stack := []string{d}
	for len(stack) > 0 {
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if c == a {
			return true
		}
		if !seen[c] {
			seen[c] = true
			stack = append(stack, g.Parent[c]...)
		}
	}
	return false
}

// Merge makes a merge commit of base's tip and head and sets base to it.
func (g *MapGit) Merge(base, head string) (string, error) {
	tip, ok := g.Branches[base]
	if !ok {
		return "", fmt.Errorf("no branch %s", base)
	}
	sha := g.Commit(tip, head)
	g.Branches[base] = sha
	return sha, nil
}

// Parents is sha's parents.
func (g *MapGit) Parents(sha string) []string { return slices.Clone(g.Parent[sha]) }

// Tree is sha's tree: its own sha (every commit its own tree).
func (g *MapGit) Tree(sha string) string { return "tree-" + sha }
