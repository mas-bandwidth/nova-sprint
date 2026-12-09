package card

import (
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

// AIField pins a card to one row (CARD-CONTRACT "AI and EFFORT"):
// `AI: <row>`, at most once. Its work is dealt to that row alone, on every
// attempt, bounce and escalation included; while the row is down, held or
// full the card waits and the unserved judgement says so. Reads are not
// pinned: a read is never on its author's row.
const AIField = "AI"

// EffortField is the effort the card's work runs at: `EFFORT: <level>`, one
// of Efforts, at most once. It rides with the card to the row (DEAL, take,
// show); a bench's worker passes it to a harness that takes an effort.
const EffortField = "EFFORT"

// Efforts are the levels EFFORT may name, lowest first.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// PinnedAI is the row brief pins its work to (AIField), "" for none.
func PinnedAI(brief string) string { return firstField(brief, AIField) }

// Effort is the effort brief names (EffortField), "" for none.
func Effort(brief string) string { return firstField(brief, EffortField) }

func firstField(brief, key string) string {
	if v := BriefField(brief, key); len(v) > 0 {
		return v[0]
	}
	return ""
}

// EffortRoutePrefix starts the route a missing-route fault names when a
// row cannot run a card's EFFORT (MissingRoute "effort-<level>"): the card
// waits for the coordinator, never dealt again by itself, since a pinned
// card would only come back to the same row.
const EffortRoutePrefix = "effort-"

// HarnessEfforts is the EFFORT levels each harness takes: claude's
// --effort takes all five; codex's model_reasoning_effort takes up to
// xhigh (OpenAI has no max); opencode has no effort flag. A harness not
// named here is unknown: nothing is refused for it.
var HarnessEfforts = map[string][]string{
	"claude":   Efforts,
	"codex":    {"low", "medium", "high", "xhigh"},
	"opencode": {},
}

// EffortServed is whether harness takes level, and whether the harness is
// one HarnessEfforts knows.
func EffortServed(harness, level string) (served, known bool) {
	levels, known := HarnessEfforts[harness]
	return !known || slices.Contains(levels, level), known
}
