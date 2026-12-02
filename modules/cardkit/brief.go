package cardkit

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Brief is a brief's header (tier, then KEY: value lines up to the first
// blank line) and its body.
type Brief struct {
	Tier      string
	Fields    map[string][]string // header key -> its values, in order
	FieldLine map[string]int      // header key -> the line it first appears on
	Paths     []string            // PATHS, split
	Body      []string            // the lines after the blank line
	BodyStart int                 // the 1-based line number of Body[0]
}

// ParseBrief reads a brief's form: its first line "tier: <tier>", header
// lines up to the first blank line, then the body.
func ParseBrief(text string) (Brief, error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSuffix(text, "\n"), "\r\n", "\n"), "\n")
	b := Brief{Fields: map[string][]string{}, FieldLine: map[string]int{}}
	tier, ok := strings.CutPrefix(lines[0], "tier: ")
	if !ok || strings.TrimSpace(tier) == "" {
		return b, fmt.Errorf("line 1 must be tier: <tier>")
	}
	b.Tier = strings.TrimSpace(tier)
	i := 1
	for ; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
		key, value, ok := strings.Cut(lines[i], ":")
		if !ok || key != strings.ToUpper(key) || strings.ContainsAny(key, " \t") {
			return b, fmt.Errorf("line %d is not a KEY: value header line", i+1)
		}
		if _, seen := b.FieldLine[key]; !seen {
			b.FieldLine[key] = i + 1
		}
		b.Fields[key] = append(b.Fields[key], strings.TrimSpace(value))
	}
	for _, p := range strings.Split(b.Field("PATHS"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			b.Paths = append(b.Paths, p)
		}
	}
	if i < len(lines) {
		b.Body, b.BodyStart = lines[i+1:], i+2
	}
	return b, nil
}

// Field is key's first value, or "".
func (b Brief) Field(key string) string {
	if v := b.Fields[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// InPaths is whether p is one of PATHS, or a directory holding one.
func (b Brief) InPaths(p string) bool {
	for _, q := range b.Paths {
		if q == p || strings.HasPrefix(q, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}

// Span is a piece of a body that the brief presents as code: an inline
// `span`, or a line of a fenced block.
type Span struct {
	Text   string
	Line   int  // 1-based line in the brief
	Fenced bool // a line of a ``` block
}

var inlineCode = regexp.MustCompile("`([^`]+)`")

// Fenced is, for each body line, whether it is inside a fenced block (a
// fence line itself counts as fenced). A block opened by n backticks closes
// at a line of at least n backticks and nothing else.
func (b Brief) Fenced() []bool {
	out := make([]bool, len(b.Body))
	open := 0
	for i, line := range b.Body {
		s := strings.TrimSpace(line)
		n := len(s) - len(strings.TrimLeft(s, "`"))
		switch {
		case open == 0 && n >= 3:
			open, out[i] = n, true
		case open > 0 && n >= open && n == len(s):
			open, out[i] = 0, true
		default:
			out[i] = open > 0
		}
	}
	return out
}

// baseQuoted is, for each body line, whether it is inside a fenced block
// that render pulled from BASE (its caption, the line before the fence,
// says "at BASE" or "BASE declares"): BASE's words, not the brief's.
func (b Brief) baseQuoted() []bool {
	fenced := b.Fenced()
	out := make([]bool, len(b.Body))
	quoted := false
	for i := range b.Body {
		if fenced[i] && (i == 0 || !fenced[i-1]) {
			caption := ""
			if i > 0 {
				caption = b.Body[i-1]
			}
			quoted = strings.Contains(caption, "at BASE") || strings.Contains(caption, "BASE declares") || strings.Contains(caption, "BASE marks")
		}
		out[i] = fenced[i] && quoted
	}
	return out
}

// prose is the indices of the body lines outside fenced blocks.
func (b Brief) prose() []int {
	var out []int
	for i, f := range b.Fenced() {
		if !f {
			out = append(out, i)
		}
	}
	return out
}

// Spans is every code span of the body, in order.
func (b Brief) Spans() []Span {
	var out []Span
	fenced := b.Fenced()
	for i, line := range b.Body {
		n := b.BodyStart + i
		s := strings.TrimSpace(line)
		switch {
		case fenced[i] && strings.HasPrefix(s, "```"):
		case fenced[i]:
			out = append(out, Span{Text: line, Line: n, Fenced: true})
		default:
			for _, m := range inlineCode.FindAllStringSubmatch(line, -1) {
				out = append(out, Span{Text: m[1], Line: n})
			}
		}
	}
	return out
}

// Cite is a repository path a body line names.
type Cite struct {
	Path string
	Line int
	Col  int // byte offset in the line
}

var pathToken = regexp.MustCompile(`[A-Za-z0-9_.@+-]+(?:/[A-Za-z0-9_.@+<>{}*-]*)+`)

// Cites is every repository path the body names: a token holding a '/'
// whose first segment is a top-level entry of tree. A token holding a
// placeholder (<x>, {x}, *) is a pattern and not a citation; a/b.bin/.bits
// is shorthand for a/b.bin and a/b.bits.
func (b Brief) Cites(tree *Tree) []Cite {
	var out []Cite
	for _, i := range b.prose() {
		line := b.Body[i]
		for _, loc := range pathToken.FindAllStringIndex(line, -1) {
			if loc[0] > 0 && (line[loc[0]-1] == '/' || line[loc[0]-1] == '~' || line[loc[0]-1] == '$') {
				continue
			}
			p := strings.TrimRight(line[loc[0]:loc[1]], "./")
			first, _, _ := strings.Cut(p, "/")
			if !tree.IsDir(first) || strings.ContainsAny(p, "<>{}*") {
				continue
			}
			for _, q := range expandShorthand(p) {
				out = append(out, Cite{Path: q, Line: b.BodyStart + i, Col: loc[0]})
			}
		}
	}
	return out
}

func expandShorthand(p string) []string {
	stem, ext, ok := strings.Cut(p, "/.")
	if !ok {
		return []string{p}
	}
	return []string{stem, strings.TrimSuffix(stem, path.Ext(stem)) + "." + ext}
}

// SectionRef is a "§N" a body line names, with the document it belongs to:
// the nearest document cited before it on its line, or else earlier in its
// paragraph ("" when there is none).
type SectionRef struct {
	Doc, Number string
	Line        int
}

var (
	sectionMark = regexp.MustCompile(`(§§?)\s?(\d+(?:\.\d+)*(?:\s?[,–]\s?\d+(?:\.\d+)*)*)`)
	beforeMark  = regexp.MustCompile("([A-Za-z0-9][A-Za-z0-9_+-]*)`?\\s*$")
	standard    = regexp.MustCompile(`^[A-Z][A-Za-z+-]*\d`)
)

// SectionRefs is every § reference of the body.
func (b Brief) SectionRefs(tree *Tree) []SectionRef {
	docs := map[int][]Cite{}
	for _, c := range b.Cites(tree) {
		if strings.HasSuffix(c.Path, ".md") && tree.IsFile(c.Path) {
			docs[c.Line] = append(docs[c.Line], c)
		}
	}
	var out []SectionRef
	para := ""
	for _, i := range b.prose() {
		line, n := b.Body[i], b.BodyStart+i
		if strings.TrimSpace(line) == "" {
			para = ""
		}
		seen := docs[n] // the documents named on this line so far, by column
		for _, m := range sectionMark.FindAllStringSubmatchIndex(line, -1) {
			doc, ok := markDoc(tree, line[:m[0]], para, seen, m[0])
			if !ok {
				continue
			}
			seen = append(seen, Cite{Path: doc, Line: n, Col: m[0]})
			nums := line[m[4]:m[5]]
			if line[m[2]:m[3]] == "§" && !strings.Contains(nums, "–") {
				nums = strings.SplitN(nums, ",", 2)[0]
			}
			for _, num := range strings.FieldsFunc(nums, func(r rune) bool { return r == ',' || r == '–' }) {
				out = append(out, SectionRef{Doc: doc, Number: strings.TrimSpace(num), Line: n})
			}
		}
		if d := latest(seen, len(line)+1); d != "" {
			para = d
		}
	}
	return out
}

// latest is the document named last before col, or "".
func latest(cites []Cite, col int) string {
	doc, at := "", -1
	for _, c := range cites {
		if c.Col < col && c.Col > at && c.Path != "" {
			doc, at = c.Path, c.Col
		}
	}
	return doc
}

// markDoc is the document a § at col belongs to: a bare document name just
// before it (SPEC §4.3 is docs/SPEC.md), else the document named last
// before it on its line, else its paragraph's; false for another
// standard's section (C11 §6.2.2).
func markDoc(tree *Tree, before, para string, seen []Cite, col int) (string, bool) {
	if m := beforeMark.FindStringSubmatch(before); m != nil {
		if d := "docs/" + m[1] + ".md"; tree.IsFile(d) {
			return d, true
		}
		if standard.MatchString(m[1]) && !strings.HasSuffix(m[1], ".md") {
			return "", false
		}
	}
	if d := latest(seen, col); d != "" {
		return d, true
	}
	return para, true
}

// Heading is the line index of the markdown heading numbered number in
// lines ("### 4.3 Field types", "## 6. The oracle", "## §2.1 ..."), and its
// level; -1 when there is none.
func Heading(lines []string, number string) (int, int) {
	for i, l := range lines {
		level := len(l) - len(strings.TrimLeft(l, "#"))
		if level == 0 || level > 6 || !strings.HasPrefix(l[level:], " ") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l[level:]), "§"))
		if len(fields) > 0 && strings.TrimSuffix(fields[0], ".") == number {
			return i, level
		}
	}
	return -1, 0
}
