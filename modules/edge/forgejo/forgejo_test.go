package forgejo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo/forgejotest"
)

const (
	api   = "https://forge.example/api/v1"
	tok   = "tok-SECRET-0123456789abcdef"
	repo  = "https://forge.example/o/r.git"
	owner = "o/r"
)

// world is one instance holding o/r with base main, protected the way the
// landing needs (required check ci / test (pull_request), outdated blocked),
// and a client of it as seat tok. The clock starts at 1000 and never moves
// unless the test moves it; sleeps are recorded, never slept.
type world struct {
	t      *testing.T
	srv    *forgejotest.Server
	r      *forgejotest.Repo
	git    *forgejotest.MapGit
	root   string
	c      *Client
	now    int64
	sleeps []time.Duration
}

const check = "ci / test (pull_request)"

func newWorld(t *testing.T) *world {
	t.Helper()
	g, root := forgejotest.NewMapGit("main")
	srv := forgejotest.New(tok)
	r := &forgejotest.Repo{Push: true, Pull: true, Admin: true, AllowMerge: true, Git: g,
		Rules: []forgejotest.Rule{{Name: "main", StatusCheck: true, Contexts: []string{check}, BlockOutdated: true, ApplyToAdmins: true}}}
	srv.Repos[owner] = r
	w := &world{t: t, srv: srv, r: r, git: g, root: root, now: 1000}
	c, err := New(Config{API: api, Token: tok, TokenName: "FORGEJO_TOKEN_FORGE_EXAMPLE", Transport: srv,
		Now: func() int64 { return w.now }, Sleep: func(_ context.Context, d time.Duration) error { w.sleeps = append(w.sleeps, d); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	w.c = c
	return w
}

// branch is a new commit on top of parents, pushed as branch b.
func (w *world) branch(b string, parents ...string) string {
	sha := w.git.Commit(parents...)
	w.git.Branches[b] = sha
	return sha
}

func (w *world) green(sha string) {
	w.srv.Post(owner, sha, forgejotest.Status{State: "success", Context: check, Description: "Successful in 3s"})
}

func noToken(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), tok) {
		t.Fatalf("an error carries the token: %v", err)
	}
}

func TestTokenEnvNamesTheInstance(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://robothub.robotgamedevelopers.ai/api/v1":  "FORGEJO_TOKEN_ROBOTHUB_ROBOTGAMEDEVELOPERS_AI",
		"https://mashub.mas-bandwidth.com/api/v1/":        "FORGEJO_TOKEN_MASHUB_MAS_BANDWIDTH_COM",
		"https://git.example:3000/forgejo/api/v1":         "FORGEJO_TOKEN_GIT_EXAMPLE_3000",
		"https://RoboHub.Example/api/v1":                  "FORGEJO_TOKEN_ROBOHUB_EXAMPLE",
		"https://robothub.robotgamedevelopers.ai/api/v1/": "FORGEJO_TOKEN_ROBOTHUB_ROBOTGAMEDEVELOPERS_AI",
	} {
		got, err := TokenEnv(in)
		if err != nil || got != want {
			t.Errorf("TokenEnv(%q) = %q, %v; want %q", in, got, err, want)
		}
		if !IsTokenEnv(got) {
			t.Errorf("IsTokenEnv(%q) is false", got)
		}
	}
	for _, name := range []string{"FORGEJO_TOKEN_", "GH_GATE_TOKEN", "FORGEJO_TOKEN_a", "FORGEJO_TOKEN_X-Y"} {
		if IsTokenEnv(name) {
			t.Errorf("IsTokenEnv(%q) is true", name)
		}
	}
}

func TestCheckAPIRefusesWhatIsNotAnAPIBase(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":                                     "no API base",
		"http://forge.example/api/v1":          "is not https",
		"https://forge.example":                "does not end in api/v1",
		"https://forge.example/o/r.git":        "does not end in api/v1",
		"https://u:p@forge.example/api/v1":     "has a user",
		"https://forge.example/api/v1?x=1":     "has a user, query",
		"forge.example/api/v1":                 "is not https",
		"https://forge.example/api/v1#section": "fragment",
	} {
		err := CheckAPI(in)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "https://<host>/api/v1") {
			t.Errorf("CheckAPI(%q) = %v; want a refusal saying %q and the form", in, err, want)
		}
	}
	if err := CheckAPI("https://forge.example/sub/api/v1"); err != nil {
		t.Errorf("an instance under a path is refused: %v", err)
	}
}

func TestSeatRefusesAMissingTokenNamingItsVariable(t *testing.T) {
	t.Parallel()
	env := map[string]string{"FORGEJO_TOKEN_OTHER_EXAMPLE": tok}
	name, token, err := Seat(api, func(k string) string { return env[k] })
	var miss *MissingTokenError
	if !errors.As(err, &miss) || name != "FORGEJO_TOKEN_FORGE_EXAMPLE" || token != "" {
		t.Fatalf("Seat = %q, %q, %v; want the missing FORGEJO_TOKEN_FORGE_EXAMPLE", name, token, err)
	}
	for _, s := range []string{err.Error(), miss.Fix()} {
		if !strings.Contains(s, "FORGEJO_TOKEN_FORGE_EXAMPLE") || strings.Contains(s, tok) {
			t.Fatalf("the refusal does not name the variable, or names a token: %s", s)
		}
	}
	if !strings.Contains(miss.Fix(), "nova-secrets exec --only FORGEJO_TOKEN_FORGE_EXAMPLE") || !strings.Contains(miss.Fix(), "sprint-run's keys") {
		t.Fatalf("the fix is not one a cold reader can follow: %s", miss.Fix())
	}
	env["FORGEJO_TOKEN_FORGE_EXAMPLE"] = " " + tok + "\n"
	if _, token, err = Seat(api, func(k string) string { return env[k] }); err != nil || token != tok {
		t.Fatalf("Seat with the token = %q, %v", token, err)
	}
	if _, err := New(Config{API: api}); !errors.As(err, &miss) {
		t.Fatalf("New with no token = %v; want MissingTokenError", err)
	}
}

func TestRepoPathFromCloneAddresses(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://robothub.example/robotgamedevelopers/nova-stella.git": "robotgamedevelopers/nova-stella",
		"ssh://git@git-robot:2222/robotgamedevelopers/nova-stella.git": "robotgamedevelopers/nova-stella",
		"git@git-robot:robotgamedevelopers/nova-stella.git":            "robotgamedevelopers/nova-stella",
		"o/r": "o/r",
	} {
		if got, err := RepoPath(in); err != nil || got != want {
			t.Errorf("RepoPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"https://forge.example/r.git", "/srv/git/r.git", "https://forge.example/a/b/c.git", ""} {
		if _, err := RepoPath(in); err == nil || !strings.Contains(err.Error(), "names no <owner>/<repo>") {
			t.Errorf("RepoPath(%q) = %v; want a refusal", in, err)
		}
	}
}

func TestEveryCallCarriesTheTokenInItsHeaderOnly(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.srv.Token = "another"
	err := w.c.CanAct(t.Context(), repo)
	if err == nil || !strings.Contains(err.Error(), "was refused by forge.example (HTTP 401)") {
		t.Fatalf("a wrong token: %v", err)
	}
	noToken(t, err)
	// an answer that echoes the token is redacted
	w.srv.Token = tok
	w.srv.Before = func(string, string) (int, string, bool) { return 500, "boom " + tok, true }
	_, _, err = w.c.PR(t.Context(), repo, "h", "main")
	if err == nil || !strings.Contains(err.Error(), "HTTP 500: boom <redacted>") {
		t.Fatalf("an echoed token: %v", err)
	}
	noToken(t, err)
	for _, c := range w.srv.CallsOf() {
		if strings.Contains(c, tok) {
			t.Fatalf("the token is in a request path: %s", c)
		}
	}
}

func TestCanAct(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if err := w.c.CanAct(t.Context(), repo); err != nil {
		t.Fatalf("a seat with push: %v", err)
	}
	w.r.Push, w.r.Admin = false, false
	if err := w.c.CanAct(t.Context(), repo); err == nil || !strings.Contains(err.Error(), "has no write permission on "+repo) {
		t.Fatalf("a read-only seat: %v", err)
	}
	if err := w.c.CanAct(t.Context(), "https://forge.example/o/missing.git"); err == nil || !strings.Contains(err.Error(), "cannot see https://forge.example/o/missing.git") {
		t.Fatalf("an unseen repository: %v", err)
	}
}

func TestProtectionIsTheLandingsGate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p, ok, err := w.c.Protection(t.Context(), repo, "main")
	if err != nil || !ok || GateProblem(p, ok) != "" || p.Contexts[0] != check {
		t.Fatalf("main: %+v %v %v (%s)", p, ok, err, GateProblem(p, ok))
	}
	if checks, err := w.c.RequiredChecks(t.Context(), repo, "main"); err != nil || len(checks) != 1 || checks[0] != check {
		t.Fatalf("RequiredChecks = %v, %v", checks, err)
	}
	w.r.Rules = []forgejotest.Rule{{Name: "release/*", StatusCheck: true, Contexts: []string{check}}}
	p, ok, err = w.c.Protection(t.Context(), repo, "release/1")
	if err != nil || !ok || p.Rule != "release/*" || GateProblem(p, ok) != "its protection rule release/* does not block the merge of an outdated branch" {
		t.Fatalf("a glob rule: %+v %v %v %q", p, ok, err, GateProblem(p, ok))
	}
	p, ok, err = w.c.Protection(t.Context(), repo, "main")
	if err != nil || ok || GateProblem(p, ok) != "no branch protection rule covers it" {
		t.Fatalf("an unprotected base: %+v %v %v", p, ok, err)
	}
	w.r.Rules = []forgejotest.Rule{{Name: "main", BlockOutdated: true}}
	p, ok, _ = w.c.Protection(t.Context(), repo, "main")
	if GateProblem(p, ok) != "its protection rule main requires no status check" {
		t.Fatalf("no required check: %q", GateProblem(p, ok))
	}
	w.r.NoProtectionRead = true
	if _, _, err = w.c.Protection(t.Context(), repo, "main"); err == nil || !strings.Contains(err.Error(), "repository admins only") {
		t.Fatalf("a seat that is not an admin: %v", err)
	}
}

func TestPROpensAndFinds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head := w.branch("sprint/s/c1", w.root)
	if _, ok, err := w.c.PR(t.Context(), repo, "sprint/s/c1", "main"); ok || err != nil {
		t.Fatalf("no PR yet: %v %v", ok, err)
	}
	pr, err := w.c.OpenPR(t.Context(), repo, "sprint/s/c1", "main", "s: land 1 card(s)", "b")
	if err != nil || pr.Number != 1 || pr.HeadSHA != head || pr.State != "OPEN" || pr.Mergeable != "MERGEABLE" {
		t.Fatalf("OpenPR = %+v, %v", pr, err)
	}
	again, err := w.c.OpenPR(t.Context(), repo, "sprint/s/c1", "main", "t", "b") // one exists: it is the answer
	if err != nil || again.Number != 1 {
		t.Fatalf("OpenPR again = %+v, %v", again, err)
	}
	// the one PR is found past a full page of others
	for i := range PageLimit + 3 {
		b := fmt.Sprintf("other/%d", i)
		w.branch(b, w.root)
		w.r.Pulls = append(w.r.Pulls, &forgejotest.Pull{Number: len(w.r.Pulls) + 1, Head: b, Base: "main", Open: true})
	}
	w.r.Pulls[0], w.r.Pulls[len(w.r.Pulls)-1] = w.r.Pulls[len(w.r.Pulls)-1], w.r.Pulls[0]
	got, ok, err := w.c.PR(t.Context(), repo, "sprint/s/c1", "main")
	if err != nil || !ok || got.HeadSHA != head {
		t.Fatalf("PR past a page = %+v %v %v", got, ok, err)
	}
	w.r.Pulls[len(w.r.Pulls)-1].Checking = 1
	if got, _, _ = w.c.PR(t.Context(), repo, "sprint/s/c1", "main"); got.Mergeable != "UNKNOWN" {
		t.Fatalf("a pull Forgejo is still checking reads %q, not UNKNOWN", got.Mergeable)
	}
}

func TestChecksReadsTheNewestStatusOfEachContext(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := w.branch("x", w.root)
	post := func(state, ctx, desc string) {
		w.srv.Post(owner, sha, forgejotest.Status{State: state, Context: ctx, Description: desc, TargetURL: "https://forge.example/o/r/actions/runs/7/jobs/0"})
	}
	read := func() forge.CheckRollup {
		t.Helper()
		got, err := w.c.Checks(t.Context(), repo, []string{sha})
		if err != nil {
			t.Fatal(err)
		}
		return got[sha]
	}
	if r := read(); r.State != forge.CheckAbsent {
		t.Fatalf("no status: %+v", r)
	}
	post("skipped", "ci / docs (pull_request)", "Has been skipped")
	if r := read(); r.State != forge.CheckAbsent || !strings.Contains(r.Reason, "skipped") {
		t.Fatalf("skipped alone is no verdict: %+v", r)
	}
	post("pending", check, "Waiting to run")
	if r := read(); r.State != forge.CheckPending || !r.Waiting || r.Pending != 1 {
		t.Fatalf("pending: %+v", r)
	}
	post("success", check, "Successful in 3s")
	if r := read(); r.State != forge.CheckGreen || len(r.Ran) != 2 {
		t.Fatalf("the newest status wins, green: %+v", r)
	}
	post("failure", "ci / lint (pull_request)", "Failing after 9s")
	r := read()
	if r.State != forge.CheckRed || r.Failing[0] != "ci / lint (pull_request)" || r.Waiting || !strings.Contains(r.URL, "/actions/runs/7") {
		t.Fatalf("red: %+v", r)
	}
	post("pending", "ci / slow (pull_request)", "Has started running")
	if r = read(); r.State != forge.CheckRed || !r.Waiting {
		t.Fatalf("red, others still running: %+v", r)
	}
	// a cancelled job (Actions posts failure) and an error are faults: no verdict
	sha2 := w.branch("y", w.root)
	w.srv.Post(owner, sha2, forgejotest.Status{State: "failure", Context: check, Description: "Has been cancelled"})
	w.srv.Post(owner, sha2, forgejotest.Status{State: "error", Context: "ext", Description: "x"})
	w.srv.Post(owner, sha2, forgejotest.Status{State: "success", Context: "app-everywhere (not verified: 1 timed out at 2m)"})
	got, err := w.c.Checks(t.Context(), repo, []string{sha2})
	if err != nil || got[sha2].State != forge.CheckFault || len(got[sha2].Failing) != 3 {
		t.Fatalf("faults: %+v %v", got[sha2], err)
	}
	fails, err := w.c.Failures(t.Context(), repo, sha2)
	if err != nil || len(fails) != 3 || fails[0].Stop != "cancelled" || fails[1].Stop != "" || fails[2].Stop != "not verified: 1 timed out at 2m" {
		t.Fatalf("Failures = %+v, %v", fails, err)
	}
	if _, err := w.c.Checks(t.Context(), repo, []string{"abc"}); err == nil {
		t.Fatal("a short sha is read")
	}
}

func TestChecksReadsEveryPage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := w.branch("x", w.root)
	w.srv.Post(owner, sha, forgejotest.Status{State: "failure", Context: "old", Description: "Failing after 1s"})
	for i := range PageLimit + 5 {
		w.srv.Post(owner, sha, forgejotest.Status{State: "success", Context: fmt.Sprintf("c%d", i)})
	}
	got, err := w.c.Checks(t.Context(), repo, []string{sha})
	if err != nil || got[sha].State != forge.CheckRed || len(got[sha].Ran) != PageLimit+6 {
		t.Fatalf("a red on the last page: %+v %v", got[sha], err)
	}
}

func TestMergeOnlyAsTheProtectionAllows(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head := w.branch("sprint/s/c1", w.root)
	pr, err := w.c.OpenPR(t.Context(), repo, "sprint/s/c1", "main", "t", "b")
	if err != nil {
		t.Fatal(err)
	}
	// required check not green: Forgejo refuses, and it is no base move
	_, err = w.c.MergeOnto(t.Context(), repo, pr.Number, head, "main", w.root)
	if err == nil || errors.Is(err, forge.ErrBehind) || !strings.Contains(err.Error(), "Not all required status checks successful") {
		t.Fatalf("a merge with its check not green: %v", err)
	}
	w.green(head)
	// the base moved (another landing merged): Forgejo's stored count has
	// not caught up, so Merge alone would merge; MergeOnto reads the base
	// live under its lock and refuses before the merge call
	moved := w.git.Commit(w.root)
	w.git.Branches["main"] = moved
	n := len(w.srv.CallsOf())
	_, err = w.c.MergeOnto(t.Context(), repo, pr.Number, head, "main", w.root)
	if !errors.Is(err, forge.ErrBehind) || slices.ContainsFunc(w.srv.CallsOf()[n:], func(c string) bool { return strings.HasSuffix(c, "/merge") }) {
		t.Fatalf("a merge onto a moved base: %v (calls %v); want ErrBehind and no merge call", err, w.srv.CallsOf()[n:])
	}
	// once Forgejo rechecks, its own block says so too
	w.srv.Recheck(owner, "")
	if _, err = w.c.Merge(t.Context(), repo, pr.Number, head); !errors.Is(err, forge.ErrBehind) {
		t.Fatalf("Forgejo's outdated block after its recheck: %v", err)
	}
	// the head moved after the gate: head out of date
	w.git.Branches["main"] = w.root
	w.srv.Recheck(owner, "")
	newer := w.branch("sprint/s/c1", head)
	w.green(newer)
	_, err = w.c.MergeOnto(t.Context(), repo, pr.Number, head, "main", w.root)
	if err == nil || errors.Is(err, forge.ErrBehind) || !strings.Contains(err.Error(), "HTTP 409: head out of date") {
		t.Fatalf("a merge at a head the branch left: %v", err)
	}
	// still checking twice, then merged at the gated head, onto the gated tip
	w.r.Pulls[0].Checking = 2
	sha, err := w.c.MergeOnto(t.Context(), repo, pr.Number, newer, "main", w.root)
	if err != nil || sha != w.git.Branches["main"] || len(w.sleeps) != 2 || w.r.Merges[0] != fmt.Sprintf("1 %s -> %s", newer, sha) || w.git.Parent[sha][0] != w.root {
		t.Fatalf("MergeOnto = %q, %v (sleeps %v, merges %v)", sha, err, w.sleeps, w.r.Merges)
	}
	// BasePR: the merged pull is the base tip's, its head's tree not the tip's
	bp, ok, err := w.c.BasePR(t.Context(), repo, sha)
	if err != nil || !ok || bp.Number != 1 || bp.HeadSHA != newer || bp.SameTree {
		t.Fatalf("BasePR = %+v %v %v", bp, ok, err)
	}
	if _, ok, err := w.c.BasePR(t.Context(), repo, w.root); ok || err != nil {
		t.Fatalf("a pushed tip has no base PR: %v %v", ok, err)
	}
}

// Forgejo still checking past mergeTries is ErrNotYet (pending), never a refusal.
func TestMergeStillCheckingIsNotYet(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head := w.branch("h", w.root)
	w.green(head)
	pr, _ := w.c.OpenPR(t.Context(), repo, "h", "main", "t", "b")
	w.r.Pulls[0].Checking = mergeTries + 1
	if _, err := w.c.MergeOnto(t.Context(), repo, pr.Number, head, "main", w.root); !errors.Is(err, forge.ErrNotYet) {
		t.Fatalf("still checking: %v; want ErrNotYet", err)
	}
}

// A merge outside this process that lands between MergeOnto's live read
// and Forgejo's merge: the merge happens onto a tip the gate never saw,
// and MergeOnto says so (ErrMergedOffBase) with the merge's sha.
func TestMergeOffTheGatedBaseIsAnIncident(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head := w.branch("h", w.root)
	w.green(head)
	pr, _ := w.c.OpenPR(t.Context(), repo, "h", "main", "t", "b")
	var outside string
	w.srv.Before = func(method, p string) (int, string, bool) {
		if method == "POST" && strings.HasSuffix(p, "/merge") && outside == "" {
			outside = w.git.Commit(w.root)
			w.git.Branches["main"] = outside
		}
		return 0, "", false
	}
	sha, err := w.c.MergeOnto(t.Context(), repo, pr.Number, head, "main", w.root)
	var oe *forge.OffBaseError
	if !errors.Is(err, forge.ErrMergedOffBase) || !errors.As(err, &oe) || sha == "" || w.git.Parent[sha][0] != outside ||
		*oe != (forge.OffBaseError{Merge: sha, Base: "main", Parent: outside, Gated: w.root}) || !strings.Contains(oe.Incident(), "INCIDENT merge "+sha+" landed on main onto "+outside+", not the gated tip "+w.root) {
		t.Fatalf("MergeOnto = %q, %v; want the merge and its OffBaseError", sha, err)
	}
}

// Two landings onto one base in this process merge one at a time: the
// second, gated on the same tip, reads the base live under the lock after
// the first merged and is refused before its merge call.
func TestMergeOntoIsSerialPerBase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a, b := w.branch("a", w.root), w.branch("b", w.root)
	w.green(a)
	w.green(b)
	pa, _ := w.c.OpenPR(t.Context(), repo, "a", "main", "t", "b")
	pb, _ := w.c.OpenPR(t.Context(), repo, "b", "main", "t", "b")
	if _, err := w.c.MergeOnto(t.Context(), repo, pa.Number, a, "main", w.root); err != nil {
		t.Fatal(err)
	}
	if _, err := w.c.MergeOnto(t.Context(), repo, pb.Number, b, "main", w.root); !errors.Is(err, forge.ErrBehind) {
		t.Fatalf("the second landing on the same gated tip: %v; want ErrBehind", err)
	}
	if len(w.r.Merges) != 1 {
		t.Fatalf("merges %v", w.r.Merges)
	}
}

func TestMergeStyleAndRefusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.r.AllowMerge, w.r.AllowSquash = false, true
	head := w.branch("h", w.root)
	w.green(head)
	pr, _ := w.c.OpenPR(t.Context(), repo, "h", "main", "t", "b")
	if _, err := w.c.MergeOnto(t.Context(), repo, pr.Number, head, "main", w.root); err != nil {
		t.Fatal(err)
	}
	w2 := newWorld(t)
	w2.r.AllowMerge, w2.r.AllowRebase = false, true // rebase only: no first parent to check
	if _, err := w2.c.Merge(t.Context(), repo, 1, w2.root); err == nil || !strings.Contains(err.Error(), "allows neither merge commits nor squash merges") {
		t.Fatalf("rebase only: %v", err)
	}
	if _, err := w2.c.Merge(t.Context(), repo, 0, w2.root); err == nil {
		t.Fatal("pr 0 merged")
	}
	if _, err := w2.c.MergeOnto(t.Context(), repo, 1, w2.root, "", ""); err == nil {
		t.Fatal("MergeOnto with no gated base")
	}
}

// An instance whose MAX_RESPONSE_ITEMS is below the limit asked answers
// every page short: the reads go on until X-Total-Count is read (a red
// on page 2 is found), and so do they with no count, until an empty page.
func TestListsReadPastShortPages(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.srv.MaxItems = 7
	sha := w.branch("x", w.root)
	w.srv.Post(owner, sha, forgejotest.Status{State: "failure", Context: "early", Description: "Failing after 1s"})
	for i := range 10 {
		w.srv.Post(owner, sha, forgejotest.Status{State: "success", Context: fmt.Sprintf("c%d", i)})
	}
	got, err := w.c.Checks(t.Context(), repo, []string{sha})
	if err != nil || got[sha].State != forge.CheckRed || len(got[sha].Ran) != 11 {
		t.Fatalf("a red on page 2 of short pages: %+v %v", got[sha], err)
	}
	for i := range 9 {
		b := fmt.Sprintf("o%d", i)
		w.branch(b, w.root)
		w.r.Pulls = append(w.r.Pulls, &forgejotest.Pull{Number: len(w.r.Pulls) + 1, Head: b, Base: "main", Open: true})
	}
	if _, ok, err := w.c.PR(t.Context(), repo, "o8", "main"); !ok || err != nil {
		t.Fatalf("a pull on page 2 of short pages: %v %v", ok, err)
	}
	if !lastPage_internal(0, 3, -1) || lastPage_internal(7, 7, -1) || !lastPage_internal(4, 11, 11) || lastPage_internal(7, 7, 11) {
		t.Fatal("lastPage_internal")
	}
}

// A redirect is never followed: the token goes to the API's own address only.
func TestNoRedirectIsFollowed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.srv.Redirect = "https://elsewhere.example/api/v1/repos/o/r"
	err := w.c.CanAct(t.Context(), repo)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 302 || len(w.srv.CallsOf()) != 1 {
		t.Fatalf("a redirect: %v (calls %v)", err, w.srv.CallsOf())
	}
}

// Forgejo's rule matching: a plain name in any case; a gobwas glob with /
// as the separator.
func TestRuleMatchesAsForgejo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rule, branch string
		want         bool
	}{
		{"main", "main", true}, {"Main", "main", true}, {"main", "main2", false},
		{"release/*", "release/1", true}, {"release/*", "release/1/x", false}, {"release/**", "release/1/x", true},
		{"v?", "v1", true}, {"v?", "v10", false}, {"{main,dev}", "dev", true}, {"{main,dev}", "test", false},
		{"rel-[0-9]", "rel-5", true}, {"rel-[!0-9]", "rel-5", false}, {"*", "a/b", false}, {"**", "a/b", true}, {"[oops", "[oops", false},
	} {
		if got := RuleMatches(c.rule, c.branch); got != c.want {
			t.Errorf("RuleMatches(%q, %q) = %v", c.rule, c.branch, got)
		}
	}
	w := newWorld(t)
	w.r.Rules = []forgejotest.Rule{{Name: "*", StatusCheck: true, Contexts: []string{"glob"}}, {Name: "MAIN", StatusCheck: true, Contexts: []string{check}, BlockOutdated: true}}
	p, ok, err := w.c.Protection(t.Context(), repo, "main")
	if err != nil || !ok || p.Rule != "MAIN" {
		t.Fatalf("a plain rule before a glob: %+v %v %v", p, ok, err)
	}
}

func TestGateWarningsAndDefaultBranch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.r.Rules[0].Approvals, w.r.Rules[0].SignedCommits = 1, true
	p, ok, _ := w.c.Protection(t.Context(), repo, "main")
	ws := GateWarnings(p)
	if !ok || GateProblem(p, ok) != "" || len(ws) != 2 || !strings.Contains(ws[0], "requires 1 approvals") || !strings.Contains(ws[1], "signed commits") {
		t.Fatalf("warnings %v", ws)
	}
	w.r.DefaultBranch = "trunk"
	if b, err := w.c.DefaultBranch(t.Context(), repo); err != nil || b != "trunk" {
		t.Fatalf("DefaultBranch = %q, %v", b, err)
	}
}

func TestRateLimitRestsTheSeat(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.srv.Before = func(string, string) (int, string, bool) { return 429, "rate limit", true }
	_, _, err := w.c.PR(t.Context(), repo, "h", "main")
	var fe *forge.FaultError
	if !errors.As(err, &fe) || fe.Kind != forge.FaultRateLimit || fe.RetryAfter != 1000+DefaultRateLimitRestSec {
		t.Fatalf("a 429: %v", err)
	}
	w.srv.Before = nil
	n := len(w.srv.CallsOf())
	if _, _, err = w.c.PR(t.Context(), repo, "h", "main"); !errors.As(err, &fe) || len(w.srv.CallsOf()) != n {
		t.Fatalf("a resting seat called Forgejo: %v", err)
	}
	w.now += DefaultRateLimitRestSec
	if _, _, err = w.c.PR(t.Context(), repo, "h", "main"); err != nil {
		t.Fatalf("after the rest: %v", err)
	}
}

func TestRunsHaveNoAPI(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if runs, err := w.c.Runs(t.Context(), repo); runs != nil || err != nil {
		t.Fatal(runs, err)
	}
	if runs, err := w.c.RunsAt(t.Context(), repo, "b", w.root); runs != nil || err != nil {
		t.Fatal(runs, err)
	}
	if !errors.Is(w.c.CancelRun(t.Context(), repo, 1), ErrNoRunAPI) || !errors.Is(w.c.RerunFailed(t.Context(), repo, 1), ErrNoRunAPI) {
		t.Fatal("a run cancelled or rerun")
	}
	if _, err := w.c.FailedLines(t.Context(), repo, "https://forge.example/o/r/actions/runs/7/jobs/0"); err == nil || !strings.Contains(err.Error(), "/actions/runs/7/jobs/0") {
		t.Fatalf("FailedLines: %v", err)
	}
	if len(w.srv.CallsOf()) != 0 {
		t.Fatalf("calls made: %v", w.srv.CallsOf())
	}
}

// A base with a slash (a stream branch sprint/<ws>) is read live with its
// slash as it is, never %2F, which some proxies refuse (the fake does).
func TestMergeOntoABaseWithASlash(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	base := "sprint/ws"
	w.git.Branches[base] = w.root
	w.r.Rules = append(w.r.Rules, forgejotest.Rule{Name: "sprint/*", StatusCheck: true, Contexts: []string{check}, BlockOutdated: true})
	head := w.branch("h", w.root)
	w.green(head)
	pr, err := w.c.OpenPR(t.Context(), repo, "h", base, "t", "b")
	if err != nil {
		t.Fatal(err)
	}
	sha, err := w.c.MergeOnto(t.Context(), repo, pr.Number, head, base, w.root)
	if err != nil || w.git.Branches[base] != sha || w.git.Parent[sha][0] != w.root {
		t.Fatalf("MergeOnto onto %s = %q, %v", base, sha, err)
	}
	calls := strings.Join(w.srv.CallsOf(), "\n")
	if !strings.Contains(calls, "GET /repos/o/r/branches/sprint/ws") || strings.Contains(strings.ToLower(calls), "%2f") {
		t.Fatalf("the live read did not keep the slash:\n%s", calls)
	}
	p, ok, err := w.c.Protection(t.Context(), repo, base)
	if err != nil || !ok || p.Rule != "sprint/*" {
		t.Fatalf("the base's rule: %+v %v %v", p, ok, err)
	}
}

// One lock per repository and base however the stream spells its clone
// URL (https or ssh, any case); one client per instance however --api
// spells it.
func TestLockAndClientKeys(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if w.c.lock("https://forge.example/O/R.git", "main") != w.c.lock("ssh://git@git-alias:2222/o/r.git", "main") {
		t.Fatal("https and ssh forms of one repository get two locks")
	}
	if w.c.lock(repo, "main") == w.c.lock(repo, "dev") || w.c.lock(repo, "main") == w.c.lock("https://forge.example/o/r2.git", "main") {
		t.Fatal("two bases, or two repositories, share a lock")
	}
	if APIKey("https://Forge.Example/api/v1/") != APIKey(api) || APIKey("https://forge.example/x/api/v1") == APIKey(api) {
		t.Fatalf("APIKey %q vs %q", APIKey("https://Forge.Example/api/v1/"), APIKey(api))
	}
}
