package policy

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.starlark.net/starlark"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// The validator: each function checks one answer against its question's
// domain and returns the typed answer, or the refusal ("" when in domain).
// The refusal is the text after the subject in a Failure.

const maxSeconds = 86400

func refuse(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// kind is a value's type with its article: "a list", "an int".
func kind(v starlark.Value) string {
	if v == nil {
		return "nothing"
	}
	if strings.ContainsRune("aeiou", rune(v.Type()[0])) {
		return "an " + v.Type()
	}
	return "a " + v.Type()
}

// checkOrder: a tuple of up to 4 ints (each fitting int64) or strings.
func checkOrder(v starlark.Value) ([]any, string) {
	t, ok := v.(starlark.Tuple)
	if !ok {
		return nil, refuse("the answer is %s, not a tuple of up to 4 ints or strings", kind(v))
	}
	if len(t) > 4 {
		return nil, refuse("the answer has %d elements, over 4", len(t))
	}
	out := make([]any, len(t))
	for i, x := range t {
		switch y := x.(type) {
		case starlark.String:
			out[i] = string(y)
		case starlark.Int:
			n, ok := y.Int64()
			if !ok {
				return nil, refuse("element %d does not fit a 64-bit int", i+1)
			}
			out[i] = n
		default:
			return nil, refuse("element %d is %s, not an int or a string", i+1, kind(x))
		}
	}
	return out, ""
}

// checkRows: the candidates to use, in preference order, never a row below
// the card's tier, never empty while a candidate exists, no name twice. It
// stops at the first refusal, so it reads at most one more name than there
// are candidates, however long the answer.
func checkRows(v starlark.Value, c store.Card, set *candidateSet, rows map[string]rostered) ([]string, string) {
	var l starlark.Indexable
	switch x := v.(type) {
	case *starlark.List:
		l = x
	case starlark.Tuple:
		l = x
	default:
		return nil, refuse("the answer is %s, not a list of row names", kind(v))
	}
	if l.Len() == 0 && len(set.rows) > 0 {
		return nil, refuse("the answer is empty while %d candidate(s) exist", len(set.rows))
	}
	names, seen := make([]string, 0, min(l.Len(), len(set.rows))), make([]bool, len(set.rows))
	for i := range l.Len() {
		s, ok := l.Index(i).(starlark.String)
		if !ok {
			return nil, refuse("element %d is %s, not a row name", i+1, kind(l.Index(i)))
		}
		n := string(s)
		at, candidate := set.names[n]
		r, known := rows[n]
		switch {
		case known && rung(Rank(r.tiers)) < rung(c.Tier):
			return nil, refuse("row %s has rank %s, below the card's tier %s", cut(n, 64), cmp.Or(Rank(r.tiers), "none"), c.Tier)
		case !candidate:
			return nil, refuse("row %s is not a candidate (the candidates: %s)", cut(n, 64), cut(cmp.Or(rowNames(set.rows), "none"), maxQuestion/2))
		case seen[at]:
			return nil, refuse("row %s is named twice", n)
		}
		seen[at] = true
		names = append(names, n)
	}
	return names, ""
}

func rowNames(rs []rostered) string {
	names := make([]string, len(rs))
	for i, r := range rs {
		names[i] = r.Name
	}
	return strings.Join(names, " ")
}

// late is true, every 1,024th element of a validation loop, once the
// tick's deadline has passed: the loop stops with overTime.
func late(ctx context.Context, i int) bool { return i%1024 == 1023 && ctx.Err() != nil }

// checkReads: the count of reads, 1..5.
func checkReads(v starlark.Value) (int, string) { return intIn("the answer", v, 1, 5) }

// checkVerdict: yes, fix or retry; never yes with no ok read, fix with no
// fix read, or retry while a done read is ok or fix (retry: every done read
// faulted, so layer 3 asks one more read).
func checkVerdict(v starlark.Value, results []string) (string, string) {
	s, ok := v.(starlark.String)
	switch {
	case !ok || (s != "yes" && s != "fix" && s != "retry"):
		return "", refuse("the answer is %s, not \"yes\", \"fix\" or \"retry\"", brief(v))
	case s == "yes" && !slices.Contains(results, "ok"):
		return "", refuse("\"yes\" with no ok read")
	case s == "fix" && !slices.Contains(results, "fix"):
		return "", refuse("\"fix\" with no fix read")
	case s == "retry" && (slices.Contains(results, "ok") || slices.Contains(results, "fix")):
		return "", refuse("\"retry\" with a done ok or fix read")
	}
	return string(s), ""
}

// brief is a refused value as a refusal prints it, at most 64 characters:
// a string cut before it is quoted, an int past 64 bits by its size alone,
// anything else by its type, so a refusal never prints a huge value.
func brief(v starlark.Value) string {
	switch x := v.(type) {
	case starlark.String:
		if len(x) > 16 { // each byte quotes to at most 4 characters
			i := 10
			for i > 0 && !utf8.RuneStart(x[i]) {
				i--
			}
			return x[:i].String() + fmt.Sprintf("... (%d bytes)", len(x))
		}
		return x.String()
	case starlark.Int:
		if n, ok := x.Int64(); ok {
			return strconv.FormatInt(n, 10)
		}
		return fmt.Sprintf("an int of %d bits", x.BigInt().BitLen())
	}
	return kind(v)
}

// checkWidth: {"work": w, "ahead": a}, 0 <= w <= width, 0 <= a <= 4 x width.
func checkWidth(v starlark.Value, width int) (Width, string) {
	d, msg := dictOf(v, "work", "ahead")
	if msg != "" {
		return Width{}, msg
	}
	w, msg := intIn("work", d["work"], 0, width)
	if msg != "" {
		return Width{}, msg + " (the row's width)"
	}
	a, msg := intIn("ahead", d["ahead"], 0, 4*width)
	if msg != "" {
		return Width{}, msg + " (4 x the row's width)"
	}
	return Width{Work: w, Ahead: a}, ""
}

// limitKeys are limits' required keys; chain_limit is optional (absent in a
// version stored before it, which answers the default's 3).
var limitKeys = []string{"bounces", "faults", "same_finding", "reports_per_tick", "route_rest_window", "route_rest_after",
	"escalate_after", "frontier_after", "flap_limit", "fleet_width_cap", "idle_floor", "land_target"}

// checkLimits: every key present, each in its range; frontier_after at or
// above escalate_after, route_rest_after at most route_rest_window; the
// two fractions in (0, 1].
func checkLimits(v starlark.Value) (Limits, string) {
	d, msg := dictSome(v, limitKeys, "chain_limit")
	if msg != "" {
		return Limits{}, msg
	}
	l := Limits{ChainLimit: 3}
	if d["chain_limit"] != nil {
		if l.ChainLimit, msg = intIn("chain_limit", d["chain_limit"], 1, 100); msg != "" {
			return Limits{}, msg
		}
	}
	for _, f := range []struct {
		key    string
		lo, hi int
		dst    *int
	}{{"bounces", 1, 100, &l.Bounces}, {"faults", 1, 100, &l.Faults}, {"same_finding", 1, 10, &l.SameFinding},
		{"reports_per_tick", 1, 10000, &l.ReportsPerTick}, {"route_rest_window", 1, 100, &l.RouteRestWindow},
		{"escalate_after", 1, 100, &l.EscalateAfter}, {"flap_limit", 1, 100, &l.FlapLimit},
		{"fleet_width_cap", 1, 256, &l.FleetWidthCap}} {
		if *f.dst, msg = intIn(f.key, d[f.key], f.lo, f.hi); msg != "" {
			return Limits{}, msg
		}
	}
	if l.RouteRestAfter, msg = intIn("route_rest_after", d["route_rest_after"], 1, l.RouteRestWindow); msg != "" {
		return Limits{}, msg + " (route_rest_window)"
	}
	if l.FrontierAfter, msg = intIn("frontier_after", d["frontier_after"], l.EscalateAfter, 100); msg != "" {
		return Limits{}, msg + " (escalate_after to 100)"
	}
	if l.IdleFloor, msg = fraction("idle_floor", d["idle_floor"]); msg != "" {
		return Limits{}, msg
	}
	l.LandTarget, msg = fraction("land_target", d["land_target"])
	return l, msg
}

// fraction is a number (an int or a float) in (0, 1].
func fraction(what string, v starlark.Value) (float64, string) {
	f, ok := starlark.AsFloat(v)
	if _, isNum := v.(starlark.Float); !ok || !isNum && v.Type() != "int" {
		return 0, refuse("%s is %s, not a number", what, kind(v))
	}
	if !(f > 0 && f <= 1) { // NaN is outside too
		return 0, refuse("%s %s is outside (0, 1]", what, cut(v.String(), 64)) // a number prints short; an int is cut
	}
	return f, ""
}

// checkLanding: {"backed_up": b, "flowing": f}, 0 <= f < b <= 1000, an
// optional "ci_wait": seconds, 1..86400 (absent is the engine's 600), and
// an optional "land_on_shared_red": True or False (absent is True), and an
// optional "group_max": 1..1000 (absent is DefaultGroupMax).

func checkLanding(v starlark.Value) (Landing, string) {
	keys := []string{"backed_up", "flowing"}
	if d, ok := v.(*starlark.Dict); ok {
		for _, k := range []string{"ci_wait", "land_on_shared_red", "group_max"} {
			if _, found, _ := d.Get(starlark.String(k)); found {
				keys = append(keys, k)
			}
		}
	}
	d, msg := dictOf(v, keys...)
	if msg != "" {
		return Landing{}, msg
	}
	shared := true
	if d["land_on_shared_red"] != nil {
		b, ok := d["land_on_shared_red"].(starlark.Bool)
		if !ok {
			return Landing{}, refuse("land_on_shared_red is %s, not True or False", kind(d["land_on_shared_red"]))
		}
		shared = bool(b)
	}
	w := 0
	if d["ci_wait"] != nil {
		if w, msg = intIn("ci_wait", d["ci_wait"], 1, 86400); msg != "" {
			return Landing{}, msg
		}
	}
	b, msg := intIn("backed_up", d["backed_up"], 1, 1000)
	if msg != "" {
		return Landing{}, msg
	}
	f, msg := intIn("flowing", d["flowing"], 0, b-1)
	if msg != "" {
		return Landing{}, msg + " (below backed_up)"
	}
	g := DefaultGroupMax
	if d["group_max"] != nil {
		if g, msg = intIn("group_max", d["group_max"], 1, 1000); msg != "" {
			return Landing{}, msg
		}
	}
	return Landing{BackedUp: b, Flowing: f, CIWait: w, GroupMax: g, LandOnSharedRed: shared}, ""
}

// checkTimeouts: seconds, each 1..86400, base_regate a rising list, the
// withdraw silence at or above the gone one: no wait is ever unbounded.
// ready_nag, ready_take, judgement_unseen, merging_nag and
// merging_nag_every are optional: the default policy (default.star) names
// them, and a version stored before them lacks them, so for it alone the
// defaults (1, 180, 300, 300 and 1) are filled in here and it still
// answers.
func checkTimeouts(v starlark.Value) (Timeouts, string) {
	d, msg := dictSome(v, []string{"row_silent_gone", "row_silent_withdraw", "landing_stall", "base_regate", "judgement", "route_rest_for", "tick", "consumer"}, "ready_nag", "ready_take", "judgement_unseen", "merging_nag", "merging_nag_every")
	if msg != "" {
		return Timeouts{}, msg
	}
	t := Timeouts{ReadyNag: 1, ReadyTake: 180, JudgementUnseen: DefaultJudgementUnseen, MergingNag: DefaultMergingNag, MergingNagEvery: DefaultMergingNagEvery}
	for _, f := range []struct {
		key string
		dst *int
	}{{"ready_nag", &t.ReadyNag}, {"ready_take", &t.ReadyTake}, {"judgement_unseen", &t.JudgementUnseen}, {"merging_nag", &t.MergingNag}, {"merging_nag_every", &t.MergingNagEvery}} {
		if d[f.key] != nil {
			if *f.dst, msg = intIn(f.key, d[f.key], 1, maxSeconds); msg != "" {
				return Timeouts{}, msg
			}
		}
	}
	for _, f := range []struct {
		key string
		dst *int
	}{{"row_silent_gone", &t.RowSilentGone}, {"landing_stall", &t.LandingStall}, {"judgement", &t.Judgement}, {"route_rest_for", &t.RouteRestFor}, {"tick", &t.Tick}} {
		if *f.dst, msg = intIn(f.key, d[f.key], 1, maxSeconds); msg != "" {
			return Timeouts{}, msg
		}
	}
	if t.RowSilentWithdraw, msg = intIn("row_silent_withdraw", d["row_silent_withdraw"], t.RowSilentGone, maxSeconds); msg != "" {
		return Timeouts{}, msg + " (at or above row_silent_gone)"
	}
	if t.BaseRegate, msg = rising(d["base_regate"]); msg != "" {
		return Timeouts{}, msg
	}
	t.Consumer, msg = perTier(d["consumer"])
	return t, msg
}

// perTier is a dict naming every tier of store.Tiers, each 1..maxSeconds.
func perTier(v starlark.Value) (map[string]int, string) {
	d, msg := dictOf(v, store.Tiers...)
	if msg != "" {
		return nil, "consumer: " + msg
	}
	out := make(map[string]int, len(store.Tiers))
	for _, tier := range store.Tiers {
		if out[tier], msg = intIn("consumer "+tier, d[tier], 1, maxSeconds); msg != "" {
			return nil, msg
		}
	}
	return out, ""
}

func rising(v starlark.Value) ([]int, string) {
	l, ok := v.(*starlark.List)
	if !ok || l.Len() == 0 {
		return nil, refuse("base_regate is %s, not a rising list of seconds", cmp.Or(map[bool]string{true: "an empty list"}[ok], kind(v)))
	}
	out := make([]int, l.Len())
	for i := range out {
		lo := 1
		if i > 0 {
			lo = out[i-1] + 1
		}
		var msg string
		if out[i], msg = intIn(fmt.Sprintf("base_regate element %d", i+1), l.Index(i), lo, maxSeconds); msg != "" {
			return nil, msg + " (a rising list)"
		}
	}
	return out, ""
}

// checkStitch: True or False.
func checkStitch(v starlark.Value) (bool, string) {
	b, ok := v.(starlark.Bool)
	if !ok {
		return false, refuse("the answer is %s, not True or False", kind(v))
	}
	return bool(b), ""
}

// checkPrices: model name to {"in": n, "out": n} with "cache_read" and
// "cache_write" optional (each defaults to in), ints at or above 0. The
// name is the model a usage record reports (provider/model) or the model
// alone, as the catalog names it.
func checkPrices(ctx context.Context, v starlark.Value) (map[string]Price, string) {
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, refuse("the answer is %s, not a dict", kind(v))
	}
	out := map[string]Price{}
	for i, kv := range d.Items() {
		model, ok := kv[0].(starlark.String)
		switch {
		case late(ctx, i):
			return nil, overTime()
		case !ok:
			return nil, refuse("a key is %s, not a model name", kind(kv[0]))
		}
		name := cut(string(model), 64)
		p, msg := dictSome(kv[1], []string{"in", "out"}, "cache_read", "cache_write")
		if msg != "" {
			return nil, name + ": " + msg
		}
		var price Price
		for _, f := range []struct {
			key string
			to  *int64
		}{{"in", &price.In}, {"out", &price.Out}, {"cache_read", &price.CacheRead}, {"cache_write", &price.CacheWrite}} {
			if p[f.key] == nil {
				*f.to = price.In
				continue
			}
			if *f.to, msg = intIn(name+" "+f.key, p[f.key], 0, int64(math.MaxInt64)); msg != "" {
				return nil, msg
			}
		}
		out[string(model)] = price
	}
	return out, ""
}

// dictOf is v as a dict of exactly keys, by name.
func dictOf(v starlark.Value, keys ...string) (map[string]starlark.Value, string) {
	return dictWith(v, keys)
}

// dictWith is dictOf with optional keys: a key of optional may be absent.
func dictWith(v starlark.Value, keys []string, optional ...string) (map[string]starlark.Value, string) {
	d, ok := v.(*starlark.Dict)
	all := slices.Concat(keys, optional)
	if !ok {
		return nil, refuse("the answer is %s, not a dict of %s", kind(v), strings.Join(all, " "))
	}
	out := map[string]starlark.Value{}
	for _, kv := range d.Items() {
		k, ok := kv[0].(starlark.String)
		if !ok || !slices.Contains(all, string(k)) {
			return nil, refuse("key %s is not one of %s", brief(kv[0]), strings.Join(all, " "))
		}
		out[string(k)] = kv[1]
	}
	for _, k := range keys {
		if out[k] == nil {
			return nil, refuse("key %s is missing", k)
		}
	}
	return out, ""
}

// dictSome is v as a dict of every required key and any of optional, by
// name; an optional key absent is absent from the map.
func dictSome(v starlark.Value, required []string, optional ...string) (map[string]starlark.Value, string) {
	all := append(slices.Clone(required), optional...)
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, refuse("the answer is %s, not a dict of %s", kind(v), strings.Join(all, " "))
	}
	out := map[string]starlark.Value{}
	for _, kv := range d.Items() {
		k, ok := kv[0].(starlark.String)
		if !ok || !slices.Contains(all, string(k)) {
			return nil, refuse("key %s is not one of %s", brief(kv[0]), strings.Join(all, " "))
		}
		out[string(k)] = kv[1]
	}
	for _, k := range required {
		if out[k] == nil {
			return nil, refuse("key %s is missing", k)
		}
	}
	return out, ""
}

// intIn is v as an int in lo..hi.
func intIn[T int | int64](what string, v starlark.Value, lo, hi T) (T, string) {
	i, ok := v.(starlark.Int)
	if !ok {
		return 0, refuse("%s is %s, not an int", what, kind(v))
	}
	n, ok := i.Int64()
	if !ok || n < int64(lo) || n > int64(hi) {
		return 0, refuse("%s %s is outside %d..%d", what, brief(i), lo, hi)
	}
	return T(n), ""
}
