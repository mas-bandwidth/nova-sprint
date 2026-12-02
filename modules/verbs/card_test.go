package verbs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// cardExec is card verify's runner in a test: one canned result.
type cardExec struct {
	res  edge.Result
	argv []string
}

func (c *cardExec) Run(_ context.Context, cmd edge.Cmd) (edge.Result, error) {
	c.argv = cmd.Argv
	return c.res, nil
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var cardBaseFiles = map[string]string{
	"internal/x/slot_a.go":      "package x\n\nfunc hookA() {}\n",
	"internal/x/slot_a_test.go": "package x\n",
	"internal/x/other.go":       "package x\n",
	"docs/SPEC.md":              "# s\n## 4. L\n### 4.3 F\nfields\n",
}

const cardBrief = "tier: pro\nPATHS: internal/x/slot_a.go, internal/x/slot_a_test.go\nNEEDS: none\nTEST: go test ./internal/x/\nDONE-WHEN: go test ./internal/x/\n\n"

func TestCardLintCleanAndFindings(t *testing.T) {
	t.Parallel()
	base := writeTree(t, cardBaseFiles)
	work := writeTree(t, map[string]string{
		"good.md": cardBrief + "Make `hookA` work per docs/SPEC.md §4.3. NegativeControl: break it.\n",
		"bad.md":  cardBrief + "Read docs/briefs/x.md and call `WriteStream`.\n",
	})
	e := &Engine{}
	r := e.Execute(context.Background(), []string{"card", "lint", filepath.Join(work, "good.md"), "--base", base})
	if r.Exit != exitDone || !strings.Contains(r.Output, "1 brief(s) lint clean") {
		t.Fatalf("good: exit %d\n%s", r.Exit, r.Output)
	}
	r = e.Execute(context.Background(), []string{"card", "lint", filepath.Join(work, "bad.md"), "--base", base})
	for _, want := range []string{"B line 7: docs/briefs/x.md is not at BASE", "A line 7: `WriteStream` is not at BASE", "H line 0: no negative control", "SPRINT REFUSED card lint: 3 card finding(s)"} {
		if r.Exit != exitRefused || !strings.Contains(r.Output, want) {
			t.Errorf("bad: exit %d, want %q in\n%s", r.Exit, want, r.Output)
		}
	}
}

func TestCardRenderWritesALintCleanBrief(t *testing.T) {
	t.Parallel()
	base := writeTree(t, cardBaseFiles)
	work := writeTree(t, map[string]string{
		"a.card":  "tier pro\npaths internal/x/slot_a*.go\ndone-when go test ./internal/x/\ninclude body.md\nsection FACTS\nquote internal/x/slot_a.go\ndeclarations\nsections\n",
		"body.md": "# a\n\nMake `hookA` work per docs/SPEC.md §4.3. NegativeControl: break it.\n",
	})
	out := filepath.Join(work, "a.md")
	r := (&Engine{}).Execute(context.Background(), []string{"card", "render", filepath.Join(work, "a.card"), "--base", base, "--out", out})
	if r.Exit != exitDone {
		t.Fatalf("exit %d\n%s", r.Exit, r.Output)
	}
	brief, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PATHS: internal/x/slot_a.go, internal/x/slot_a_test.go", "internal/x/slot_a.go:3: func hookA() {}", "`docs/SPEC.md` §4.3 at BASE, lines 3-4, verbatim:"} {
		if !strings.Contains(string(brief), want) {
			t.Errorf("want %q in\n%s", want, brief)
		}
	}
}

func TestCardVerifyJudgesTheRedAtBase(t *testing.T) {
	t.Parallel()
	base := writeTree(t, cardBaseFiles)
	work := writeTree(t, map[string]string{"a.md": cardBrief + "Make `hookA` work. NegativeControl.\n"})
	cases := []struct {
		res  edge.Result
		exit int
		want string
	}{
		{edge.Result{ExitCode: 1, Stdout: "--- FAIL: TestA\n    slot_a_test.go:9: unimplemented\n"}, exitDone, "red at BASE inside PATHS (exit 1)"},
		{edge.Result{ExitCode: 0, Stdout: "ok"}, exitRefused, "the gate is green at BASE"},
		{edge.Result{ExitCode: 1, Stdout: "slot_a_test.go:9: failed\ninternal/x/other.go:4: error: refused"}, exitRefused, "red at BASE comes from internal/x/other.go:4, outside PATHS"},
	}
	for _, c := range cases {
		ex := &cardExec{res: c.res}
		r := (&Engine{CardExec: ex}).Execute(context.Background(), []string{"card", "verify", filepath.Join(work, "a.md"), "--base", base, "--run", "bench gate a"})
		if r.Exit != c.exit || !strings.Contains(r.Output, c.want) {
			t.Errorf("exit %d (want %d), want %q in\n%s", r.Exit, c.exit, c.want, r.Output)
		}
		if strings.Join(ex.argv, " ") != "bench gate a" {
			t.Errorf("ran %v", ex.argv)
		}
	}
}

func TestCardVerbsNeedABase(t *testing.T) {
	t.Parallel()
	work := writeTree(t, map[string]string{"a.md": cardBrief + "x\n"})
	r := (&Engine{}).Execute(context.Background(), []string{"card", "lint", filepath.Join(work, "a.md")})
	if r.Exit != exitFailed || !strings.Contains(r.Output, "--base <tree|clone> is required") {
		t.Fatalf("exit %d\n%s", r.Exit, r.Output)
	}
}
