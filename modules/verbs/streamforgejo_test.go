package verbs

import (
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo/forgejotest"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// The Forgejo instance the tests land on: its API, its clone URL of o/r,
// this seat's token variable, and a token (never in any output).
const (
	fjAPI   = "https://forge.example/api/v1"
	fjRepo  = "https://forge.example/o/r.git"
	fjToken = "FORGEJO_TOKEN_FORGE_EXAMPLE"
	fjValue = "tok-SECRET-verbs"
	fjCheck = "ci / test (pull_request)"
)

// fjWorld is the fixtures' sprint with a Forgejo instance holding o/r
// (main at base), its main protected as the landing's gate, and this
// seat's token in env (a test deletes it to take the token away).
type fjWorld struct {
	*world
	srv *forgejotest.Server
	r   *forgejotest.Repo
	env map[string]string
}

func newFJWorld(t *testing.T, snap func(*store.Snapshot)) *fjWorld {
	t.Helper()
	s := sprint()
	if snap != nil {
		snap(&s)
	}
	w := &fjWorld{world: worldFrom(t, s), srv: forgejotest.New(fjValue), env: map[string]string{fjToken: fjValue}}
	g, _ := forgejotest.NewMapGit("main")
	w.r = &forgejotest.Repo{Push: true, Pull: true, Admin: true, AllowMerge: true, Git: g,
		Rules: []forgejotest.Rule{{Name: "main", StatusCheck: true, Contexts: []string{fjCheck}, BlockOutdated: true}}}
	w.srv.Repos["o/r"] = w.r
	w.origin.tips[fjRepo+" main"] = base
	w.e.Forgejo = func(api string) (ForgejoForge, error) {
		name, tok, err := forgejo.Seat(api, func(k string) string { return w.env[k] })
		if err != nil {
			return nil, err
		}
		return forgejo.New(forgejo.Config{API: api, Token: tok, TokenName: name, Transport: w.srv, Now: func() int64 { return 1000 }})
	}
	return w
}

func (w *fjWorld) noSecret(t *testing.T, r Result) {
	t.Helper()
	if strings.Contains(r.Output, fjValue) {
		t.Fatalf("the token is in the output:\n%s", r.Output)
	}
}

// stream add --forge forgejo: admitted as this seat (write access, the base
// gated by its protection), the API stored beside the forge.
func TestStreamAddForgejo(t *testing.T) {
	t.Parallel()
	w := newFJWorld(t, nil)
	r := w.do("carol", "stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI+"/")
	want(t, r, 0, "STREAM f repo="+fjRepo+" base=main mode=auto forge=forgejo api="+fjAPI+" applied at seq")
	w.noSecret(t, r)
	st := w.snap(t).Streams["f"]
	if st.Forge != "forgejo" || st.ForgeAPI != fjAPI || st.Repo != fjRepo {
		t.Fatalf("stream %+v", st)
	}
	calls := strings.Join(w.srv.CallsOf(), "\n")
	for _, c := range []string{"GET /repos/o/r", "GET /repos/o/r/branch_protections"} {
		if !strings.Contains(calls, c) {
			t.Fatalf("admission made no %s:\n%s", c, calls)
		}
	}
}

// fjRefusal is one refusal of a forgejo stream's settings or admission.
type fjRefusal struct {
	name  string
	setup func(w *fjWorld)
	args  []string
	exit  int
	want  []string
}

// fjRefusals is every refusal of a forgejo stream's settings and
// admission, each naming its fix; the unit test runs them on store.Fake,
// the functional test on PostgreSQL.
func fjRefusals() []fjRefusal {
	add := func(extra ...string) []string {
		return append([]string{"stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI}, extra...)
	}
	return []fjRefusal{
		{"no api", nil, []string{"stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo"}, 2,
			[]string{"--forge forgejo needs --api https://<host>/api/v1", "nova-sprint help stream add"}},
		{"an http api", nil, []string{"stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo", "--api", "http://forge.example/api/v1"}, 2,
			[]string{"is not https", "https://<host>/api/v1"}},
		{"an api that is the web address", nil, []string{"stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo", "--api", "https://forge.example"}, 2,
			[]string{"does not end in api/v1"}},
		{"api with github", nil, []string{"stream", "add", "f", "--repo", "o/r", "--forge", "github", "--api", fjAPI}, 2,
			[]string{"--api is a forgejo forge's API: give it only with --forge forgejo"}},
		{"api with no forge", nil, []string{"stream", "add", "f", "--repo", fjRepo, "--api", fjAPI}, 2,
			[]string{"--api is a forgejo forge's API"}},
		{"an org/repo", nil, []string{"stream", "add", "f", "--repo", "o/r", "--forge", "forgejo", "--api", fjAPI}, 1,
			[]string{"stream f lands through forgejo, which names its repository by its clone URL, not o/r", "give --repo https://<host>/o/r.git"}},
		{"a path", nil, []string{"stream", "add", "f", "--repo", "/srv/git/r.git", "--forge", "forgejo", "--api", fjAPI}, 1,
			[]string{"names no <owner>/<repo>"}},
		{"no token", func(w *fjWorld) { delete(w.env, fjToken) }, add(), 1,
			[]string{fjToken + " is not in this process's environment", "nova-secrets exec --only " + fjToken, "then add the stream again"}},
		{"a refused token", func(w *fjWorld) { w.env[fjToken] = "stale" }, add(), 1,
			[]string{"was refused by forge.example (HTTP 401)", "write:repository"}},
		{"no write", func(w *fjWorld) { w.r.Push, w.r.Admin = false, false }, add(), 1,
			[]string{"has no write permission on " + fjRepo, "give this seat's Forgejo account write access"}},
		{"protection unreadable", func(w *fjWorld) { w.r.NoProtectionRead = true }, add(), 1,
			[]string{"repository admins only", "make this seat's Forgejo account an admin of " + fjRepo}},
		{"base unprotected", func(w *fjWorld) { w.r.Rules = nil }, add(), 1,
			[]string{"stream f's base main on " + fjRepo + " is not gated by Forgejo: no branch protection rule covers it", "block merge on outdated branch", `"ci / test (pull_request)"`}},
		{"no required check", func(w *fjWorld) { w.r.Rules = []forgejotest.Rule{{Name: "main", BlockOutdated: true}} }, add(), 1,
			[]string{"its protection rule main requires no status check"}},
		{"outdated not blocked", func(w *fjWorld) {
			w.r.Rules = []forgejotest.Rule{{Name: "main", StatusCheck: true, Contexts: []string{fjCheck}}}
		}, add(), 1,
			[]string{"does not block the merge of an outdated branch", "Forgejo has no merge queue"}},
		{"set api on a github stream", nil, []string{"stream", "set", "s", "--api", fjAPI}, 2,
			[]string{"--api is a forgejo forge's API"}},
		{"set forgejo with no api", nil, []string{"stream", "set", "s", "--forge", "forgejo"}, 2,
			[]string{"--forge forgejo needs --api"}},
		{"promotion to an ungated main", func(w *fjWorld) {
			w.origin.tips[fjRepo+" dev"] = base
			w.r.Rules = []forgejotest.Rule{{Name: "dev", StatusCheck: true, Contexts: []string{fjCheck}, BlockOutdated: true}}
		}, add("--base", "dev"), 1,
			[]string{"stream f's cards are promoted from dev to main on " + fjRepo + " (it lands on main), and main is not gated by Forgejo: no branch protection rule covers it", "or land the stream on its base (--land base)"}},
		{"set forgejo with no token", func(w *fjWorld) { delete(w.env, fjToken) }, []string{"stream", "set", "s", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI}, 1,
			[]string{fjToken + " is not in this process's environment", "then set the stream again"}},
	}
}

// Every refusal of a forgejo stream's settings and admission, each naming
// its fix, none writing, none printing the token.
func TestStreamForgejoRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range fjRefusals() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newFJWorld(t, settled)
			if c.setup != nil {
				c.setup(w)
			}
			before := w.snap(t)
			r := w.do("carol", c.args...)
			want(t, r, c.exit, c.want...)
			w.noSecret(t, r)
			if after := w.snap(t); after.Seq != before.Seq {
				t.Fatalf("a refusal wrote: seq %d -> %d", before.Seq, after.Seq)
			}
		})
	}
}

// A stream on a base that is not main is admitted with --land base on its
// base's gate alone; one that lands on main needs main gated too, and
// switching it to --land main is admitted again. Rules that refuse every
// merge the landing makes are warned of, never refused.
func TestStreamForgejoPromotionAndWarnings(t *testing.T) {
	t.Parallel()
	w := newFJWorld(t, nil)
	w.origin.tips[fjRepo+" dev"] = base
	w.r.Rules = []forgejotest.Rule{{Name: "dev", StatusCheck: true, Contexts: []string{fjCheck}, BlockOutdated: true, Approvals: 1}}
	want(t, w.do("carol", "stream", "add", "f", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI, "--base", "dev", "--land", "base"), 0,
		"forge=forgejo api="+fjAPI, "WARN stream f: dev on "+fjRepo+": its protection rule dev requires 1 approvals")
	want(t, w.do("carol", "stream", "set", "f", "--land", "main"), 1, "main is not gated by Forgejo")
	w.r.Rules = append(w.r.Rules, forgejotest.Rule{Name: "main", StatusCheck: true, Contexts: []string{fjCheck}, BlockOutdated: true})
	want(t, w.do("carol", "stream", "set", "f", "--land", "main"), 0, "forge=forgejo api="+fjAPI)
}

// stream set moves a github stream to a Forgejo instance (its repository,
// forge and API in one op), changes its API alone, and drops the API when
// it leaves forgejo.
func TestStreamSetForgejo(t *testing.T) {
	t.Parallel()
	w := newFJWorld(t, settled)
	w.origin.tips[fjRepo+" sprint/s/p2"] = head
	want(t, w.do("carol", "stream", "set", "s", "--repo", fjRepo, "--forge", "forgejo", "--api", fjAPI), 0,
		"STREAM s repo="+fjRepo+" (was o/r) base=main mode=auto forge=forgejo api="+fjAPI+" applied at seq")
	if st := w.snap(t).Streams["s"]; st.Forge != "forgejo" || st.ForgeAPI != fjAPI || st.Repo != fjRepo {
		t.Fatalf("stream %+v", st)
	}
	want(t, w.do("carol", "stream", "set", "s", "--mode", "group"), 0, "STREAM s mode=group forge=forgejo api="+fjAPI+" applied")
	if st := w.snap(t).Streams["s"]; st.ForgeAPI != fjAPI {
		t.Fatalf("the API is not kept: %+v", st)
	}
	// another instance's API: admitted as its own seat
	other := "https://forge2.example/api/v1"
	want(t, w.do("carol", "stream", "set", "s", "--api", other), 1, "FORGEJO_TOKEN_FORGE2_EXAMPLE is not in this process's environment")
	w.env["FORGEJO_TOKEN_FORGE2_EXAMPLE"] = fjValue
	want(t, w.do("carol", "stream", "set", "s", "--api", other), 0, "forge=forgejo api="+other)
	want(t, w.do("carol", "stream", "set", "s", "--forge", "none"), 0, "STREAM s mode=group forge=none applied")
	if st := w.snap(t).Streams["s"]; st.Forge != "" || st.ForgeAPI != "" {
		t.Fatalf("the API outlived the forge: %+v", st)
	}
}
