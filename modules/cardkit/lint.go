package cardkit

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// Finding is one defect lint or Judge found: its class (docs/CARD-KIT.md,
// the defect classes A to J), the brief line it is on (0: the whole
// brief), what is wrong and the fix.
type Finding struct {
	Class string
	Line  int
	What  string
	Fix   string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s line %d: %s (fix: %s)", f.Class, f.Line, f.What, f.Fix)
}

// Options are lint's project inputs: Tokens are verdict words the card's
// referee scores (each must be live in the BASE spec).
type Options struct {
	Tokens []string
	Known  []string // language and toolchain names no BASE file holds (the project's fact sheet lists them)
	// TokenSources are the BASE path prefixes the referee scores verdicts
	// against (a conformance corpus, the spec); none: every .md document.
	TokenSources []string
}

// Lint is every mechanical defect of brief b against BASE tree t, by line.
func Lint(b Brief, t *Tree, o Options) []Finding {
	var out []Finding
	out = append(out, lintForm(b)...)
	out = append(out, lintPaths(b, t)...)
	out = append(out, lintSections(b, t)...)
	out = append(out, lintIdentifiers(b, t, o.Known)...)
	out = append(out, lintRetired(b, t, o)...)
	out = append(out, lintControl(b)...)
	out = append(out, lintLocal(b)...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

func lintForm(b Brief) []Finding {
	var out []Finding
	for _, key := range []string{"PATHS", "DONE-WHEN"} {
		if b.Field(key) == "" {
			out = append(out, Finding{"form", 0, "no " + key + " line", "add " + key + ": to the header"})
		}
	}
	for _, gate := range b.Fields["DONE-WHEN"] {
		if _, why := edge.ParseGate(gate); why != "" {
			out = append(out, Finding{"form", b.FieldLine["DONE-WHEN"], "DONE-WHEN is not one command: " + why, "write it as one command (sh -c '...' for a shell)"})
		}
	}
	if len(b.Body) == 0 {
		out = append(out, Finding{"form", 0, "no body after the header", "add the task after a blank line"})
	}
	return out
}

// lintPaths is class B: every cited path exists at BASE or is one of PATHS.
func lintPaths(b Brief, t *Tree) []Finding {
	var out []Finding
	seen := map[string]bool{}
	for _, c := range b.Cites(t) {
		if t.Has(c.Path) || b.InPaths(c.Path) || seen[c.Path] {
			continue
		}
		seen[c.Path] = true
		out = append(out, Finding{"B", c.Line, c.Path + " is not at BASE and not in PATHS", "cite a path BASE has, or add it to PATHS if the card creates it"})
	}
	return out
}

// lintSections is class B: every §N names a document whose heading N exists.
func lintSections(b Brief, t *Tree) []Finding {
	var out []Finding
	for _, r := range b.SectionRefs(t) {
		if r.Doc == "" {
			out = append(out, Finding{"B", r.Line, "§" + r.Number + " names no document", "cite the document before the section (docs/X.md §" + r.Number + ")"})
			continue
		}
		if i, _ := Heading(t.Lines(r.Doc), r.Number); i < 0 {
			out = append(out, Finding{"B", r.Line, r.Doc + " has no heading §" + r.Number, "cite a heading the document has at BASE"})
		}
	}
	return out
}

var (
	definer = regexp.MustCompile(`^\s*(?:export\s+|pub\s+|public\s+|static\s+|private\s+|inline\s+|final\s+|abstract\s+|sealed\s+|data\s+)*(?:func|def|fn|function|proc|class|struct|interface|object|enum|type|message|table|record|val|var|let|const|fun|local|void|int|bool|module|package|namespace)\b`)
	// arrowSig is a signature the brief states: name(params) -> result.
	arrowSig = regexp.MustCompile(`^\s*[A-Za-z_]\w*\s*\([^)]*\)\s*->`)
	// binding is a name the brief binds in an expression: x = ..., x := ...
	binding = regexp.MustCompile(`(?:^|[\s(,;])([A-Za-z_]\w*)\s*:?=[^=]`)
)

// definitional is whether span s introduces names: a definition keyword
// line, a stated signature (f(...) -> T), or a value shape ([...], {...}).
func definitional(s string) bool {
	t := strings.TrimSpace(s)
	return definer.MatchString(s) || arrowSig.MatchString(s) || odinDecl.MatchString(s) || t != "" && strings.ContainsRune(`[{("'`, rune(t[0]))
}

var (
	odinDecl = regexp.MustCompile(`^\s*[A-Za-z_]\w*\s*::`)
	// declaringProse is prose that introduces the span after it: Define
	// `f`, a class `C`, a helper named `h`.
	declaringProse = regexp.MustCompile(`(?i)\b(?:define|defines|create|creates|provide|provides|implement|implements|export|exports|add|adds|named|called|class|function|method|helper|struct|object|module)\s*(?:an?\s+|the\s+)?$`)
	joiner         = regexp.MustCompile(`^\s*(?:,|and|or|/|,\s*and)\s*$`)
)

// proseDeclared is, for each inline span (by line and order), whether the
// prose before it introduces it, directly or joined (and, or, a comma) to
// a span that is.
func proseDeclared(line string) []bool {
	var out []bool
	last, prev := 0, false
	for _, loc := range inlineCode.FindAllStringIndex(line, -1) {
		before := line[last:loc[0]]
		d := declaringProse.MatchString(before) || prev && joiner.MatchString(before)
		out = append(out, d)
		last, prev = loc[1], d
	}
	return out
}

// names is what the brief itself introduces: the words of its fenced
// blocks, of a definitional span and of its PATHS names, the names an
// expression span binds, the prefixes it declares (a span ending in _, or
// one the line calls a prefix), and the patterns a definition with a
// placeholder declares (type R<min>_<max>; a one-letter type T in New T).
type names struct {
	words    map[string]bool
	prefixes []string
	patterns []*regexp.Regexp
}

func (n names) has(w string) bool {
	if n.words[w] {
		return true
	}
	for _, p := range n.prefixes {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	for _, re := range n.patterns {
		if re.MatchString(w) {
			return true
		}
	}
	return false
}

var prefixWord = regexp.MustCompile(`(?i)prefix`)

func declared(b Brief, t *Tree) names {
	n := names{words: map[string]bool{}}
	order := map[int]int{}
	quoted := b.baseQuoted()
	for _, s := range b.Spans() {
		if quoted[s.Line-b.BodyStart] {
			continue
		}
		line := b.Body[s.Line-b.BodyStart]
		introduced := false
		if !s.Fenced {
			introduced = proseDeclared(line)[order[s.Line]]
			order[s.Line]++
		}
		first, _, slash := strings.Cut(s.Text, "/")
		switch {
		case s.Fenced || definitional(s.Text) || introduced || slash && !t.IsDir(strings.TrimSpace(first)):
			for _, w := range Words(s.Text) {
				n.words[w] = true
			}
			n.patterns = append(n.patterns, placeholderPatterns(s.Text)...)
		case strings.HasSuffix(s.Text, "_") && len(Words(s.Text)) == 1:
			n.prefixes = append(n.prefixes, s.Text)
		case prefixWord.MatchString(line) && len(Words(s.Text)) == 1:
			n.prefixes = append(n.prefixes, s.Text)
		}
		for _, m := range binding.FindAllStringSubmatch(s.Text, -1) {
			n.words[m[1]] = true
		}
	}
	for _, p := range b.Paths {
		for _, w := range Words(strings.NewReplacer(".", " ", "-", " ").Replace(path.Base(p))) {
			n.words[w] = true
		}
	}
	n.patterns = append(n.patterns, typeVariablePatterns(n.words)...)
	return n
}

var placeholderName = regexp.MustCompile(`[A-Za-z_]\w*(?:<[^<>]*>\w*)+`)

// placeholderPatterns is a definition's names holding a placeholder, as
// patterns: R<min>_<max> matches R0_5.
func placeholderPatterns(s string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, m := range placeholderName.FindAllString(s, -1) {
		parts := regexp.MustCompile(`<[^<>]*>`).Split(m, -1)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		out = append(out, regexp.MustCompile("^"+strings.Join(parts, `[A-Za-z0-9_]+`)+"$"))
	}
	return out
}

// typeVariablePatterns treats a declared one-letter capital type name T as
// a type variable: a declared NewT or _read_T matches NewBenchInts.
func typeVariablePatterns(words map[string]bool) []*regexp.Regexp {
	var out []*regexp.Regexp
	for v := 'A'; v <= 'Z'; v++ {
		if !words[string(v)] {
			continue
		}
		for w := range words {
			if len(w) > 1 && strings.HasSuffix(w, string(v)) {
				out = append(out, regexp.MustCompile("^"+regexp.QuoteMeta(strings.TrimSuffix(w, string(v)))+`[A-Za-z0-9_]+$`))
			}
		}
	}
	return out
}

var (
	quoted      = regexp.MustCompile(`"[^"]*"|'[^']*'`)
	tokenRun    = regexp.MustCompile(`[A-Za-z0-9_]+`)
	memberPair  = regexp.MustCompile(`([A-Za-z_]\w*)\.([A-Za-z_]\w*)`)
	placeholder = "<>{}*$%"
)

// codeWords is the identifiers of an inline span the lint checks: outside
// quotes, not touching a placeholder, at least three bytes, not a number.
func codeWords(span string) []string {
	s := quoted.ReplaceAllString(span, " ")
	var out []string
	for _, loc := range tokenRun.FindAllStringIndex(s, -1) {
		w := s[loc[0]:loc[1]]
		if len(w) < 3 || w[0] >= '0' && w[0] <= '9' || isDigest(w) || loc[0] > 0 && s[loc[0]-1] == '-' {
			continue
		}
		if loc[0] > 0 && strings.IndexByte(placeholder, s[loc[0]-1]) >= 0 || loc[1] < len(s) && strings.IndexByte(placeholder, s[loc[1]]) >= 0 {
			continue
		}
		out = append(out, w)
	}
	return out
}

// isDigest is a hex run of 8 or more digits holding a digit (bytes or a
// sha), not a name.
func isDigest(w string) bool {
	if len(w) < 8 || !strings.ContainsAny(w, "0123456789") {
		return false
	}
	for i := 0; i < len(w); i++ {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(w[i])) {
			return false
		}
	}
	return true
}

// lintIdentifiers is classes A and C: every identifier an inline span shows
// is declared by the brief, known to the project, or found at BASE; a
// member Type.y is found in one BASE file with its owner; and a span that
// leads with a name, on a line citing one BASE code file, names it there.
func lintIdentifiers(b Brief, t *Tree, known []string) []Finding {
	var out []Finding
	decl := declared(b, t)
	for _, k := range known {
		decl.words[k] = true
	}
	lineFile := soleCitedFile(b, t)
	seen := map[string]bool{}
	add := func(line int, what, fix string) {
		if !seen[what] {
			seen[what] = true
			out = append(out, Finding{"A", line, what, fix})
		}
	}
	for _, s := range b.Spans() {
		if s.Fenced || definitional(s.Text) || strings.Contains(s.Text, "/") {
			continue
		}
		for i, w := range codeWords(s.Text) {
			if f := missingWord(w, i == 0 && leads(s.Text, w), s.Line, decl, lineFile, t); f != "" {
				add(s.Line, f, "quote the name from BASE (nova-sprint card render pulls it), or declare it in the brief")
			}
		}
		for _, m := range memberPair.FindAllStringSubmatch(quoted.ReplaceAllString(s.Text, " "), -1) {
			if m[1][0] < 'A' || m[1][0] > 'Z' || decl.has(m[1]) || decl.has(m[2]) || len(t.WithWord(m[1])) == 0 || len(t.WithWord(m[2])) == 0 {
				continue
			}
			if !together(t, m[1], m[2]) {
				add(s.Line, "`"+m[0]+"`: no BASE file holds both "+m[1]+" and "+m[2], "quote the member from its declaring file")
			}
		}
	}
	return out
}

// leads is whether span s starts with w (a name, or a call of it).
func leads(s, w string) bool { return strings.HasPrefix(strings.TrimSpace(s), w) }

func missingWord(w string, lead bool, line int, decl names, lineFile map[int]string, t *Tree) string {
	if decl.has(w) || strings.HasSuffix(w, "_") {
		return ""
	}
	files := t.WithWord(w)
	if len(files) == 0 {
		return "`" + w + "` is not at BASE and the brief does not declare it"
	}
	if f, ok := lineFile[line]; ok && lead && !contains(files, f) {
		return "`" + w + "` is not in " + f + ", the file its line cites"
	}
	return ""
}

var bareFile = regexp.MustCompile(`(?:^|[\s(` + "`" + `])([A-Za-z0-9_.-]+\.[A-Za-z0-9]+)(?:$|[\s),;:` + "`" + `])`)

// codeExt are the extensions of files that hold declarations.
var codeExt = map[string]bool{".go": true, ".py": true, ".gd": true, ".kt": true, ".scala": true, ".zig": true, ".odin": true, ".rs": true,
	".c": true, ".h": true, ".hpp": true, ".cpp": true, ".cs": true, ".java": true, ".js": true, ".mjs": true, ".lua": true,
	".moo": true, ".goose": true, ".lobster": true, ".tmpl": true, ".ts": true, ".rb": true, ".swift": true}

// soleCitedFile is, for each body line citing exactly one BASE file that is
// not one of PATHS, that file.
func soleCitedFile(b Brief, t *Tree) map[int]string {
	per := map[int]map[string]bool{}
	note := func(line int, p string) {
		if per[line] == nil {
			per[line] = map[string]bool{}
		}
		per[line][p] = true
	}
	for _, c := range b.Cites(t) {
		note(c.Line, c.Path)
	}
	for _, i := range b.prose() {
		for _, m := range bareFile.FindAllStringSubmatch(b.Body[i], -1) {
			if !strings.Contains(m[1], "/") {
				note(b.BodyStart+i, "bare:"+m[1])
			}
		}
	}
	out := map[int]string{}
	for line, set := range per {
		if len(set) != 1 {
			continue
		}
		for p := range set {
			if t.IsFile(p) && !b.InPaths(p) && codeExt[path.Ext(p)] {
				out[line] = p
			}
		}
	}
	return out
}

func together(t *Tree, a, b string) bool {
	bs := t.WithWord(b)
	for _, f := range t.WithWord(a) {
		if contains(bs, f) {
			return true
		}
	}
	return false
}

func contains(sorted []string, s string) bool {
	i := sort.SearchStrings(sorted, s)
	return i < len(sorted) && sorted[i] == s
}

var retiredRow = regexp.MustCompile("^\\|\\s*`([A-Za-z_][A-Za-z0-9_]*)`\\s*\\|\\s*RETIRED")

// Retired is every term a BASE document's table marks RETIRED (| `term` |
// RETIRED ...), with the file:line that retires it.
func Retired(t *Tree) map[string]string {
	out := map[string]string{}
	for _, f := range t.Files() {
		if !strings.HasSuffix(f, ".md") {
			continue
		}
		for i, l := range t.Lines(f) {
			if m := retiredRow.FindStringSubmatch(l); m != nil {
				out[m[1]] = fmt.Sprintf("%s:%d", f, i+1)
			}
		}
	}
	return out
}

// lintRetired is class G: no span uses a retired term except on a line that
// says it is retired, and every referee verdict token is live in a BASE
// document.
func lintRetired(b Brief, t *Tree, o Options) []Finding {
	var out []Finding
	tokens := o.Tokens
	retired := Retired(t)
	for _, s := range b.Spans() {
		if s.Fenced {
			continue
		}
		for _, w := range Words(s.Text) {
			if at, ok := retired[w]; ok && !strings.Contains(strings.ToLower(b.Body[s.Line-b.BodyStart]), "retire") {
				out = append(out, Finding{"G", s.Line, "`" + w + "` is retired (" + at + ")", "use the live term the spec names in its place"})
			}
		}
	}
	for _, tok := range tokens {
		if at, ok := retired[tok]; ok {
			out = append(out, Finding{"G", 0, "verdict token " + tok + " is retired (" + at + ")", "score the live verdict the spec names in its place"})
		} else if !inSources(t.WithWord(tok), o.TokenSources) {
			out = append(out, Finding{"G", 0, "verdict token " + tok + " is in no source the referee scores against (" + sourcesText(o.TokenSources) + ")", "score a verdict the source names, and cite it by file:line"})
		}
	}
	return append(out, lintTokenCites(b, t, tokens, o.TokenSources)...)
}

func inSources(files, sources []string) bool {
	for _, f := range files {
		if len(sources) == 0 && strings.HasSuffix(f, ".md") {
			return true
		}
		for _, s := range sources {
			if strings.HasPrefix(f, s) {
				return true
			}
		}
	}
	return false
}

func sourcesText(sources []string) string {
	if len(sources) == 0 {
		return "the BASE documents"
	}
	return strings.Join(sources, ", ")
}

// lintTokenCites is class G: a line that shows a verdict token as code and
// cites documents or token sources must cite one that holds the token.
func lintTokenCites(b Brief, t *Tree, tokens, sources []string) []Finding {
	if len(tokens) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, tok := range tokens {
		want[tok] = true
	}
	files := map[int][]string{}
	for _, c := range b.Cites(t) {
		if t.IsFile(c.Path) && !b.InPaths(c.Path) && (inSources([]string{c.Path}, sources) || strings.HasSuffix(c.Path, ".md")) {
			files[c.Line] = append(files[c.Line], c.Path)
		}
	}
	var out []Finding
	for _, i := range b.prose() {
		n := b.BodyStart + i
		if len(files[n]) == 0 {
			continue
		}
		var code []string
		for _, m := range inlineCode.FindAllStringSubmatch(b.Body[i], -1) {
			code = append(code, Words(m[1])...)
		}
		for _, w := range code {
			if want[w] && !anyHolds(t, files[n], w) {
				out = append(out, Finding{"G", n, "`" + w + "` is cited to " + strings.Join(files[n], ", ") + ", which does not hold it", "cite the file:line that names the verdict"})
				want[w] = false
			}
		}
	}
	return out
}

func anyHolds(t *Tree, files []string, w string) bool {
	holders := t.WithWord(w)
	for _, f := range files {
		if contains(holders, f) {
			return true
		}
	}
	return false
}

var negativeControl = regexp.MustCompile(`(?i)negative[ _-]?control`)

// lintControl is class H: the brief requires a negative control.
func lintControl(b Brief) []Finding {
	if negativeControl.MatchString(strings.Join(b.Body, "\n")) || negativeControl.MatchString(b.Field("DONE-WHEN")) {
		return nil
	}
	return []Finding{{"H", 0, "no negative control", "require a test that plants the fault the feature guards against and goes red"}}
}

var localPath = regexp.MustCompile("(?:^|[\\s`(\"'=])(~/|\\$HOME/|/home/|/Users/|/var/tmp/|/opt/|/tmp/)")

// lintLocal is class I: the body cites no machine-local path (the header's
// TEST and DONE-WHEN may name the bench toolchain).
func lintLocal(b Brief) []Finding {
	var out []Finding
	for _, i := range b.prose() {
		l := b.Body[i]
		if m := localPath.FindStringSubmatch(l); m != nil {
			out = append(out, Finding{"I", b.BodyStart + i, "cites a machine-local path (" + m[1] + "...)", "name the repository path, or the toolchain by its variable"})
		}
	}
	return out
}
