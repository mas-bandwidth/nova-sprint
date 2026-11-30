package card

import (
	"regexp"
	"slices"
	"strings"
)

// RouteField is the brief's metadata line a card that needs a device or a
// route declares it with (CARD-CONTRACT "Routes"): `NEEDS-ROUTE: <name>`,
// one name per line, the line repeated for more. It is read here only, so
// add's admission, the deal (steps: only rows that serve every route) and a
// fault naming a missing route all read one parse.
const RouteField = "NEEDS-ROUTE"

// BriefField is every value of metadata field key in brief: the lines
// after the tier line up to the first blank line, `KEY: value`, the key
// exactly as given (the brief's keys are upper case). A brief the add lint
// refused never reaches the store, so this reads; it never judges.
func BriefField(brief, key string) []string {
	var out []string
	lines := strings.Split(strings.ReplaceAll(brief, "\r\n", "\n"), "\n")
	for _, line := range lines[min(1, len(lines)):] {
		if strings.TrimSpace(line) == "" {
			break
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.TrimSpace(k) == key {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// NeedsRoutes is the routes brief declares (RouteField), in brief order,
// each once; none for a card that needs none.
func NeedsRoutes(brief string) []string {
	var out []string
	for _, r := range BriefField(brief, RouteField) {
		if r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// TagsField is the brief's metadata line that tags a card for its
// stream's referee (CARD-CONTRACT "Trial isolation"): `TAGS: lang=go
// slot=3`, key=value pairs split by spaces or commas, given once.
const TagsField = "TAGS"

var tagRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]{0,63})=([A-Za-z0-9._-]{1,128})$`)

// Tags is brief's TAGS as key, value pairs in brief order; ok false when a
// pair is not key=value (a key: a letter then letters, digits or _, at most
// 64; a value: 1 to 128 of a-z A-Z 0-9 . _ -) or a key is given twice.
func Tags(brief string) (tags [][2]string, ok bool) {
	for _, line := range BriefField(brief, TagsField) {
		for _, f := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' }) {
			m := tagRE.FindStringSubmatch(f)
			if m == nil || slices.ContainsFunc(tags, func(t [2]string) bool { return t[0] == m[1] }) {
				return nil, false
			}
			tags = append(tags, [2]string{m[1], m[2]})
		}
	}
	return tags, true
}

// BaseField is the brief's metadata line that pins a trial card's base
// (CARD-CONTRACT "Trial isolation"): `BASE: <40-hex commit>`, the exact
// commit every attempt of it starts from, never the stream's head.
const BaseField = "BASE"

var pinnedBase_internal = regexp.MustCompile(`^[0-9a-f]{40}$`)

// PinnedBase is brief's BASE commit, "" when it names none or not one
// full lowercase sha, or names more than one.
func PinnedBase(brief string) string {
	if v := BriefField(brief, BaseField); len(v) == 1 && pinnedBase_internal.MatchString(v[0]) {
		return v[0]
	}
	return ""
}
