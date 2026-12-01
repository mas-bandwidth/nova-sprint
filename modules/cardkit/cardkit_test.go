package cardkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func base() *Tree {
	return MemTree(map[string]string{
		"internal/codegen/go2/slot_p03.go":        "package go2\n\nfunc init() { registerSlot(\"p03\", unimplemented(\"p03\")) }\n",
		"internal/codegen/go2/slot_p03_test.go":   "package go2\n\nfunc TestSlot_P03(t *testing.T) { t.Fatalf(\"unimplemented\") }\n",
		"internal/codegen/go2/foundation_test.go": "package go2\n\nfunc go2run(t *testing.T, pkg string) {}\nfunc fixtureBytes(t *testing.T, name string) []byte { return nil }\n",
		"internal/codegen/go2/go2.go":             "package go2\n\nfunc Generate() error { return refuseField() }\nfunc refuseField() error { return nil }\ntype Result struct{ ok bool }\n",
		"testdata/wire/bench_ints.bin":            "\x01\x02",
		"docs/SPEC.md":                            "# spec\n\n## 4. The language\n\n### 4.3 Field types\nranged ints\n\n### 4.4 Decisions\nif\n",
		"docs/SPEC-TABLES.md":                     "| term | meaning |\n|---|---|\n| `count_over_length` | RETIRED (2026-11-03): now `wire_damaged` |\n| `wire_damaged` | damage |\n",
	})
}

const header = "tier: pro\nBASE: abc\nPATHS: internal/codegen/go2/slot_p03.go, internal/codegen/go2/slot_p03_test.go, internal/codegen/go2/runtime/new.go\nNEEDS: none\nTEST: go test ./internal/codegen/go2/\nDONE-WHEN: go test ./internal/codegen/go2/\n\n"

func lint(t *testing.T, body string, o Options) []Finding {
	t.Helper()
	b, err := ParseBrief(header + body)
	if err != nil {
		t.Fatal(err)
	}
	return Lint(b, base(), o)
}

func classes(fs []Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Class+":"+f.What)
	}
	return strings.Join(out, "\n")
}

func TestLintCleanBrief(t *testing.T) {
	t.Parallel()
	body := "Use `go2run(t, pkg)` and `fixtureBytes` from `foundation_test.go`; read testdata/wire/bench_ints.bin.\n" +
		"Work from docs/SPEC.md §4.3 and §4.4. `Generate` in internal/codegen/go2/go2.go refuses (`refuseField`).\n" +
		"Create internal/codegen/go2/runtime/new.go with `func p03Decode(lo, hi int64) bool`; then `p03Decode` runs.\n" +
		"NegativeControl: flip a byte; the read refuses `wire_damaged`.\n"
	if fs := lint(t, body, Options{Tokens: []string{"wire_damaged"}}); len(fs) != 0 {
		t.Fatalf("want clean, got\n%s", classes(fs))
	}
}

func TestLintFindsEachClass(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body, want string }{
		{"absent path", "Read docs/briefs/go2/notes.md. negative control\n", "B:docs/briefs/go2/notes.md is not at BASE"},
		{"absent section", "See docs/SPEC.md §6.4. negative control\n", "B:docs/SPEC.md has no heading §6.4"},
		{"orphan section", "See §4.3. negative control\n", "B:§4.3 names no document"},
		{"typed name", "Call `WriteStream` then. negative control\n", "A:`WriteStream` is not at BASE"},
		{"wrong file", "`go2run` in internal/codegen/go2/go2.go. negative control\n", "A:`go2run` is not in internal/codegen/go2/go2.go"},
		{"wrong member", "Check `Result.err` then. negative control\n", "A:`err` is not at BASE"},
		{"undeclared schema", "Generate `BenchInts` first. negative control\n", "A:`BenchInts` is not at BASE"},
		{"retired term", "Refuse with `count_over_length`. negative control\n", "G:`count_over_length` is retired"},
		{"no control", "Just do it.\n", "H:no negative control"},
		{"local path", "Run from /var/tmp/calib. negative control\n", "I:cites a machine-local path"},
	}
	for _, c := range cases {
		if got := classes(lint(t, c.body, Options{})); !strings.Contains(got, c.want) {
			t.Errorf("%s: want %q in\n%s", c.name, c.want, got)
		}
	}
}

func TestLintVerdictTokens(t *testing.T) {
	t.Parallel()
	got := classes(lint(t, "negative control\n", Options{Tokens: []string{"count_over_length", "frobbed"}}))
	for _, want := range []string{"G:verdict token count_over_length is retired", "G:verdict token frobbed is in no source the referee scores against (the BASE documents)"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s", want, got)
		}
	}
}

func TestLintIgnoresPlaceholdersAndFencedCode(t *testing.T) {
	t.Parallel()
	body := "Types are `R<min>_<max>`; files `slot_<slot>.go`.\n```go\nfunc helperOfMine() {}\n```\nThen `helperOfMine()` runs. negative control\n"
	if fs := lint(t, body, Options{}); len(fs) != 0 {
		t.Fatalf("want clean, got\n%s", classes(fs))
	}
}

func TestParseBriefRefusesBadForm(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"PATHS: a\n\nx", "tier: pro\nnot a header\n\nx"} {
		if _, err := ParseBrief(text); err == nil {
			t.Errorf("want a form error for %q", text)
		}
	}
}

const spec = `# a card spec
tier pro
base abc
paths internal/codegen/go2/slot_p03*.go
create internal/codegen/go2/runtime/new.go
test go test ./internal/codegen/go2/
done-when go test ./internal/codegen/go2/
tags lang=go2
text # p03
include body.md
section FACTS FROM BASE
quote internal/codegen/go2/slot_p03.go
declarations
sections
fixtures
retired
`

func TestRenderPullsFactsAndLintsClean(t *testing.T) {
	t.Parallel()
	s, err := ParseSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	body := "Use `go2run` and `fixtureBytes` from `foundation_test.go`.\n`Generate` refuses (`refuseField`) in internal/codegen/go2/go2.go.\nRead testdata/wire/bench_ints.bin per docs/SPEC.md §4.3. NegativeControl: flip a byte.\n"
	out, err := Render(s, base(), func(string) (string, error) { return body, nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"PATHS: internal/codegen/go2/slot_p03.go, internal/codegen/go2/slot_p03_test.go, internal/codegen/go2/runtime/new.go",
		"internal/codegen/go2/foundation_test.go:3: func go2run(t *testing.T, pkg string) {}",
		"internal/codegen/go2/go2.go:4: func refuseField() error { return nil }",
		"`docs/SPEC.md` §4.3 at BASE, lines 5-7, verbatim:",
		"| `testdata/wire/bench_ints.bin` | 2 | `a12871fee210fb8619291eaea194581cbd2531e4b23759d225f6806923f63222` |",
		"docs/SPEC-TABLES.md:3: count_over_length",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in\n%s", want, out)
		}
	}
	b, _ := ParseBrief(out)
	if fs := Lint(b, base(), Options{}); len(fs) != 0 {
		t.Fatalf("rendered brief not lint clean:\n%s\n%s", classes(fs), out)
	}
}

func TestRenderRefusesFactsBaseLacks(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		strings.Replace(spec, "slot_p03*.go", "slot_p99*.go", 1),
		strings.Replace(spec, "create internal/codegen/go2/runtime/new.go", "create internal/codegen/go2/go2.go", 1),
		strings.Replace(spec, "quote internal/codegen/go2/slot_p03.go", "quote internal/codegen/go2/slot_p03.go ^nothing", 1),
	} {
		s, err := ParseSpec(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Render(s, base(), func(string) (string, error) { return "x negative control", nil }); err == nil {
			t.Errorf("want a render refusal for\n%s", bad)
		}
	}
}

func TestParseSpecHeredocAndErrors(t *testing.T) {
	t.Parallel()
	s, err := ParseSpec("tier pro\npaths a/*\ndone-when go test\ntext <<END\none\n\ntwo\nEND\n")
	if err != nil || len(s.Body) != 1 || strings.Join(s.Body[0].Text, "|") != "one||two" {
		t.Fatalf("heredoc: %v %+v", err, s.Body)
	}
	for _, bad := range []string{"paths a\ndone-when x\ntext y\n", "tier pro\npaths a\ntext y\n", "tier pro\nfrob x\n", "tier pro\npaths a\ndone-when x\ntext <<E\nno end\n"} {
		if _, err := ParseSpec(bad); err == nil {
			t.Errorf("want an error for %q", bad)
		}
	}
}

func TestJudgeRedAtBase(t *testing.T) {
	t.Parallel()
	b, _ := ParseBrief(header + "x negative control\n")
	cases := []struct {
		name, out string
		exit      int
		want      string
	}{
		{"green", "ok", 0, "D:the gate is green at BASE"},
		{"inside", "--- FAIL: TestSlot_P03\n    slot_p03_test.go:3: unimplemented\nFAIL", 1, ""},
		{"outside", "slot_p03_test.go:3: failed\ninternal/codegen/go2/go2.go:3: refuses ranged signed field", 1, "E:red at BASE comes from internal/codegen/go2/go2.go:3"},
		{"environment", "slot_p03_test.go:3: mkdir /tmp/x: permission denied", 1, "I:red at BASE from the environment"},
		{"unnamed", "FAIL somewhere else", 1, "D:the red at BASE names no PATHS file"},
	}
	for _, c := range cases {
		got := classes(Judge(b, base(), c.exit, c.out))
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: want %q, got\n%s", c.name, c.want, got)
		}
	}
}

func TestDirTreeSkipsGitAndAppleDouble(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, text := range map[string]string{"a/b.go": "package b\nfunc Hello() {}\n", "a/._b.go": "junk", ".git/HEAD": "ref"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := DirTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tr.Files(), ","); got != "a/b.go" {
		t.Fatalf("files %q", got)
	}
	if got := tr.WithWord("Hello"); len(got) != 1 || !tr.IsDir("a") {
		t.Fatalf("index %v", got)
	}
}

func TestSectionRefForms(t *testing.T) {
	t.Parallel()
	tr := MemTree(map[string]string{
		"docs/SPEC.md":                     "## 4. L\n### 4.3 F\n### 4.6 S\n",
		"docs/PACKET-WIRE-ALGORITHM.md":    "## 1. S\n### 1.1 P\n### 1.4 G\n## 2. W\n### 2.4 W\n## 3. R\n",
		"docs/SPEC-TABLES.md":              "## 2. D\n## 3. W\n## 4. V\n## 16. T\n",
		"internal/codegen/go2/slot_p03.go": "package go2\n",
	})
	body := "Spec: docs/SPEC.md §4.3, §4.6; PACKET-WIRE-ALGORITHM §1.1, §1.4, §2.4.\n" +
		"Print `SPEC-TABLES` §16 JSON; validate (`SPEC-TABLES` §§2–4); SPEC §§4.3,4.6; C11 §6.2.2 is valid.\n" +
		"PACKET-WIRE-ALGORITHM §2.4 write, §3 read.\nDecimal strings per §16.\n"
	b, _ := ParseBrief(header + body)
	var got []string
	for _, r := range b.SectionRefs(tr) {
		got = append(got, r.Doc+"#"+r.Number)
	}
	want := "docs/SPEC.md#4.3 docs/SPEC.md#4.6 docs/PACKET-WIRE-ALGORITHM.md#1.1 docs/PACKET-WIRE-ALGORITHM.md#1.4 docs/PACKET-WIRE-ALGORITHM.md#2.4 " +
		"docs/SPEC-TABLES.md#16 docs/SPEC-TABLES.md#2 docs/SPEC-TABLES.md#4 docs/SPEC.md#4.3 docs/SPEC.md#4.6 " +
		"docs/PACKET-WIRE-ALGORITHM.md#2.4 docs/PACKET-WIRE-ALGORITHM.md#3 docs/PACKET-WIRE-ALGORITHM.md#16" // a bare § takes its paragraph's last document
	if strings.Join(got, " ") != want {
		t.Fatalf("refs\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
}

func TestRenderSectionsLimitPinsLongSections(t *testing.T) {
	t.Parallel()
	s, err := ParseSpec("tier pro\npaths internal/codegen/go2/slot_p03.go\ndone-when go test\ninclude b\nsections 1\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Render(s, base(), func(string) (string, error) { return "docs/SPEC.md §4.3. negative control", nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "`docs/SPEC.md` §4.3 at BASE is lines 5-7 (3 lines, sha256 `") || strings.Contains(out, "ranged ints") {
		t.Fatalf("want the section pinned, not quoted:\n%s", out)
	}
}

func TestLintDeclarationForms(t *testing.T) {
	t.Parallel()
	body := "Define `p03_decode` and `p03_encode`. Prefix helpers with `p03_`, e.g. `p03_span`.\n" +
		"`read_ranged :: proc(r: int) -> int` and `NewT() -> T` for every `type T`; so `NewBenchThing` exists.\n" +
		"It writes `type R<min>_<max> { v int }`, e.g. `Rm100_100`. Returns `[\"ok\", hexString, bitsNumber]`; `bitsReq = 0`.\n" +
		"A main class in `schema/SlotMain.java` runs `schema.SlotMain`. negative control\n"
	if fs := lint(t, body, Options{Known: []string{"ult"}}); len(fs) != 0 {
		t.Fatalf("want clean, got\n%s", classes(fs))
	}
}

func TestLintTokenSourceAndCitation(t *testing.T) {
	t.Parallel()
	body := "A damaged read refuses `wire_damaged` (docs/SPEC.md). negative control\n"
	got := classes(lint(t, body, Options{Tokens: []string{"wire_damaged"}, TokenSources: []string{"third_party/"}}))
	for _, want := range []string{"G:verdict token wire_damaged is in no source the referee scores against (third_party/)", "G:`wire_damaged` is cited to docs/SPEC.md, which does not hold it"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s", want, got)
		}
	}
	if got := classes(lint(t, "Refuses `wire_damaged` (docs/SPEC-TABLES.md). negative control\n", Options{Tokens: []string{"wire_damaged"}, TokenSources: []string{"docs/"}})); got != "" {
		t.Fatalf("want clean, got\n%s", got)
	}
}
