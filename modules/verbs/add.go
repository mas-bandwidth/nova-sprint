package verbs

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
	"github.com/mas-bandwidth/nova-sprint/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// runAdd is `add`: producers from brief files (each card's id its file's
// name without .md), or one sentinel over --needs, into a stream, in one op
// fenced on the cards it puts.
func runAdd(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	adds, err := readAdds(in, snap)
	if err != nil {
		return "", err
	}
	for _, a := range adds {
		if a.Kind == "producer" && snap.Streams[a.Stream].Isolation == store.StreamTrial && card.PinnedBase(a.Brief) == "" {
			return "", refuse("stream "+a.Stream+" is a trial stream: card "+a.ID+" names no exact base commit, and every attempt of a trial starts from its own pinned base", "add `BASE: <40-hex commit>` to its brief (the commit to take exactly), then add it again")
		}
	}
	plan, err := planAdds(snap, adds)
	if err != nil {
		return "", err
	}
	chain, err := e.chainAfterAdd(ctx, snap, adds)
	if err != nil {
		return "", err
	}
	redLine, err := e.addBaseRed(ctx, snap, adds)
	if err != nil {
		return "", err
	}
	if err := e.admitAdds(ctx, snap, adds); err != nil {
		return "", err
	}
	lines := make([]string, len(adds))
	for i, a := range adds {
		lines[i] = fmt.Sprintf("ADD %s kind=%s stream=%s tier=%s priority=%s needs=%s", a.ID, a.Kind, a.Stream, a.Tier, orWord(a.Priority, "normal"), orWord(strings.Join(a.Needs, ","), "-"))
	}
	lines = append(lines, chain)
	if redLine != "" {
		lines = append(lines, redLine)
	}
	if in.has("dry-run") {
		return done("nova-sprint add (the same, without --dry-run)", append(lines, "(dry run)")...), nil
	}
	// The admission reads the stream's repository for seconds while a running
	// sprint's ticks move the store: the op is planned on a snapshot read
	// after it and fenced on the cards it puts, as a person's moves are fenced
	// on their records, never on the store's seq, which a busy sprint moves
	// every second
	// (2026-11-10: every add refused "the store is at seq N"). Each new id is
	// fenced absent; the store refuses a need or after that is not a card of
	// the epoch, and an op of another epoch; a kind never changes, and no card
	// can need an id not yet put, so no write between can make a cycle.
	if snap, err = e.snapshot(ctx); err != nil {
		return "", err
	}
	if plan, err = planAdds(snap, adds); err != nil {
		return "", err
	}
	op := e.newOp("add", in.actor, snap, adds)
	op.Expect, op.Writes = plan.Expect, plan.Writes
	r, err := e.commit(ctx, op, "nova-sprint queue --stream "+in.str("stream"))
	if err != nil {
		return "", err
	}
	return done(waitNext, append(lines, fmt.Sprintf("ADDED %d cards applied at seq %d", len(adds), r.Seq))...), nil
}

// readAdds is the cards the flags name.
func readAdds(in *input, snap store.Snapshot) ([]card.Add, error) {
	stream, sentinel, files := in.str("stream"), in.str("sentinel"), in.list("brief-file")
	needs, f := names("add", "needs", in.str("needs"))
	if f != nil {
		return nil, f
	}
	switch {
	case stream == "":
		return nil, misuse("add", "add names its stream: --stream <s>")
	case (sentinel == "") == (len(files) == 0):
		return nil, misuse("add", "add takes --brief-file <f>... or --sentinel <id> --needs <cards>, one of them")
	case sentinel == "" && len(needs) > 0:
		return nil, misuse("add", "--needs is a sentinel's; a brief names its own: NEEDS: <a,b>")
	case sentinel != "" && len(needs) == 0:
		return nil, refuse("a sentinel needs the cards it waits for", "nova-sprint add --stream "+stream+" --sentinel "+sentinel+" --needs <a,b>")
	}
	if _, ok := snap.Streams[stream]; !ok {
		return nil, refuse("no stream "+stream, "nova-sprint stream add "+stream+" --repo <org/repo>")
	}
	if sentinel != "" {
		if why := cardIDProblem(stream, sentinel); why != "" {
			return nil, refuse(why, "name the sentinel with "+cardIDSet)
		}
		return []card.Add{{ID: sentinel, Kind: "sentinel", Stream: stream, Tier: "flash", Needs: needs}}, nil
	}
	adds := make([]card.Add, 0, len(files))
	for _, f := range files {
		a, err := readBrief(f)
		if err != nil {
			return nil, err
		}
		if why := cardIDProblem(stream, a.ID); why != "" {
			return nil, refuse(why, "rename the brief file "+f+" so its name without .md is "+cardIDSet)
		}
		a.Stream = stream
		adds = append(adds, a)
	}
	return adds, nil
}

// cardIDSet is what a card id may be: a row name's characters without '.'.
const cardIDSet = "1 to 104 of a-z A-Z 0-9 _ -, not starting with -"

// cardIDProblem is why id cannot be a card id of stream, or "": a row name
// (validName) with no '.', not starting with '-' (a flag in a command), and
// its branch sprint/<stream>/<id> a git ref name. The id is one word in the
// commands a row is told to run, and its branch is created by the worker.
func cardIDProblem(stream, id string) string {
	if !validName(id) || strings.Contains(id, ".") || strings.HasPrefix(id, "-") {
		return strconv.Quote(clip(id)) + " is not a card id (" + cardIDSet + ")"
	}
	return refNameProblem("sprint/" + stream + "/" + id)
}

func orWord(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// readBrief is one brief file as a producer.
func readBrief(path string) (card.Add, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return card.Add{}, RefusalOr(err, broken("cannot read brief "+path+" ("+errText(err)+")", "pass a readable --brief-file"))
	}
	id := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if id == "group" {
		return card.Add{}, refuse("card id group is the stream's group branch", "rename the brief file")
	}
	return parseBrief(id, string(data))
}

// planAdds is the one plan putting every card, each after the cards of
// this add it needs or comes after.
func planAdds(s store.Snapshot, adds []card.Add) (card.Plan, error) {
	known := map[string]card.Card{}
	for id, c := range s.Cards {
		known[id] = card.FromStore(c)
	}
	pending := map[string]card.Add{}
	for _, a := range adds {
		if _, ok := known[a.ID]; ok {
			return card.Plan{}, refuse("card "+a.ID+" exists", "nova-sprint show "+a.ID)
		}
		if _, ok := pending[a.ID]; ok {
			return card.Plan{}, misuse("add", "card "+a.ID+" is named twice")
		}
		pending[a.ID] = a
	}
	order, err := addOrder(pending)
	if err != nil {
		return card.Plan{}, err
	}
	plans := make([]card.Plan, 0, len(order))
	for _, id := range order {
		a := pending[id]
		// A clone: the plan's replay reads the cards it was given, and known
		// gains this card below; given known, the replay of the first add into
		// an empty sprint refused the card as existing.
		p, why := card.MoveAdd(a, maps.Clone(known))
		if why != nil {
			return card.Plan{}, refuse(why.Reason, "fix the brief or the flags and add again")
		}
		plans = append(plans, p)
		known[id] = card.Card{ID: a.ID, Kind: a.Kind, Stream: a.Stream, Needs: a.Needs, After: a.After}
	}
	plan, why := card.Merge(plans...)
	if why != nil {
		return card.Plan{}, refuse(why.Reason, "add the cards in smaller groups")
	}
	return plan, nil
}

// addOrder is the pending cards, each after those of them it needs or comes
// after, or the cycle.
func addOrder(pending map[string]card.Add) ([]string, error) {
	state := map[string]int{}
	var order, stack []string
	var visit func(string) error
	visit = func(id string) error {
		switch state[id] {
		case 2:
			return nil
		case 1:
			return refuse("the cards need each other: "+strings.Join(append(stack, id), " -> "), "break the cycle in NEEDS or AFTER")
		}
		state[id] = 1
		stack = append(stack, id)
		for _, dep := range slices.Concat(pending[id].Needs, pending[id].After) {
			if _, ok := pending[dep]; ok {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		stack, state[id] = stack[:len(stack)-1], 2
		order = append(order, id)
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(pending)) {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// addBaseRed is add's BASE RED line for producers onto a github stream whose
// base tip is red (baseRedLine; the cards are admitted), or its warning when
// the checks cannot be read; a sentinel alone is never dealt and needs none.
func (e *Engine) addBaseRed(ctx context.Context, snap store.Snapshot, adds []card.Add) (string, error) {
	s := snap.Streams[adds[0].Stream]
	if s.Forge != "github" || !slices.ContainsFunc(adds, func(a card.Add) bool { return a.Kind == "producer" }) {
		return "", nil
	}
	tip, err := e.baseTip(ctx, s, "add the card again")
	if err != nil {
		return "", err
	}
	return e.baseRedLine(ctx, s, tip), nil
}

// admitAdds is add's admission of its producers (admitCards): the first
// refused card, by id, is the refusal. A sentinel has no brief and is
// never dealt; its stream was checked by readAdds.
func (e *Engine) admitAdds(ctx context.Context, snap store.Snapshot, adds []card.Add) error {
	var facts []cardFacts
	for _, a := range adds {
		if a.Kind == "producer" {
			facts = append(facts, factsOfAdd(a))
		}
	}
	if len(facts) == 0 {
		return nil
	}
	refused, err := e.admitCards(ctx, snap, facts)
	if err != nil {
		return err
	}
	if ids := slices.Sorted(maps.Keys(refused)); len(ids) > 0 {
		return refused[ids[0]]
	}
	return nil
}

// chainAfterAdd is the longest NEEDS chain through the added cards once they
// are in (steps.ChainThrough), or add's refusal when it is longer than the
// policy's chain_limit (Glenn, 2026-11-08: "avoid going super-serial"),
// naming the chain, what it takes at the stream's land rate and how to
// flatten it, so the coordinator flattens it before the deal.
func (e *Engine) chainAfterAdd(ctx context.Context, snap store.Snapshot, adds []card.Add) (string, error) {
	lim, _, err := e.rules(ctx, snap)
	if err != nil {
		return "", err
	}
	cards := maps.Clone(snap.Cards)
	ids := make([]string, len(adds))
	for i, a := range adds {
		cards[a.ID], ids[i] = store.Card{ID: a.ID, Kind: a.Kind, Stream: a.Stream, State: "waiting", Needs: a.Needs}, a.ID
	}
	stream := adds[0].Stream
	chain := steps.ChainThrough(cards, ids)
	if len(chain) <= lim.ChainLimit {
		return fmt.Sprintf("CHAIN stream %s: the longest NEEDS chain through these cards is %d cards (chain_limit %d): %s", stream, len(chain), lim.ChainLimit, steps.ChainText(chain)), nil
	}
	times, terr := e.landTimes(ctx, snap)
	return "", refuse(fmt.Sprintf("stream %s: this add makes a NEEDS chain of %d cards, over the policy's chain_limit of %d: %s; %s", stream, len(chain), lim.ChainLimit, steps.ChainText(chain), chainTime(times[stream], len(chain), terr)), flattenFix)
}
