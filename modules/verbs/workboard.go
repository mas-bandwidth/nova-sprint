package verbs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// The work board (tla/WorkBoard.tla): a shared list of ad-hoc work between
// friends, outside the sprint (Glenn, 2026-11-30: "a simple shared board
// that friends can pull from ... when we are working outside of sprint").
// An item is a title and a note; it has no stream, repository, tier, gate,
// review or deal, and survives a clear. Any friend on the bus adds, claims,
// finishes, blocks, unblocks and drops; no sprint hook is needed.
//
// Each item is a data version work:<id> in the store, its newest version
// its state (the same versioned records as a friend's settings), so the
// board needs no table of its own and every change is in the history. Every
// verb reads the store, then the board, and commits one op fenced on no
// policy or data version written since that read (UnchangedSince Policies),
// planned again on a refusal (fenced): two friends never both claim one
// item (WorkBoard.tla OneLiveClaim).
//
// A claim holds a lease; a lease run out makes the item claimable again at
// the next read, with no tick (a friend that went away gives its item back
// by itself). done and block claim the friend's next item in the same op
// and print it: "whenever a friend hits a wall, they just stop" (Glenn,
// 2026-11-30), so the wall is a block with its need, and the next item is
// in hand (OffersNext).

// workPrefix names the board's data versions: work:<id>.
const workPrefix = "work:"

// workLease is how long a claim holds before the item is claimable again;
// work renew starts it again.
const workLease = 2 * time.Hour

// The states of an item.
const (
	workOpen    = "open"
	workClaimed = "claimed"
	workBlocked = "blocked"
	workDone    = "done"
	workDropped = "dropped"
)

// workRule is the board's one rule, as help and every claim say it.
const workRule = "Never stop at a wall. Block the item with what you need, and take the next one."

// workItem is one item's state: the body of its newest data version.
type workItem struct {
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Note   string    `json:"note,omitempty"`
	By     string    `json:"by"`            // who added it
	For    string    `json:"for,omitempty"` // the one friend it is for; "" anyone
	Added  time.Time `json:"added"`
	State  string    `json:"state"`
	Holder string    `json:"holder,omitempty"` // claimed: who holds it
	Lease  time.Time `json:"lease,omitzero"`   // claimed: when the claim runs out
	On     string    `json:"on,omitempty"`     // blocked: what is needed, from whom
	Since  time.Time `json:"since,omitzero"`   // blocked, done or dropped: when
	Who    string    `json:"who,omitempty"`    // blocked, done or dropped: by whom
	Result string    `json:"result,omitempty"` // done: the one-line result; dropped: the reason
	num    int
}

// claimable is i open, or claimed with its lease run out, for actor or anyone.
func (i workItem) claimable(actor string, now time.Time) bool {
	free := i.State == workOpen || (i.State == workClaimed && !now.Before(i.Lease))
	return free && (i.For == "" || i.For == actor)
}

// heldBy is i claimed by actor with its lease running.
func (i workItem) heldBy(actor string, now time.Time) bool {
	return i.State == workClaimed && i.Holder == actor && now.Before(i.Lease)
}

func (i workItem) final() bool { return i.State == workDone || i.State == workDropped }

// workID is "w7" or "7" as the board's id, w7.
func workID(s string) (string, int, *Fail) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "w"))
	if err != nil || n < 1 {
		return "", 0, refuse("no work item "+clip(s)+" (an id is w7, as work add and work list print it: "+badNumber(s, err)+")", "nova-sprint work list")
	}
	return "w" + strconv.Itoa(n), n, nil
}

// readBoard is every item, oldest first; an unreadable version is named.
func (e *Engine) readBoard(ctx context.Context) ([]workItem, error) {
	vs, err := e.Store.NewestData(ctx, workPrefix)
	if err != nil {
		return nil, err
	}
	var out []workItem
	for _, v := range vs {
		var it workItem
		if err := json.Unmarshal([]byte(v.Body), &it); err != nil {
			return nil, RefusalOr(err, broken("work item "+strings.TrimPrefix(v.Name, workPrefix)+" (data version v"+strconv.Itoa(v.Version)+") does not read: "+errText(err), "nova-sprint work list"))
		}
		_, it.num, _ = workID(it.ID)
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b workItem) int { return cmp.Compare(a.num, b.num) })
	return out, nil
}

// nextFor is actor's next claimable item: the oldest for actor, else the
// oldest for anyone; skip is left out (the item done or blocked in the same
// op). false when none is.
func nextFor(board []workItem, actor, skip string, now time.Time) (workItem, bool) {
	var anyone *workItem
	for k := range board {
		it := board[k]
		if it.ID == skip || !it.claimable(actor, now) {
			continue
		}
		if it.For == actor {
			return it, true
		}
		if anyone == nil {
			anyone = &board[k]
		}
	}
	if anyone != nil {
		return *anyone, true
	}
	return workItem{}, false
}

func findItem(board []workItem, id string) (workItem, bool) {
	for _, it := range board {
		if it.ID == id {
			return it, true
		}
	}
	return workItem{}, false
}

// putItem is the write of it's next version.
func putItem(it workItem) (store.Write, error) {
	body, err := json.Marshal(it)
	return store.PutPolicy{Kind: "data", Name: workPrefix + it.ID, Body: string(body)}, err
}

// boardOp is one board change as an op of kind by actor, fenced on no
// policy or data version written since cur.
func (e *Engine) boardOp(kind, actor string, cur store.Snapshot, note string, items ...workItem) (store.Op, error) {
	op := e.newOp(kind, actor, cur, items)
	op.Expect = []store.Expect{store.UnchangedSince{Seq: cur.Seq, Policies: true}}
	op.Note = note
	for _, it := range items {
		w, err := putItem(it)
		if err != nil {
			return op, err
		}
		op.Writes = append(op.Writes, w)
	}
	return op, nil
}

// onBoard runs plan on a fresh read of the store and the board (the store
// first: a board write after it refuses the op, and the plan runs again)
// and commits its op, fenced. plan returns the op and the receipt's text.
func (e *Engine) onBoard(ctx context.Context, actor, again string, plan func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error)) (string, store.Receipt, error) {
	if err := e.onBus(ctx, actor); err != nil {
		return "", store.Receipt{}, err
	}
	snap, err := e.read(ctx, store.Scope{})
	if err != nil {
		return "", store.Receipt{}, err
	}
	var text string
	answered := false
	r, _, err := e.fenced(ctx, snap, again, func(was, now store.Snapshot) string { return "" }, func(cur store.Snapshot) (store.Op, error) {
		board, err := e.readBoard(ctx)
		if err != nil {
			return store.Op{}, err
		}
		op, t, err := plan(cur, board, e.Now())
		text = t
		if err == nil && len(op.Writes) == 0 {
			// the answer needs no write (nothing to claim): fenced commits nothing
			answered = true
			return op, errAnswered
		}
		return op, err
	})
	if answered {
		return text, r, nil
	}
	return text, r, err
}

// errAnswered ends fenced for a plan whose answer writes nothing; onBoard
// returns the answer.
var errAnswered = errors.New("answered with no write")

// claimLines are a claim's receipt and its next line.
func claimLines(it workItem, actor string) (string, []string) {
	lines := []string{fmt.Sprintf("WORK CLAIMED %s by %s, lease until %s: %s", it.ID, actor, it.Lease.UTC().Format(time.RFC3339), it.Title)}
	if it.Note != "" {
		lines = append(lines, "  note: "+it.Note)
	}
	lines = append(lines, fmt.Sprintf("  added by %s at %s, for %s", it.By, it.Added.UTC().Format(time.RFC3339), orWord(it.For, "anyone")),
		fmt.Sprintf("  at a wall: nova-sprint work block %s --on \"<what is needed, from whom>\" --as %s (%s)", it.ID, actor, workRule),
		fmt.Sprintf("  longer than the lease: nova-sprint work renew %s --as %s", it.ID, actor))
	return fmt.Sprintf("nova-sprint work done %s --result \"<one line>\" --as %s", it.ID, actor), lines
}

// noneLines are the answer when nothing is claimable by actor.
func noneLines(board []workItem, actor string, now time.Time) (string, string) {
	held, blocked := 0, 0
	for _, it := range board {
		switch {
		case it.heldBy(actor, now):
			held++
		case it.State == workBlocked:
			blocked++
		}
	}
	msg := fmt.Sprintf("WORK NONE nothing on the work board is claimable by %s (%d held by you, %d blocked)", actor, held, blocked)
	if blocked > 0 {
		return msg, "nova-sprint work list --blocked --as " + actor
	}
	return msg, waitNext
}

// claim is it claimed by actor from now, for one lease.
func claim(it workItem, actor string, now time.Time) workItem {
	it.State, it.Holder, it.Lease = workClaimed, actor, now.Add(workLease)
	it.On, it.Who, it.Result, it.Since = "", "", "", time.Time{}
	return it
}

// mustHold refuses unless actor may finish or block it: it holds it with
// its lease running, or it is claimable by actor (claimed and finished in
// one op).
func mustHold(it workItem, actor string, now time.Time) *Fail {
	if it.heldBy(actor, now) || it.claimable(actor, now) {
		return nil
	}
	switch {
	case it.State == workClaimed && it.Holder != actor:
		return refuse(fmt.Sprintf("%s is claimed by %s until %s", it.ID, it.Holder, it.Lease.UTC().Format(time.RFC3339)), "nova-sprint work next --as "+actor)
	case it.State == workBlocked:
		return refuse(fmt.Sprintf("%s is blocked on %q by %s since %s", it.ID, it.On, it.Who, it.Since.UTC().Format(time.RFC3339)), "nova-sprint work unblock "+it.ID+" --as "+actor+" once that is met")
	case it.final():
		return refuse(fmt.Sprintf("%s is %s already (by %s)", it.ID, it.State, it.Who), "nova-sprint work next --as "+actor)
	}
	return refuse(it.ID+" is for "+it.For+", not "+actor, "nova-sprint work next --as "+actor)
}

func runWorkAdd(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	title := strings.TrimSpace(strings.Join(in.args, " "))
	if title == "" || strings.ContainsAny(title, "\n\r") {
		return "", misuse("work add", "work add takes the item's title, one line: nova-sprint work add \"<title>\" [--note \"<text>\"] [--for <friend>]")
	}
	forName := in.str("for")
	if forName != "" && !validName(forName) {
		return "", misuse("work add", clip(forName)+" is not a name the sprint takes")
	}
	var added workItem
	text, _, err := e.onBoard(ctx, in.actor, "nova-sprint work add again", func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error) {
		n := 1
		if len(board) > 0 {
			n = board[len(board)-1].num + 1
		}
		it := workItem{ID: "w" + strconv.Itoa(n), Title: title, Note: in.str("note"), By: in.actor, For: forName, Added: now, State: workOpen}
		added = it
		op, err := e.boardOp("work-add", in.actor, cur, "work "+it.ID+" added: "+clip(title), it)
		return op, done("nova-sprint work list --as "+in.actor, fmt.Sprintf("WORK ADDED %s for %s: %s", it.ID, orWord(forName, "anyone"), title)), err
	})
	if err != nil {
		return text, err
	}
	return e.wakeFor(ctx, in.actor, added, text), nil
}

// wakeFor sends the one wake for it, an item just made claimable for one
// friend (work add --for, work unblock), from actor to that friend, and
// adds a line saying so to text. Nothing else wakes: an item for anyone
// wakes no one (no broadcast), and a lease running out is read, not
// ticked. A send that fails is said, never a refusal: the item is on the
// board and next names it.
func (e *Engine) wakeFor(ctx context.Context, actor string, it workItem, text string) string {
	if it.For == "" || it.For == actor || e.Wake == nil {
		return text
	}
	body := fmt.Sprintf("%s is on the work board for you: %s\nrun: nova-sprint work next --as %s", it.ID, it.Title, it.For)
	line := "WOKE " + it.For + ": one bus message from " + actor + " names " + it.ID
	if _, err := e.Wake.SendAs(ctx, actor, it.For, "work "+it.ID+" for you", body); err != nil {
		line = "WAKE NOT SENT to " + it.For + " (" + clip(errText(err)) + "): " + it.ID + " is on the board; tell them"
	}
	head, next, _ := strings.Cut(text, "next: ")
	return head + line + "\nnext: " + next
}

func runWorkNext(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	text, _, err := e.onBoard(ctx, in.actor, "nova-sprint work next again", func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error) {
		it, ok := nextFor(board, in.actor, "", now)
		if !ok {
			msg, next := noneLines(board, in.actor, now)
			return store.Op{}, done(next, msg), nil
		}
		it = claim(it, in.actor, now)
		next, lines := claimLines(it, in.actor)
		op, err := e.boardOp("work-claim", in.actor, cur, "work "+it.ID+" claimed by "+in.actor, it)
		return op, done(next, lines...), err
	})
	return text, err
}

// finishThen is done or block: it, as change makes it, and the actor's next
// item claimed in the same op, printed as work next prints it.
func (e *Engine) finishThen(ctx context.Context, in *input, kind string, change func(it workItem, now time.Time) (workItem, string)) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	text, _, err := e.onBoard(ctx, in.actor, "nova-sprint "+in.verb+" again", func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, "", refuse("no work item "+id, "nova-sprint work list --as "+in.actor)
		}
		if f := mustHold(it, in.actor, now); f != nil {
			return store.Op{}, "", f
		}
		it, line := change(it, now)
		items, next := []workItem{it}, ""
		lines := []string{line}
		if n, ok := nextFor(board, in.actor, it.ID, now); ok {
			n = claim(n, in.actor, now)
			items = append(items, n)
			var more []string
			next, more = claimLines(n, in.actor)
			lines = append(lines, more...)
		} else {
			msg, nx := noneLines(board, in.actor, now)
			next = nx
			lines = append(lines, msg)
		}
		op, err := e.boardOp(kind, in.actor, cur, line, items...)
		return op, done(next, lines...), err
	})
	return text, err
}

func runWorkDone(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	result := strings.TrimSpace(in.str("result"))
	if result == "" || strings.ContainsAny(result, "\n\r") {
		return "", misuse("work done", "work done takes --result \"<one line>\": what came of it, for whoever reads the board")
	}
	return e.finishThen(ctx, in, "work-done", func(it workItem, now time.Time) (workItem, string) {
		it.State, it.Holder, it.Lease, it.Who, it.Since, it.Result = workDone, "", time.Time{}, in.actor, now, result
		return it, fmt.Sprintf("WORK DONE %s by %s: %s", it.ID, in.actor, result)
	})
}

func runWorkBlock(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	on := strings.TrimSpace(in.str("on"))
	if on == "" || strings.ContainsAny(on, "\n\r") {
		return "", misuse("work block", "work block takes --on \"<what is needed, from whom>\", one line")
	}
	return e.finishThen(ctx, in, "work-block", func(it workItem, now time.Time) (workItem, string) {
		it.State, it.Holder, it.Lease, it.Who, it.Since, it.On = workBlocked, "", time.Time{}, in.actor, now, on
		return it, fmt.Sprintf("WORK BLOCKED %s on %q by %s; nova-sprint work unblock %s returns it once that is met", it.ID, on, in.actor, it.ID)
	})
}

func runWorkUnblock(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	var freed workItem
	text, _, err := e.onBoard(ctx, in.actor, "nova-sprint work unblock again", func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, "", refuse("no work item "+id, "nova-sprint work list --as "+in.actor)
		}
		if it.State != workBlocked {
			return store.Op{}, "", refuse(id+" is "+it.State+", not blocked", "nova-sprint work list --blocked --as "+in.actor)
		}
		line := fmt.Sprintf("WORK UNBLOCKED %s by %s: claimable again (it was blocked on %q by %s since %s)", id, in.actor, it.On, it.Who, it.Since.UTC().Format(time.RFC3339))
		it.State, it.On, it.Who, it.Since = workOpen, "", "", time.Time{}
		freed = it
		op, err := e.boardOp("work-unblock", in.actor, cur, line, it)
		return op, done("nova-sprint work next --as "+in.actor, line), err
	})
	if err != nil {
		return text, err
	}
	return e.wakeFor(ctx, in.actor, freed, text), nil
}

func runWorkDrop(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	reason := strings.TrimSpace(in.str("reason"))
	if reason == "" {
		return "", misuse("work drop", "work drop takes --reason \"<why it should not be done>\"")
	}
	text, _, err := e.onBoard(ctx, in.actor, "nova-sprint work drop again", func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, "", refuse("no work item "+id, "nova-sprint work list --as "+in.actor)
		}
		if it.final() {
			return store.Op{}, "", refuse(fmt.Sprintf("%s is %s already (by %s)", id, it.State, it.Who), "nova-sprint work list --as "+in.actor)
		}
		was := it.Holder
		it.State, it.Holder, it.Lease, it.On, it.Who, it.Since, it.Result = workDropped, "", time.Time{}, "", in.actor, now, reason
		line := fmt.Sprintf("WORK DROPPED %s by %s: %s", id, in.actor, reason)
		if was != "" && was != in.actor {
			line += " (" + was + " held it: tell them)"
		}
		op, err := e.boardOp("work-drop", in.actor, cur, line, it)
		return op, done("nova-sprint work list --as "+in.actor, line), err
	})
	return text, err
}

func runWorkRenew(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	text, _, err := e.onBoard(ctx, in.actor, "nova-sprint work renew again", func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, string, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, "", refuse("no work item "+id, "nova-sprint work list --as "+in.actor)
		}
		if it.State != workClaimed || it.Holder != in.actor {
			if f := mustHold(it, in.actor, now); f != nil {
				return store.Op{}, "", f
			}
			return store.Op{}, "", refuse(id+" is not claimed by "+in.actor, "nova-sprint work next --as "+in.actor)
		}
		it.Lease = now.Add(workLease)
		line := fmt.Sprintf("WORK RENEWED %s by %s, lease until %s", id, in.actor, it.Lease.UTC().Format(time.RFC3339))
		op, err := e.boardOp("work-renew", in.actor, cur, line, it)
		return op, done(fmt.Sprintf("nova-sprint work done %s --result \"<one line>\" --as %s", id, in.actor), line), err
	})
	return text, err
}

func runWorkList(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	if err := e.onBus(ctx, in.actor); err != nil {
		return "", err
	}
	if _, err := e.read(ctx, store.Scope{}); err != nil {
		return "", err
	}
	board, err := e.readBoard(ctx)
	if err != nil {
		return "", err
	}
	now := e.Now()
	var lines []string
	claimable := 0
	for _, it := range board {
		if it.claimable(in.actor, now) {
			claimable++
		}
		switch {
		case in.has("blocked") && it.State != workBlocked:
			continue
		case !in.has("all") && it.final():
			continue
		}
		lines = append(lines, workLine(it, now))
	}
	head := fmt.Sprintf("WORK BOARD %d shown, %d claimable by %s", len(lines), claimable, in.actor)
	if in.has("blocked") {
		head = fmt.Sprintf("WORK BOARD %d blocked (each: what it needs, from whom; nova-sprint work unblock <id> once it is met)", len(lines))
	}
	next := waitNext
	if claimable > 0 {
		next = "nova-sprint work next --as " + in.actor
	}
	return done(next, append([]string{head}, lines...)...), nil
}

// workLine is one item as list prints it.
func workLine(it workItem, now time.Time) string {
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	s := fmt.Sprintf("  %s %s", it.ID, it.State)
	switch it.State {
	case workClaimed:
		if now.Before(it.Lease) {
			s += " by " + it.Holder + " until " + at(it.Lease)
		} else {
			s += " by " + it.Holder + ", lease ran out at " + at(it.Lease) + " (claimable)"
		}
	case workBlocked:
		s += fmt.Sprintf(" on %q by %s since %s", it.On, it.Who, at(it.Since))
	case workDone, workDropped:
		s += fmt.Sprintf(" by %s at %s: %s", it.Who, at(it.Since), it.Result)
	}
	s += fmt.Sprintf(" | for %s, added by %s: %s", orWord(it.For, "anyone"), it.By, it.Title)
	if it.Note != "" {
		s += " | note: " + it.Note
	}
	return s
}

// claimableFor counts the items actor could claim now: next points a friend
// with nothing else to do at the board. An unreadable board counts none.
func (e *Engine) claimableFor(ctx context.Context, actor string) int {
	if e.Store == nil {
		return 0
	}
	board, err := e.readBoard(ctx)
	if err != nil {
		return 0
	}
	n, now := 0, e.Now()
	for _, it := range board {
		if it.claimable(actor, now) {
			n++
		}
	}
	return n
}

func workBoardVerbs() []*verb {
	who := []string{"not on the bus: the bus hook (nova-sprint help playbook worker); no sprint hook is needed"}
	return []*verb{
		{name: "work add", group: "work board", role: roleFriend, usage: "\"<title>\" [--note \"<text>\"] [--for <friend>] --as <you>", flags: "note= for=", min: 1, max: -1, run: runWorkAdd,
			about: "adds an item to the work board, a shared list of ad-hoc work between friends outside the sprint (no stream, repository, tier, review or deal): a one-line title, an optional note, and the one friend it is for (left out: anyone); prints its id. An item for one friend sends that friend one bus message from you naming it (its wake; nothing repeats it); an item for anyone wakes no one",
			needs: append(who, "no title: nova-sprint work add \"<title>\"")},
		{name: "work next", group: "work board", role: roleFriend, usage: "--as <you>", max: 0, run: runWorkNext,
			about: "claims your next item from the work board, the oldest for you, else the oldest for anyone, open or with its lease run out, and prints it with its done and block commands; the claim holds for a lease of 2 hours (work renew starts it again), and an item whose lease runs out is anyone's again. " + workRule,
			needs: who},
		{name: "work done", group: "work board", role: roleFriend, usage: "<id> --result \"<one line>\" --as <you>", flags: "result=", min: 1, max: 1, run: runWorkDone,
			about: "marks an item you hold done with a one-line result and, in the same step, claims and prints your next item, as work next does",
			needs: append(who, "no --result: --result \"<one line>\"", "claimed by another friend with its lease running, blocked, or final: the line names it")},
		{name: "work block", group: "work board", role: roleFriend, usage: "<id> --on \"<what is needed, from whom>\" --as <you>", flags: "on=", min: 1, max: 1, run: runWorkBlock,
			about: "you hit a wall: gives the item back as blocked, with what it needs and from whom (work list --blocked shows it, for the coordinator or Glenn to clear), and in the same step claims and prints your next item, as work next does. " + workRule,
			needs: append(who, "no --on: --on \"<what is needed, from whom>\"", "claimed by another friend with its lease running, blocked, or final: the line names it")},
		{name: "work unblock", group: "work board", role: roleFriend, usage: "<id> --as <you>", min: 1, max: 1, run: runWorkUnblock,
			about: "returns a blocked item to the claimable pool once what it needed is met; anyone may. An item for one friend sends that friend one bus message, as work add does",
			needs: append(who, "not blocked: nova-sprint work list --blocked")},
		{name: "work list", group: "work board", role: roleFriend, usage: "[--blocked] [--all] --as <you>", flags: "blocked all", max: 0, run: runWorkList,
			about: "the work board, one line each: open, claimed (by whom, until when) and blocked (on what, by whom, since when); --blocked only the walls; --all done and dropped too"},
		{name: "work drop", group: "work board", role: roleFriend, usage: "<id> --reason \"<why>\" --as <you>", flags: "reason=", min: 1, max: 1, run: runWorkDrop,
			about: "takes an item off the work board that should not be done, with the reason; anyone may, its holder's claim ends",
			needs: append(who, "no --reason: --reason \"<why>\"", "done or dropped already")},
		{name: "work renew", group: "work board", role: roleFriend, usage: "<id> --as <you>", min: 1, max: 1, run: runWorkRenew,
			about: "starts the 2-hour lease of an item you hold again, for work that runs longer",
			needs: append(who, "not claimed by you: nova-sprint work next")},
	}
}
