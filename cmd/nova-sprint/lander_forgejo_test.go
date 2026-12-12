package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo/forgejotest"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/verbs"
)

// fjHand is a hand landing onto a Forgejo stream: forgejotest's instance
// over a MapGit, the lander's git a fake answering from the same history
// (ls-remote reads main at seen, merge-base --is-ancestor from MapGit), and
// the real forgejo.Client.
type fjHand struct {
	srv  *forgejotest.Server
	r    *forgejotest.Repo
	g    *forgejotest.MapGit
	root string
	seen *string // the base tip the lander's ls-remote reads
	l    *lander
	s    store.Stream
}

const fjHandRepo = "https://forge.example/o/r.git"

func newFJHand(t *testing.T) *fjHand {
	t.Helper()
	g, root := forgejotest.NewMapGit("main")
	srv := forgejotest.New("tok-hand")
	r := &forgejotest.Repo{Push: true, Pull: true, AllowMerge: true, Git: g,
		Rules: []forgejotest.Rule{{Name: "main", StatusCheck: true, Contexts: []string{"ci / test (pull_request)"}, BlockOutdated: true}}}
	srv.Repos["o/r"] = r
	seen := ""
	h := &fjHand{srv: srv, r: r, g: g, root: root, seen: &seen,
		s: store.Stream{Name: "s1", Repo: fjHandRepo, Base: "main", Forge: forgejo.Kind, ForgeAPI: "https://forge.example/api/v1"}}
	gitc := git.New(git.Config{Exec: git.ExecFunc(func(_ context.Context, cmd edge.Cmd) (edge.Result, error) {
		switch {
		case slices.Contains(cmd.Argv, "ls-remote"):
			tip := *h.seen
			if tip == "" {
				tip = g.Branches["main"]
			}
			return edge.Result{Stdout: tip + "\trefs/heads/main\n"}, nil
		case slices.Contains(cmd.Argv, "merge-base"):
			a, d := cmd.Argv[len(cmd.Argv)-2], cmd.Argv[len(cmd.Argv)-1]
			if g.IsAncestor(a, d) {
				return edge.Result{}, nil
			}
			return edge.Result{ExitCode: 1}, nil
		}
		return edge.Result{}, nil
	})})
	c, err := forgejo.New(forgejo.Config{API: h.s.ForgeAPI, Token: "tok-hand", Transport: srv, Now: func() int64 { return 1000 }})
	if err != nil {
		t.Fatal(err)
	}
	h.l = &lander{clones: &origin{dir: t.TempDir(), git: gitc}, forgejo: func(string) (forge.Forge, error) { return c, nil }}
	return h
}

// card is a branch sprint/s1/x at a new head on parent, green.
func (h *fjHand) card(parent string) string {
	head := h.g.Commit(parent)
	h.g.Branches["sprint/s1/x"] = head
	h.srv.Post("o/r", head, forgejotest.Status{State: "success", Context: "ci / test (pull_request)"})
	return head
}

func (h *fjHand) merges() int {
	n := 0
	for _, c := range h.srv.CallsOf() {
		if strings.HasSuffix(c, "/merge") {
			n++
		}
	}
	return n
}

// A hand landing onto a Forgejo stream merges through MergeOnto: only a
// head that contains the base tip it read, onto that tip (read live again
// before the merge call), and the merge's first parent checked. A merge of
// the run's (another process) between the live read and the merge is an
// INCIDENT said on stderr, the card landed. A base that moved before the
// live read, and a pull Forgejo is still checking, are refusals, with no
// merge.
func TestHandLandOnForgejo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	h := newFJHand(t)
	head := h.card(h.root)
	var w bytes.Buffer
	sha, err := h.l.land_internal(ctx, h.l.clones.dir, h.s, "sprint/s1/x", head, &w)
	if err != nil || sha != h.g.Branches["main"] || h.g.Parent[sha][0] != h.root || w.Len() != 0 {
		t.Fatalf("a green head on the tip: %q, %v, %q", sha, err, w.String())
	}
	calls := strings.Join(h.srv.CallsOf(), "\n")
	if i, j := strings.Index(calls, "GET /repos/o/r/branches/main"), strings.Index(calls, "/merge"); i < 0 || j < i {
		t.Fatalf("no live read of the base before the merge call:\n%s", calls)
	}

	h = newFJHand(t)
	moved := h.g.Commit(h.root)
	h.g.Branches["main"] = moved
	head = h.card(h.root) // built before main moved
	_, err = h.l.land_internal(ctx, h.l.clones.dir, h.s, "sprint/s1/x", head, &w)
	var oe *verbs.OperationError
	if !errors.As(err, &oe) || oe.Exit != 1 || !strings.Contains(err.Error(), "does not contain main's tip "+moved) || !strings.Contains(oe.Fix, "merge main into sprint/s1/x") || h.merges() != 0 {
		t.Fatalf("a head behind the base: %v, %d merges", err, h.merges())
	}

	h = newFJHand(t)
	head = h.card(h.root)
	*h.seen = h.root
	h.g.Branches["main"] = h.g.Commit(h.root) // the run merged after this landing's ls-remote, before its live read
	_, err = h.l.land_internal(ctx, h.l.clones.dir, h.s, "sprint/s1/x", head, &w)
	if !errors.As(err, &oe) || !strings.Contains(err.Error(), "moved since") || h.merges() != 0 {
		t.Fatalf("a base moved before the live read: %v, %d merges", err, h.merges())
	}

	h = newFJHand(t)
	head = h.card(h.root)
	var run string
	h.srv.Before = func(method, p string) (int, string, bool) {
		if method == "POST" && strings.HasSuffix(p, "/merge") && run == "" {
			run = h.g.Commit(h.root)
			h.g.Branches["main"] = run // the run's merge, between the live read and this merge
		}
		return 0, "", false
	}
	w.Reset()
	sha, err = h.l.land_internal(ctx, h.l.clones.dir, h.s, "sprint/s1/x", head, &w)
	if err != nil || sha == "" || h.g.Parent[sha][0] != run || w.String() != "INCIDENT merge "+sha+" landed on main onto "+run+", not the gated tip "+h.root+": another merge landed between the live read and this merge, so the base holds a merge its CI never saw" {
		t.Fatalf("a merge off the gated tip: %q, %v, said %q", sha, err, w.String())
	}

	h = newFJHand(t)
	head = h.card(h.root)
	if _, err := h.l.forgejo(""); err != nil {
		t.Fatal(err)
	}
	pr, err := forgejoPR(t, h)
	if err != nil {
		t.Fatal(err)
	}
	h.r.Pulls[pr-1].Checking = 10
	_, err = h.l.land_internal(ctx, h.l.clones.dir, h.s, "sprint/s1/x", head, &w)
	if !errors.As(err, &oe) || !strings.Contains(err.Error(), "still checking") || h.r.Pulls[pr-1].Merged {
		t.Fatalf("a pull still being checked: %v", err)
	}
}

// forgejoPR opens h's card's pull and returns its number.
func forgejoPR(t *testing.T, h *fjHand) (int, error) {
	t.Helper()
	fg, err := h.l.forgejo("")
	if err != nil {
		return 0, err
	}
	pr, err := fg.OpenPR(context.Background(), fjHandRepo, "sprint/s1/x", "main", "t", "b")
	return pr.Number, err
}
