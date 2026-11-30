package verbs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// TrialInvalidPrefix names a trial stream's invalidations in the store: a
// data version trial-invalid:<stream> each, logged with the coordinator who
// wrote it and when (CARD-CONTRACT "Trial isolation": the operator's
// invalidation is the only exclusion from scoring, and it never deals
// anything again).
const TrialInvalidPrefix = "trial-invalid:"

// trialInvalidation is one invalidation: the attempts of Stream scored in
// [Since, Until] are excluded from scoring, for Reason. Version, Actor and
// At are the store's record of it (who, when).
type trialInvalidation struct {
	Stream string    `json:"stream"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
	// the store's: not in the body
	Version int       `json:"-"`
	Actor   string    `json:"-"`
	At      time.Time `json:"-"`
}

// covers: at lies in the invalidation's window.
func (v trialInvalidation) covers(at time.Time) bool {
	return !at.Before(v.Since) && !at.After(v.Until)
}

// trialInvalidations is stream's invalidations, oldest first.
func (e *Engine) trialInvalidations(ctx context.Context, stream string) ([]trialInvalidation, error) {
	vs, err := e.Store.PoliciesNamed(ctx, "data", TrialInvalidPrefix+stream, 10000)
	if err != nil {
		return nil, err
	}
	var out []trialInvalidation
	for _, pv := range vs {
		var v trialInvalidation
		if json.Unmarshal([]byte(pv.Body), &v) != nil || v.Stream != stream {
			continue
		}
		v.Version, v.Actor, v.At = pv.Version, pv.Actor, pv.At
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b trialInvalidation) int { return cmp.Compare(a.Version, b.Version) })
	return out, nil
}

// parseWhen is a flag's time: RFC 3339, or a date (UTC midnight).
func parseWhen(verb, flag, s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, misuse(verb, "--"+flag+" takes an RFC 3339 time (2026-11-30T14:00:00Z) or a date (2026-11-30), not "+s)
}

// runTrialInvalidate is `trial invalidate`: the coordinator excludes the
// attempts of a trial stream scored in a window from scoring, with the
// reason, recorded with who and when. It never deals an attempt again and
// changes no card; nothing a worker or an attempt sends reaches it (the
// coordinator's verb alone).
func runTrialInvalidate(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	stream, reason := in.str("stream"), strings.TrimSpace(in.str("reason"))
	if stream == "" || reason == "" || !in.has("since") {
		return "", misuse(in.verb, "trial invalidate takes --stream <s> --since <time> [--until <time>] --reason <why>")
	}
	s, ok := snap.Streams[stream]
	if !ok {
		return "", refuse("no stream "+stream, "nova-sprint show")
	}
	if s.Isolation != store.StreamTrial {
		return "", refuse("stream "+stream+" is no trial stream; only a trial's results are scored", "nova-sprint stream set "+stream+" --isolation trial")
	}
	since, err := parseWhen(in.verb, "since", in.str("since"))
	if err != nil {
		return "", err
	}
	until := e.Now().UTC()
	if in.has("until") {
		if until, err = parseWhen(in.verb, "until", in.str("until")); err != nil {
			return "", err
		}
	}
	if !since.Before(until) {
		return "", refuse(fmt.Sprintf("the window %s to %s is empty", since.Format(time.RFC3339), until.Format(time.RFC3339)), "give --since before --until")
	}
	body, err := json.Marshal(trialInvalidation{Stream: stream, Since: since, Until: until, Reason: reason})
	if err != nil {
		return "", err
	}
	window := since.Format(time.RFC3339) + " to " + until.Format(time.RFC3339)
	if in.has("dry-run") {
		return done("nova-sprint trial invalidate --stream "+stream+" ... (without --dry-run)", "TRIAL INVALIDATE "+stream+" "+window+" (dry run)"), nil
	}
	plan := func(cur store.Snapshot) (store.Op, error) {
		op := e.newOp("trial-invalidate", in.actor, cur, stream, string(body))
		op.Expect = []store.Expect{store.UnchangedSince{Seq: cur.Seq, Policies: true, Hooks: true}} // the caller still the coordinator it was read as
		op.Writes, op.Note = []store.Write{store.PutPolicy{Kind: "data", Name: TrialInvalidPrefix + stream, Body: string(body)}}, "trial invalidate "+stream+" "+window+": "+reason
		return op, nil
	}
	r, _, err := e.fenced(ctx, snap, "nova-sprint trial invalidate --stream "+stream+" again", hookChange(in.actor), plan)
	if err != nil {
		return "", err
	}
	return done("nova-sprint trial show --stream "+stream, fmt.Sprintf("TRIAL INVALIDATED %s %s applied at seq %d by %s: the attempts scored in it are excluded from scoring; nothing is dealt again", stream, window, r.Seq, in.actor)), nil
}

// trialAttempt is one scored attempt of a trial stream: its work consumer,
// its result and when the store first recorded it, and the invalidation
// that excludes it (0: none).
type trialAttempt struct {
	Consumer string    `json:"consumer"`
	Result   string    `json:"result"`
	At       time.Time `json:"at"`
	Reason   string    `json:"reason,omitempty"`
	Excluded int       `json:"excluded_by,omitempty"`
}

// trialAttempts is stream's scored attempts in snap's epoch, oldest first:
// each work consumer whose result an accepted event first set, at that
// event's time.
func (e *Engine) trialAttempts(ctx context.Context, snap store.Snapshot, stream string) ([]trialAttempt, error) {
	var out []trialAttempt
	for cursor := int64(0); cursor < snap.Seq; {
		batch, err := e.Store.Events(ctx, cursor, store.MaxEvents)
		if err != nil {
			return nil, fmt.Errorf("reading the scored history after seq %d: %w", cursor, err)
		}
		if len(batch) == 0 {
			break
		}
		for _, ev := range batch {
			cursor = ev.Seq
			if ev.Seq > snap.Seq || !ev.Accepted || ev.After == nil || ev.Epoch != snap.Epoch {
				continue
			}
			for id, c := range ev.After.Cards {
				if c.Kind != "work" || (c.Result != "ok" && c.Result != "fail") || c.Stream != stream { // a fault is before the start: never scored
					continue
				}
				if ev.Before != nil {
					if b, ok := ev.Before.Cards[id]; ok && b.Result != "" {
						continue
					}
				}
				out = append(out, trialAttempt{Consumer: id, Result: c.Result, At: ev.At, Reason: firstLine(c.Reason)})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b trialAttempt) int { return a.At.Compare(b.At) })
	return out, nil
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// runTrialShow is `trial show`: a trial stream's invalidations (who, when,
// why, the window) and its scored attempts, each ok or fail and whether an
// invalidation excludes it from scoring.
func runTrialShow(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	stream := in.str("stream")
	if stream == "" {
		return "", misuse(in.verb, "trial show takes --stream <s>")
	}
	if s, ok := snap.Streams[stream]; !ok || s.Isolation != store.StreamTrial {
		return "", refuse("no trial stream "+stream, "nova-sprint show")
	}
	invs, err := e.trialInvalidations(ctx, stream)
	if err != nil {
		return "", err
	}
	atts, err := e.trialAttempts(ctx, snap, stream)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, v := range invs {
		lines = append(lines, fmt.Sprintf("INVALIDATION v%d %s to %s by %s at %s: %s", v.Version, v.Since.Format(time.RFC3339), v.Until.Format(time.RFC3339), v.Actor, v.At.UTC().Format(time.RFC3339), v.Reason))
	}
	ok, fail, excluded := 0, 0, 0
	for i, a := range atts {
		for _, v := range invs {
			if v.covers(a.At) {
				atts[i].Excluded = v.Version
				break
			}
		}
		line := fmt.Sprintf("ATTEMPT %s %s at %s", a.Consumer, a.Result, a.At.UTC().Format(time.RFC3339))
		switch {
		case atts[i].Excluded != 0:
			excluded++
			line += fmt.Sprintf(" EXCLUDED (invalidation v%d)", atts[i].Excluded)
		case a.Result == "ok":
			ok++
		default:
			fail++
		}
		if a.Reason != "" {
			line += ": " + a.Reason
		}
		lines = append(lines, line)
	}
	lines = append(lines, fmt.Sprintf("TRIAL %s: %d scored (%d ok, %d fail), %d excluded by %d invalidations", stream, ok+fail, ok, fail, excluded, len(invs)))
	return done(waitNext, lines...), nil
}
