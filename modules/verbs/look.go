package verbs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"github.com/mas-bandwidth/nova-sprint/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// runShow is `show`: the record a refusal named, as JSON (a card's brief
// once: its prose is the brief's task part). A card, a stream,
// a row (with its worker bench's service, check_workers.go), `run` (who
// holds the chooser lock), nothing (an index of the names show takes, a
// few kilobytes: the whole snapshot of a live epoch is a megabyte, more
// than an AI's tool result holds), --all (the whole snapshot),
// or --stitch <stream> (every producer with its head, author, reads and
// costs, and the range to diff).
func runShow(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	if snap.Epoch == 0 {
		var err error
		if snap, err = e.snapshot(ctx); err != nil {
			return "", err
		}
	}
	if err := epochNow(in.epoch(), snap); err != nil {
		return "", err
	}
	name := in.arg(0)
	var v any
	switch {
	case in.has("stitch"):
		s, ok := snap.Streams[name]
		if !ok {
			return "", misuse("show", "--stitch names a stream: nova-sprint show <stream> --stitch")
		}
		v = stitchOf(snap, s)
	case name == "" && !in.has("all"):
		v = indexOf(snap)
	case name == "":
		whole := wholeView{Snapshot: snap, Cards: map[string]shownCard{}}
		for id, c := range snap.Cards {
			whole.Cards[id] = briefOnce(c)
		}
		v = whole
	case name == "run":
		if e.Doctor == nil {
			return "", broken("the store is not configured", "nova-sprint check")
		}
		st, err := e.Doctor.Run(ctx)
		if err != nil {
			return "", err
		}
		v = st
	default:
		var ok bool
		if v, ok = record(snap, name); !ok {
			return "", refuse("no card, stream or row "+name, "nova-sprint show")
		}
		if row, isRow := v.(store.Row); isRow {
			v = e.showRow(ctx, row, snap)
		}
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return e.withUnseen(ctx, in, done("nova-sprint next --as "+orWord(in.actor, "<you>"), string(b))), nil
}

// indexView is show with no name: every name show takes, and how many cards
// are in each state, so the next look names one record.
type indexView struct {
	Epoch      int            `json:"epoch"`
	Seq        int64          `json:"seq"`
	Stopped    bool           `json:"stopped"`
	Streams    []indexStream  `json:"streams"`
	Rows       []indexRow     `json:"rows"`
	Producers  map[string]int `json:"producers"`  // producers and sentinels by state
	Judgements map[string]int `json:"judgements"` // open judgements by kind
	Next       string         `json:"next"`
}

type indexStream struct {
	Name string `json:"name"`
	Held bool   `json:"held"`
	Open int    `json:"open"` // producers not landed or failed
}

type indexRow struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Role  string `json:"role"`
	Held  bool   `json:"held"`
}

func indexOf(snap store.Snapshot) indexView {
	v := indexView{Epoch: snap.Epoch, Seq: snap.Seq, Stopped: snap.Stopped, Streams: []indexStream{}, Rows: []indexRow{},
		Producers: map[string]int{}, Judgements: map[string]int{},
		Next: "nova-sprint show <stream>|<row>|<card>|<judgement>; queue --stream <s> lists a stream's cards; show --all prints everything"}
	open := map[string]int{}
	for _, c := range snap.Cards {
		if c.Of != "" {
			continue
		}
		v.Producers[c.State]++
		if c.State != card.LandedState && c.State != card.Fail {
			open[c.Stream]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(snap.Streams)) {
		v.Streams = append(v.Streams, indexStream{Name: name, Held: snap.Streams[name].Held, Open: open[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(snap.Rows)) {
		r := snap.Rows[name]
		v.Rows = append(v.Rows, indexRow{Name: name, State: r.State, Role: r.Role, Held: r.Held})
	}
	for _, j := range snap.Judgements {
		if j.State == "open" {
			v.Judgements[j.Kind]++
		}
	}
	return v
}

// shownCard is a card as show prints it: the brief once. Prose is the
// brief's task part (store.Card), so it is left out when the brief holds it.
type shownCard struct {
	store.Card
	Prose string `json:"prose,omitempty"`
}

// wholeView is the snapshot with each card shown once.
type wholeView struct {
	store.Snapshot
	Cards map[string]shownCard
}

func briefOnce(c store.Card) shownCard {
	if strings.Contains(c.Brief, c.Prose) {
		return shownCard{Card: c}
	}
	return shownCard{Card: c, Prose: c.Prose}
}

func record(snap store.Snapshot, name string) (any, bool) {
	if c, ok := snap.Cards[name]; ok {
		return briefOnce(c), true
	}
	if s, ok := snap.Streams[name]; ok {
		return s, true
	}
	if r, ok := snap.Rows[name]; ok {
		return r, true
	}
	if j, ok := snap.Judgements[name]; ok {
		return j, true
	}
	return nil, false
}

type stitchView struct {
	Stream    string        `json:"stream"`
	DiffRange string        `json:"diff_range"`
	Cards     []stitchEntry `json:"cards"`
}

type stitchEntry struct {
	ID       string       `json:"id"`
	State    string       `json:"state"`
	Head     string       `json:"head"`
	Author   string       `json:"author"`
	Finding  string       `json:"finding"`
	Reads    []store.Card `json:"reads"`
	Work     []store.Card `json:"work"`
	CostUSD  string       `json:"cost_usd"`
	Unpriced bool         `json:"unpriced"`
}

// stitchOf is a stream's producers, each with its consumers, for the
// coordinator's stitch read.
func stitchOf(snap store.Snapshot, s store.Stream) stitchView {
	out := stitchView{Stream: s.Name, DiffRange: "origin/" + s.Base + "..origin/" + git.GroupBranch(s.Name), Cards: []stitchEntry{}}
	for _, p := range producers(snap, s.Name) {
		e := stitchEntry{ID: p.ID, State: p.State, Head: p.Head, Author: p.Author, Finding: p.Finding, Reads: []store.Card{}, Work: []store.Card{}}
		var cost int64
		for _, c := range consumers(snap, p.ID) {
			cost += c.Cost
			e.Unpriced = e.Unpriced || (c.Result != "" && !c.Priced)
			if c.Kind == "read" {
				e.Reads = append(e.Reads, c)
			} else {
				e.Work = append(e.Work, c)
			}
		}
		e.CostUSD = fmt.Sprintf("%d.%06d", cost/1_000_000, cost%1_000_000)
		out.Cards = append(out.Cards, e)
	}
	return out
}

// producers are a stream's producers and sentinels ("" for every
// stream's) in deal order: stream position, priority, id.
func producers(snap store.Snapshot, stream string) []store.Card {
	var out []store.Card
	for _, c := range snap.Cards {
		if c.Of == "" && (stream == "" || c.Stream == stream) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b store.Card) int {
		return cmp.Or(cmp.Compare(snap.Streams[a.Stream].Pos, snap.Streams[b.Stream].Pos),
			-cmp.Compare(slices.Index(card.Levels, a.Priority), slices.Index(card.Levels, b.Priority)), strings.Compare(a.ID, b.ID))
	})
	return out
}

func consumers(snap store.Snapshot, producer string) []store.Card {
	var out []store.Card
	for _, c := range snap.Cards {
		if c.Of == producer {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b store.Card) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// runQueue is `queue`: every producer not landed or failed, one line each,
// in deal order; --state narrows it to one state, --json prints the same
// producers as one JSON object (as next --json and take --json do).
func runQueue(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	if snap.Epoch == 0 {
		var err error
		if snap, err = e.snapshot(ctx); err != nil {
			return "", err
		}
	}
	if err := epochNow(in.epoch(), snap); err != nil {
		return "", err
	}
	stream, state := in.str("stream"), in.str("state")
	if _, ok := snap.Streams[stream]; stream != "" && !ok {
		return "", refuse("no stream "+stream, "nova-sprint show")
	}
	entries := []queueEntry{}
	for _, p := range producers(snap, stream) {
		if p.State == card.LandedState || p.State == card.Fail || state != "" && p.State != state {
			continue
		}
		entries = append(entries, queueEntry{ID: p.ID, Stream: p.Stream, State: p.State, Priority: orWord(p.Priority, "normal"),
			Tier: p.Tier, Needs: append([]string{}, p.Needs...), Holders: holderList(snap, p.ID)})
	}
	if in.has("json") {
		b, err := json.Marshal(queueView{Epoch: snap.Epoch, Seq: snap.Seq, Producers: entries})
		return string(b) + "\n", err
	}
	var lines []string
	for _, q := range entries {
		lines = append(lines, fmt.Sprintf("%s stream=%s state=%s priority=%s tier=%s needs=%s holders=%s",
			q.ID, q.Stream, q.State, q.Priority, q.Tier, orWord(strings.Join(q.Needs, ","), "-"), orWord(strings.Join(q.Holders, ","), "-")))
	}
	if len(lines) == 0 {
		lines = []string{"the queue is empty"}
	}
	return e.withUnseen(ctx, in, done("nova-sprint show <card>", lines...)), nil
}

// queueView is queue --json: one object, as next --json is.
type queueView struct {
	Epoch     int          `json:"epoch"`
	Seq       int64        `json:"seq"`
	Producers []queueEntry `json:"producers"`
}

// queueEntry is one producer as queue --json prints it.
type queueEntry struct {
	ID       string   `json:"id"`
	Stream   string   `json:"stream"`
	State    string   `json:"state"`
	Priority string   `json:"priority"`
	Tier     string   `json:"tier"`
	Needs    []string `json:"needs"`
	Holders  []string `json:"holders"`
}

func holders(snap store.Snapshot, producer string) string {
	return strings.Join(holderList(snap, producer), ",")
}

func holderList(snap store.Snapshot, producer string) []string {
	out := []string{}
	for _, c := range consumers(snap, producer) {
		if live(c) {
			out = append(out, c.Holder)
		}
	}
	return out
}
