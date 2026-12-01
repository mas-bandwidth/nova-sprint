package cardkit

import (
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Includer reads a spec's include by the name the spec gives.
type Includer func(name string) (string, error)

// Render is the brief spec s describes against BASE tree t: its PATHS
// matched by glob at BASE (each glob must match; each created file must be
// absent), then its body, every fact a directive names pulled from t.
func Render(s Spec, t *Tree, include Includer) (string, error) {
	paths, err := resolvePaths(s, t)
	if err != nil {
		return "", err
	}
	head := []string{"tier: " + s.Tier}
	if s.Base != "" {
		head = append(head, "BASE: "+s.Base)
	}
	head = append(head, "PATHS: "+strings.Join(paths, ", "), "NEEDS: "+orNone(s.Needs))
	if s.After != "" {
		head = append(head, "AFTER: "+s.After)
	}
	if s.Prio != "" {
		head = append(head, "PRIORITY: "+s.Prio)
	}
	for _, c := range s.Test {
		head = append(head, "TEST: "+c)
	}
	for _, c := range s.DoneWhen {
		head = append(head, "DONE-WHEN: "+c)
	}
	if s.Tags != "" {
		head = append(head, "TAGS: "+s.Tags)
	}
	r := renderer{t: t, include: include, paths: paths, head: head}
	for _, d := range s.Body {
		if err := r.run(d); err != nil {
			return "", fmt.Errorf("spec line %d (%s): %w", d.Line, d.Verb, err)
		}
	}
	return strings.Join(r.head, "\n") + "\n\n" + strings.TrimRight(strings.Join(r.body, "\n"), "\n") + "\n", nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func resolvePaths(s Spec, t *Tree) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, g := range s.Globs {
		n := 0
		for _, f := range t.Files() {
			if ok, err := path.Match(g, f); err != nil {
				return nil, fmt.Errorf("paths %s: %w", g, err)
			} else if ok && !seen[f] {
				seen[f], n = true, n+1
				out = append(out, f)
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("paths %s matches no file at BASE", g)
		}
	}
	for _, c := range s.Create {
		if t.Has(c) {
			return nil, fmt.Errorf("create %s: it exists at BASE (name it in paths)", c)
		}
		out = append(out, c)
	}
	return out, nil
}

type renderer struct {
	t       *Tree
	include Includer
	paths   []string
	head    []string
	body    []string
}

// sofar is the brief rendered so far, parsed (the facts directives read
// what the body above them names).
func (r *renderer) sofar() Brief {
	b, _ := ParseBrief(strings.Join(r.head, "\n") + "\n\n" + strings.Join(r.body, "\n"))
	b.Paths = r.paths
	return b
}

func (r *renderer) run(d Directive) error {
	switch d.Verb {
	case "text":
		r.body = append(r.body, d.Text...)
	case "include":
		return r.doInclude(d.Args)
	case "section":
		r.body = append(r.body, "", "## "+strings.Join(d.Args, " "), "")
	case "quote":
		return r.quote(d.Args)
	case "declarations":
		r.declarations()
	case "sections":
		return r.sections(d.Args)
	case "fixtures":
		r.fixtures()
	case "retired":
		r.retired()
	}
	return nil
}

func (r *renderer) doInclude(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("include takes one name")
	}
	text, err := r.include(args[0])
	if err != nil {
		return err
	}
	r.body = append(r.body, strings.Split(strings.TrimRight(text, "\n"), "\n")...)
	return nil
}

// fence is a backtick fence longer than any run of backticks in lines.
func fence(lines []string) string {
	longest := 2
	for _, l := range lines {
		for _, m := range regexp.MustCompile("`+").FindAllString(l, -1) {
			longest = max(longest, len(m))
		}
	}
	return strings.Repeat("`", longest+1)
}

func (r *renderer) block(caption string, lines []string) {
	f := fence(lines)
	r.body = append(r.body, "", caption, f)
	r.body = append(r.body, lines...)
	r.body = append(r.body, f)
}

// quote is `quote <path>` (the whole file, verbatim) or `quote <path>
// <regex>` (every matching line as path:line: text). Either must find
// something at BASE.
func (r *renderer) quote(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("quote takes a path and an optional regex")
	}
	p := args[0]
	if !r.t.IsFile(p) {
		return fmt.Errorf("%s is not a file at BASE", p)
	}
	lines := r.t.Lines(p)
	if len(args) == 1 {
		r.block(fmt.Sprintf("`%s` at BASE, lines 1-%d, verbatim:", p, len(lines)), lines)
		return nil
	}
	re, err := regexp.Compile(strings.Join(args[1:], " "))
	if err != nil {
		return err
	}
	var hits []string
	for i, l := range lines {
		if re.MatchString(l) {
			hits = append(hits, fmt.Sprintf("%s:%d: %s", p, i+1, l))
		}
	}
	if len(hits) == 0 {
		return fmt.Errorf("%s has no line matching %s at BASE", p, re)
	}
	r.block(fmt.Sprintf("`%s` at BASE, the lines matching `%s`, verbatim:", p, re), hits)
	return nil
}

// declarations quotes, for each identifier an inline span above names and
// the brief does not declare, the line declaring it at BASE, in the
// directories of PATHS or a file the body cites.
func (r *renderer) declarations() {
	b := r.sofar()
	files := r.candidateFiles(b)
	decl := declared(b, r.t)
	var hits []string
	seen := map[string]bool{}
	for _, s := range b.Spans() {
		if s.Fenced || definitional(s.Text) {
			continue
		}
		for _, w := range codeWords(s.Text) {
			if seen[w] || decl.has(w) {
				continue
			}
			seen[w] = true
			if at, line, ok := findDecl(r.t, files, w); ok {
				hits = append(hits, fmt.Sprintf("%s: %s", at, line))
			}
		}
	}
	if len(hits) > 0 {
		r.block("Every name above as BASE declares it (file:line: the declaring line, verbatim):", hits)
	}
}

func (r *renderer) candidateFiles(b Brief) []string {
	dirs := map[string]bool{}
	for _, p := range r.paths {
		dirs[path.Dir(p)] = true
	}
	var out []string
	cited := map[string]bool{}
	for _, c := range b.Cites(r.t) {
		cited[c.Path] = true
	}
	for _, f := range r.t.Files() {
		if (dirs[path.Dir(f)] || cited[f]) && !strings.HasSuffix(f, ".md") {
			out = append(out, f)
		}
	}
	return out
}

var (
	goMethod   = `^func\s*\([^)]*\)\s*`
	typeLed    = regexp.MustCompile(`^[A-Za-z_][\w<>\[\],.\s\*&]*[\s\*&]$`)
	localDecl  = regexp.MustCompile(`^\s+(?:var|let|const|local|val|int|bool|void)\b`)
	notTypeLed = regexp.MustCompile(`^\s*(return|if|else|while|for|switch|case|new|throw|do|assert|await|yield)\b`)
	enumLine   = regexp.MustCompile(`^\s*(?:pub\s+|export\s+)?enum\b`)
)

// isDecl is whether line declares w: a definition line naming w before any
// ( = : {, a Go method, an Odin w ::, a #define, an enum line holding w, or
// a C/Java-style typed declaration of w as a function.
func isDecl(line, w string) bool {
	loc := regexp.MustCompile(`\b` + regexp.QuoteMeta(w) + `\b`).FindStringIndex(line)
	if loc == nil {
		return false
	}
	prefix, rest := line[:loc[0]], strings.TrimSpace(line[loc[1]:])
	switch {
	case regexp.MustCompile(goMethod + regexp.QuoteMeta(w) + `\b`).MatchString(line):
		return true
	case strings.HasPrefix(rest, "::") && strings.TrimSpace(prefix) == "":
		return true
	case strings.HasPrefix(strings.TrimSpace(prefix), "#define"):
		return true
	case enumLine.MatchString(line):
		return true
	case localDecl.MatchString(line):
		return false
	case definer.MatchString(line) && !strings.ContainsAny(prefix, "(=:{\"'"):
		return true
	}
	return strings.HasPrefix(rest, "(") && typeLed.MatchString(prefix) && !notTypeLed.MatchString(prefix) && !strings.HasSuffix(strings.TrimSpace(line), ";")
}

func findDecl(t *Tree, files []string, w string) (string, string, bool) {
	holders := t.WithWord(w)
	for _, f := range files {
		if !contains(holders, f) {
			continue
		}
		for i, l := range t.Lines(f) {
			if isDecl(l, w) {
				return fmt.Sprintf("%s:%d", f, i+1), l, true
			}
		}
	}
	return "", "", false
}

// sections quotes every § the body cites, verbatim from its heading to the
// next heading of the same or a higher level; `sections <n>` pins a section
// longer than n lines by its line range and sha256 instead of quoting it.
func (r *renderer) sections(args []string) error {
	limit := 0
	if len(args) == 1 {
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return fmt.Errorf("sections takes an optional line limit: %w", err)
		}
		if n < 1 {
			return fmt.Errorf("sections takes a positive line limit, not %d", n)
		}
		limit = n
	}
	seen := map[string]bool{}
	for _, ref := range r.sofar().SectionRefs(r.t) {
		key := ref.Doc + "§" + ref.Number
		if ref.Doc == "" || seen[key] {
			continue
		}
		seen[key] = true
		lines := r.t.Lines(ref.Doc)
		start, level := Heading(lines, ref.Number)
		if start < 0 {
			return fmt.Errorf("%s has no heading §%s at BASE", ref.Doc, ref.Number)
		}
		end := start + 1
		for ; end < len(lines); end++ {
			if l := len(lines[end]) - len(strings.TrimLeft(lines[end], "#")); l > 0 && l <= level && strings.HasPrefix(lines[end][l:], " ") {
				break
			}
		}
		if limit > 0 && end-start > limit {
			sum := sha256.Sum256([]byte(strings.Join(lines[start:end], "\n")))
			r.body = append(r.body, "", fmt.Sprintf("`%s` §%s at BASE is lines %d-%d (%d lines, sha256 `%x` of those lines joined by newlines): read it there.", ref.Doc, ref.Number, start+1, end, end-start, sum))
			continue
		}
		r.block(fmt.Sprintf("`%s` §%s at BASE, lines %d-%d, verbatim:", ref.Doc, ref.Number, start+1, end), lines[start:end])
	}
	return nil
}

// fixtures pins every BASE file the body cites that is not one of PATHS and
// not a document: its size and sha256.
func (r *renderer) fixtures() {
	b := r.sofar()
	rows := []string{"| file at BASE | bytes | sha256 |", "|---|---|---|"}
	seen := map[string]bool{}
	for _, c := range b.Cites(r.t) {
		if seen[c.Path] || !r.t.IsFile(c.Path) || b.InPaths(c.Path) || strings.HasSuffix(c.Path, ".md") {
			continue
		}
		seen[c.Path] = true
		text, err := r.t.Read(c.Path)
		if err != nil {
			continue
		}
		rows = append(rows, fmt.Sprintf("| `%s` | %d | `%x` |", c.Path, len(text), sha256.Sum256([]byte(text))))
	}
	if len(rows) > 2 {
		r.body = append(r.body, "", "Every BASE file cited above, pinned:", "")
		r.body = append(r.body, rows...)
	}
}

func (r *renderer) retired() {
	terms := Retired(r.t)
	if len(terms) == 0 {
		return
	}
	var lines []string
	for _, term := range sortedKeys(terms) {
		lines = append(lines, fmt.Sprintf("%s: %s", terms[term], term))
	}
	r.block("Terms BASE marks RETIRED (never a verdict):", lines)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
