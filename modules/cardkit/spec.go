package cardkit

import (
	"fmt"
	"strings"
)

// Spec is a card spec (docs/CARD-KIT.md): the header a brief gets and the
// body directives render runs in order. A project's adapter writes specs;
// render pulls every fact a directive names from the BASE tree.
type Spec struct {
	Tier, Base         string
	Globs, Create      []string // PATHS: globs matched at BASE, then files the card creates
	Needs, After, Prio string
	Test, DoneWhen     []string
	Tags               string
	Body               []Directive
}

// Directive is one body step: text, include, section, quote, declarations,
// sections, fixtures or retired, with its arguments; Text holds a text
// directive's lines.
type Directive struct {
	Verb string
	Args []string
	Text []string
	Line int
}

var bodyVerbs = map[string]bool{"text": true, "include": true, "section": true, "quote": true,
	"declarations": true, "sections": true, "fixtures": true, "retired": true}

// ParseSpec reads a spec: one directive per line, # comments, and
// `text <<END` ... `END` for a block of literal lines.
func ParseSpec(src string) (Spec, error) {
	var s Spec
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		verb, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		if verb == "" || strings.HasPrefix(verb, "#") {
			continue
		}
		if verb == "text" {
			d, next, err := textDirective(lines, i, line)
			if err != nil {
				return s, err
			}
			s.Body, i = append(s.Body, d), next
			continue
		}
		if bodyVerbs[verb] {
			s.Body = append(s.Body, Directive{Verb: verb, Args: strings.Fields(rest), Line: i + 1})
			continue
		}
		if err := s.header(verb, strings.TrimSpace(rest)); err != nil {
			return s, fmt.Errorf("spec line %d: %w", i+1, err)
		}
	}
	return s, s.complete()
}

func textDirective(lines []string, i int, line string) (Directive, int, error) {
	_, rest, _ := strings.Cut(line, "text")
	rest = strings.TrimPrefix(rest, " ")
	d := Directive{Verb: "text", Line: i + 1}
	tag, heredoc := strings.CutPrefix(strings.TrimSpace(rest), "<<")
	if !heredoc {
		d.Text = []string{rest}
		return d, i, nil
	}
	for j := i + 1; j < len(lines); j++ {
		if lines[j] == tag {
			return d, j, nil
		}
		d.Text = append(d.Text, lines[j])
	}
	return d, 0, fmt.Errorf("spec line %d: text <<%s has no closing %s line", i+1, tag, tag)
}

func (s *Spec) header(verb, rest string) error {
	if rest == "" {
		return fmt.Errorf("%s has no value", verb)
	}
	switch verb {
	case "tier":
		s.Tier = rest
	case "base":
		s.Base = rest
	case "paths":
		s.Globs = append(s.Globs, strings.Fields(rest)...)
	case "create":
		s.Create = append(s.Create, strings.Fields(rest)...)
	case "needs":
		s.Needs = rest
	case "after":
		s.After = rest
	case "priority":
		s.Prio = rest
	case "test":
		s.Test = append(s.Test, rest)
	case "done-when":
		s.DoneWhen = append(s.DoneWhen, rest)
	case "tags":
		s.Tags = rest
	default:
		return fmt.Errorf("unknown directive %q", verb)
	}
	return nil
}

func (s *Spec) complete() error {
	switch {
	case s.Tier == "":
		return fmt.Errorf("spec has no tier")
	case len(s.Globs) == 0 && len(s.Create) == 0:
		return fmt.Errorf("spec has no paths")
	case len(s.DoneWhen) == 0:
		return fmt.Errorf("spec has no done-when")
	case len(s.Body) == 0:
		return fmt.Errorf("spec has no body directive")
	}
	return nil
}
