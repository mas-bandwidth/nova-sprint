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
// Each item is a row of the store's own table, sprint.work (round 36): the
// store keeps the item's body (workItem, as JSON) and whether it is open,
// and reads none of the rest. Every verb reads the store, then the board,
// and commits one op fenced on no work item written since that read
// (UnchangedSince Work), planned again on a refusal (fenced): two friends
// never claim one item (WorkBoard.tla OneLiveClaim). The fence names only
// the board, so no board write refuses a policy, setup or friend write.
//
// A claim holds a lease; a lease run out makes the item claimable again, by
// whoever it is for, at the next read, with no tick (a friend that went
// away gives its item back by itself). done and block hand the friend its
// next item in the same op and print it, one it already holds first: "whenever
// a friend hits a wall, they just stop" (Glenn, 2026-11-30), so the wall is
// a block with its need, and the next item is in hand (OffersNext).
//
// The board's read is every open item and the closed ones of the last
// workKeep: a done or dropped item older than that is pruned from every
// read but add's, which reads every id so that none is used twice; the log
// keeps every item whatever its age.

// workLease is how long a claim holds before the item is claimable again;
// work renew starts it again.
const workLease = 2 * time.Hour

// workKeep is how long a done or dropped item stays on the board's reads
// (work list --all); after it the item is pruned from them.
const workKeep = 7 * 24 * time.Hour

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

// workItem is one item's state: the body the store keeps for it.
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

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// workID is "w7" or "7" as the board's id, w7.
func workID(s string) (string, int, *Fail) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "w"))
	if err != nil || n < 1 {
		return "", 0, refuse("no work item "+clip(s)+" (an id is w7, as work add and work list print it: "+badNumber(s, err)+")", "nova-sprint work list")
	}
	return "w" + strconv.Itoa(n), n, nil
}

// singleLine refuses a flag's text with a line break: every line the board
// prints is one line, and a next: line is only ever the board's own.
func singleLine(verb, flag, s string) *Fail {
	if strings.ContainsAny(s, "\n\r") {
		return misuse(verb, flag+" is one line: it holds a line break")
	}
	return nil
}

// readBoard is the board as of since (the open items and the closed ones
// at or after since; a zero since every item), oldest first.
func (e *Engine) readBoard(ctx context.Context, since time.Time) ([]workItem, error) {
	rows, err := e.Store.Work(ctx, since)
	if err != nil {
		return nil, err
	}
	out := make([]workItem, 0, len(rows))
	for _, r := range rows {
		var it workItem
		if err := json.Unmarshal([]byte(r.Body), &it); err != nil {
			return nil, RefusalOr(err, broken("work item "+r.ID+" does not read: "+errText(err), "nova-sprint work list"))
		}
		_, it.num, _ = workID(it.ID)
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b workItem) int { return cmp.Compare(a.num, b.num) })
	return out, nil
}

// held is every item actor holds with its lease running, oldest first.
func held(board []workItem, actor string, now time.Time) []workItem {
	var out []workItem
	for _, it := range board {
		if it.heldBy(actor, now) {
			out = append(out, it)
		}
	}
	return out
}

// nextFor is actor's next claimable item, skip left out: the oldest for
// actor, else the oldest for anyone; false when none is.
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

// boardOp is one board change as an op of kind by actor, fenced on no work
// item written since cur: each item's next row.
func (e *Engine) boardOp(kind, actor string, cur store.Snapshot, note string, items ...workItem) (store.Op, error) {
	op := e.newOp(kind, actor, cur, items)
	op.Expect = []store.Expect{store.UnchangedSince{Seq: cur.Seq, Work: true}}
	op.Note = note
	for _, it := range items {
		body, err := json.Marshal(it)
		if err != nil {
			return op, err
		}
		op.Writes = append(op.Writes, store.PutWork{ID: it.ID, Body: string(body), Open: !it.final()})
	}
	return op, nil
}

// boardAnswer is a board verb's output before it is printed: its lines and its
// next command. The wake adds its line after the commit.
type boardAnswer struct {
	lines []string
	next  string
	wake  workItem // the item whose friend is woken once the op commits ("" ID: none)
}

func (a boardAnswer) text() string { return done(a.next, a.lines...) }

// errAnswered ends fenced for a plan whose boardAnswer writes nothing.
var errAnswered = errors.New("answered with no write")

// onBoard runs plan on a fresh read of the store and then of the board as of
// since (the store first: a board write after it refuses the op, and the
// plan runs again) and commits its op, fenced; an op with no writes is an
// boardAnswer, committed by nothing. again is the verb's own command line, for
// the refusal after the last try.
func (e *Engine) onBoard(ctx context.Context, actor, again string, since func(now time.Time) time.Time, plan func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error)) (boardAnswer, error) {
	if err := e.onBus(ctx, actor); err != nil {
		return boardAnswer{}, err
	}
	snap, err := e.read(ctx, store.Scope{})
	if err != nil {
		return boardAnswer{}, err
	}
	var a boardAnswer
	answered := false
	_, _, err = e.fenced(ctx, snap, again, func(was, now store.Snapshot) string { return "" }, func(cur store.Snapshot) (store.Op, error) {
		now := e.Now()
		board, err := e.readBoard(ctx, since(now))
		if err != nil {
			return store.Op{}, err
		}
		op, got, err := plan(cur, board, now)
		a = got
		if err == nil && len(op.Writes) == 0 {
			answered = true
			return op, errAnswered
		}
		return op, err
	})
	if answered {
		return a, nil
	}
	return a, err
}

// openBoard is the board's read for every verb but add and list --all: the
// open items, and the closed ones of the last workKeep.
func openBoard(now time.Time) time.Time { return now.Add(-workKeep) }

// claimLines are a claim's (or a held item's) lines and its next command.
func claimLines(verb string, it workItem, actor string) ([]string, string) {
	lines := []string{fmt.Sprintf("WORK %s %s by %s, lease until %s: %s", verb, it.ID, actor, stamp(it.Lease), it.Title)}
	if it.Note != "" {
		lines = append(lines, "  note: "+it.Note)
	}
	lines = append(lines, fmt.Sprintf("  added by %s at %s, for %s", it.By, stamp(it.Added), orWord(it.For, "anyone")),
		fmt.Sprintf("  at a wall: nova-sprint work block %s --on \"<what is needed, from whom>\" --as %s (%s)", it.ID, actor, workRule),
		fmt.Sprintf("  longer than the lease: nova-sprint work renew %s --as %s", it.ID, actor))
	return lines, fmt.Sprintf("nova-sprint work done %s --result \"<one line>\" --as %s", it.ID, actor)
}

// alsoHeld is one line naming the other items actor holds, or none.
func alsoHeld(hs []workItem, shown string) []string {
	var ids []string
	for _, h := range hs {
		if h.ID != shown {
			ids = append(ids, h.ID+" (until "+stamp(h.Lease)+")")
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return []string{"  you also hold " + strings.Join(ids, ", ") + ": finish each with work done, or work block it"}
}

// noneLines are the boardAnswer when actor holds nothing and nothing is
// claimable by it.
func noneLines(board []workItem, actor string) ([]string, string) {
	blocked := 0
	for _, it := range board {
		if it.State == workBlocked {
			blocked++
		}
	}
	msg := fmt.Sprintf("WORK NONE nothing on the work board is claimable by %s, and %s holds nothing (%d blocked)", actor, actor, blocked)
	if blocked > 0 {
		return []string{msg}, "nova-sprint work list --blocked --as " + actor
	}
	return []string{msg}, waitNext
}

// claim is it claimed by actor from now, for one lease.
func claim(it workItem, actor string, now time.Time) workItem {
	it.State, it.Holder, it.Lease = workClaimed, actor, now.Add(workLease)
	it.On, it.Who, it.Result, it.Since = "", "", "", time.Time{}
	return it
}

// handNext is the item actor goes on with, leaving skip aside: one it
// holds already (the oldest, re-presented with no write), else its next
// claimable item claimed from now (claimed true), else none. Its lines name
// the other items actor holds.
func handNext(board []workItem, actor, skip string, now time.Time) (it workItem, claimed bool, lines []string, next string) {
	var hs []workItem
	for _, h := range held(board, actor, now) {
		if h.ID != skip {
			hs = append(hs, h)
		}
	}
	if len(hs) > 0 {
		it = hs[0]
		lines, next = claimLines("HELD", it, actor)
		return it, false, append(lines, alsoHeld(hs, it.ID)...), next
	}
	n, ok := nextFor(board, actor, skip, now)
	if !ok {
		lines, next = noneLines(board, actor)
		return workItem{}, false, lines, next
	}
	it = claim(n, actor, now)
	lines, next = claimLines("CLAIMED", it, actor)
	return it, true, lines, next
}

// mustHold refuses unless actor may finish or block it: it holds it with
// its lease running, or it is claimable by actor (claimed and finished in
// one op).
func mustHold(it workItem, actor string, now time.Time) *Fail {
	if it.heldBy(actor, now) || it.claimable(actor, now) {
		return nil
	}
	switch {
	case it.State == workClaimed && it.Holder != actor && now.Before(it.Lease):
		return refuse(fmt.Sprintf("%s is claimed by %s until %s", it.ID, it.Holder, stamp(it.Lease)), "nova-sprint work next --as "+actor)
	case it.State == workBlocked:
		return refuse(fmt.Sprintf("%s is blocked on %q by %s since %s", it.ID, it.On, it.Who, stamp(it.Since)), "nova-sprint work unblock "+it.ID+" --as "+actor+" once that is met")
	case it.final():
		return refuse(fmt.Sprintf("%s is %s already (by %s)", it.ID, it.State, it.Who), "nova-sprint work next --as "+actor)
	}
	return refuse(it.ID+" is for "+it.For+", not "+actor, "nova-sprint work next --as "+actor)
}

// noItem is the refusal of an id the board does not have (or has pruned).
func noItem(id, actor string) *Fail {
	return refuse("no work item "+id+" on the board (a done or dropped item leaves it after 7 days)", "nova-sprint work list --all --as "+actor)
}

// workTitleMax caps an item's title: its wake carries it, within the bus's
// message cap, and a list line shows it whole.
const workTitleMax = 200

func runWorkAdd(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	title := strings.TrimSpace(strings.Join(in.args, " "))
	if title == "" {
		return "", misuse("work add", "work add takes the item's title, one line: nova-sprint work add \"<title>\" [--note \"<text>\"] [--for <friend>]")
	}
	note, forName := in.str("note"), in.str("for")
	if f := cmp.Or(singleLine("work add", "the title", title), singleLine("work add", "--note", note)); f != nil {
		return "", f
	}
	if len(title) > workTitleMax {
		return "", misuse("work add", fmt.Sprintf("the title is %d bytes, over %d: put the detail in --note", len(title), workTitleMax))
	}
	if forName != "" {
		seat, ok := store.Seat(forName) // nexus/<name> is the friend <name>, as --as is
		if !ok || !validName(seat) {
			return "", misuse("work add", clip(forName)+" is not a name the sprint takes")
		}
		forName = seat
	}
	again := fmt.Sprintf("nova-sprint work add %q", title)
	if note != "" {
		again += fmt.Sprintf(" --note %q", note)
	}
	if forName != "" {
		again += " --for " + forName
	}
	again += " --as " + in.actor
	// add reads every item, pruned ones too, so that no id is used twice
	a, err := e.onBoard(ctx, in.actor, again, func(time.Time) time.Time { return time.Time{} }, func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error) {
		n := 1
		if len(board) > 0 {
			n = board[len(board)-1].num + 1
		}
		it := workItem{ID: "w" + strconv.Itoa(n), Title: title, Note: note, By: in.actor, For: forName, Added: now, State: workOpen}
		op, err := e.boardOp("work-add", in.actor, cur, "work "+it.ID+" added: "+clip(title), it)
		return op, boardAnswer{lines: []string{fmt.Sprintf("WORK ADDED %s for %s: %s", it.ID, orWord(forName, "anyone"), title)}, next: "nova-sprint work list --as " + in.actor, wake: it}, err
	})
	if err != nil {
		return "", err
	}
	return e.woken(ctx, in.actor, a), nil
}

func runWorkNext(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	a, err := e.onBoard(ctx, in.actor, "nova-sprint work next --as "+in.actor, openBoard, func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error) {
		it, claimed, lines, next := handNext(board, in.actor, "", now)
		if !claimed {
			return store.Op{}, boardAnswer{lines: lines, next: next}, nil
		}
		op, err := e.boardOp("work-claim", in.actor, cur, "work "+it.ID+" claimed by "+in.actor, it)
		return op, boardAnswer{lines: lines, next: next}, err
	})
	return a.text(), err
}

// finishThen is done or block: the item, as change makes it, and the item
// actor goes on with (handNext) in the same op, printed as work next prints
// it.
func (e *Engine) finishThen(ctx context.Context, in *input, kind, again string, change func(it workItem, now time.Time) (workItem, string)) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	a, err := e.onBoard(ctx, in.actor, again, openBoard, func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, boardAnswer{}, noItem(id, in.actor)
		}
		if f := mustHold(it, in.actor, now); f != nil {
			return store.Op{}, boardAnswer{}, f
		}
		it, line := change(it, now)
		n, claimed, lines, next := handNext(board, in.actor, it.ID, now)
		items := []workItem{it}
		if claimed {
			items = append(items, n)
		}
		op, err := e.boardOp(kind, in.actor, cur, line, items...)
		return op, boardAnswer{lines: append([]string{line}, lines...), next: next}, err
	})
	return a.text(), err
}

func runWorkDone(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	result := strings.TrimSpace(in.str("result"))
	if result == "" {
		return "", misuse("work done", "work done takes --result \"<one line>\": what came of it, for whoever reads the board")
	}
	if f := singleLine("work done", "--result", result); f != nil {
		return "", f
	}
	again := fmt.Sprintf("nova-sprint work done %s --result %q --as %s", in.arg(0), result, in.actor)
	return e.finishThen(ctx, in, "work-done", again, func(it workItem, now time.Time) (workItem, string) {
		it.State, it.Holder, it.Lease, it.Who, it.Since, it.Result = workDone, "", time.Time{}, in.actor, now, result
		return it, fmt.Sprintf("WORK DONE %s by %s: %s", it.ID, in.actor, result)
	})
}

func runWorkBlock(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	on := strings.TrimSpace(in.str("on"))
	if on == "" {
		return "", misuse("work block", "work block takes --on \"<what is needed, from whom>\", one line")
	}
	if f := singleLine("work block", "--on", on); f != nil {
		return "", f
	}
	again := fmt.Sprintf("nova-sprint work block %s --on %q --as %s", in.arg(0), on, in.actor)
	return e.finishThen(ctx, in, "work-block", again, func(it workItem, now time.Time) (workItem, string) {
		it.State, it.Holder, it.Lease, it.Who, it.Since, it.On = workBlocked, "", time.Time{}, in.actor, now, on
		return it, fmt.Sprintf("WORK BLOCKED %s on %q by %s; nova-sprint work unblock %s returns it once that is met", it.ID, on, in.actor, it.ID)
	})
}

func runWorkUnblock(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	a, err := e.onBoard(ctx, in.actor, "nova-sprint work unblock "+id+" --as "+in.actor, openBoard, func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, boardAnswer{}, noItem(id, in.actor)
		}
		if it.State != workBlocked {
			return store.Op{}, boardAnswer{}, refuse(id+" is "+it.State+", not blocked", "nova-sprint work list --blocked --as "+in.actor)
		}
		line := fmt.Sprintf("WORK UNBLOCKED %s by %s: claimable again (it was blocked on %q by %s since %s)", id, in.actor, it.On, it.Who, stamp(it.Since))
		it.State, it.On, it.Who, it.Since = workOpen, "", "", time.Time{}
		op, err := e.boardOp("work-unblock", in.actor, cur, line, it)
		return op, boardAnswer{lines: []string{line}, next: "nova-sprint work next --as " + in.actor, wake: it}, err
	})
	if err != nil {
		return "", err
	}
	return e.woken(ctx, in.actor, a), nil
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
	if f := singleLine("work drop", "--reason", reason); f != nil {
		return "", f
	}
	again := fmt.Sprintf("nova-sprint work drop %s --reason %q --as %s", id, reason, in.actor)
	a, err := e.onBoard(ctx, in.actor, again, openBoard, func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, boardAnswer{}, noItem(id, in.actor)
		}
		if it.final() {
			return store.Op{}, boardAnswer{}, refuse(fmt.Sprintf("%s is %s already (by %s)", id, it.State, it.Who), "nova-sprint work list --as "+in.actor)
		}
		was := ""
		if it.heldBy(it.Holder, now) && it.Holder != in.actor {
			was = it.Holder
		}
		it.State, it.Holder, it.Lease, it.On, it.Who, it.Since, it.Result = workDropped, "", time.Time{}, "", in.actor, now, reason
		line := fmt.Sprintf("WORK DROPPED %s by %s: %s", id, in.actor, reason)
		if was != "" {
			line += " (" + was + " held it: tell them)"
		}
		op, err := e.boardOp("work-drop", in.actor, cur, line, it)
		return op, boardAnswer{lines: []string{line}, next: "nova-sprint work list --as " + in.actor}, err
	})
	return a.text(), err
}

func runWorkRenew(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	id, _, f := workID(in.arg(0))
	if f != nil {
		return "", f
	}
	a, err := e.onBoard(ctx, in.actor, "nova-sprint work renew "+id+" --as "+in.actor, openBoard, func(cur store.Snapshot, board []workItem, now time.Time) (store.Op, boardAnswer, error) {
		it, ok := findItem(board, id)
		if !ok {
			return store.Op{}, boardAnswer{}, noItem(id, in.actor)
		}
		// the holder renews while no one else claimed it, its lease running or run out
		if it.State != workClaimed || it.Holder != in.actor {
			if f := mustHold(it, in.actor, now); f != nil {
				return store.Op{}, boardAnswer{}, f
			}
			return store.Op{}, boardAnswer{}, refuse(id+" is not claimed by "+in.actor, "nova-sprint work next --as "+in.actor)
		}
		if it.Lease.Equal(now.Add(workLease)) { // renewed at this instant already: nothing to write
			return store.Op{}, boardAnswer{lines: []string{fmt.Sprintf("WORK RENEWED %s by %s, lease until %s", id, in.actor, stamp(it.Lease))}, next: fmt.Sprintf("nova-sprint work done %s --result \"<one line>\" --as %s", id, in.actor)}, nil
		}
		it.Lease = now.Add(workLease)
		line := fmt.Sprintf("WORK RENEWED %s by %s, lease until %s", id, in.actor, stamp(it.Lease))
		op, err := e.boardOp("work-renew", in.actor, cur, line, it)
		return op, boardAnswer{lines: []string{line}, next: fmt.Sprintf("nova-sprint work done %s --result \"<one line>\" --as %s", id, in.actor)}, err
	})
	return a.text(), err
}

func runWorkList(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	if err := e.onBus(ctx, in.actor); err != nil {
		return "", err
	}
	if _, err := e.read(ctx, store.Scope{}); err != nil {
		return "", err
	}
	now := e.Now()
	board, err := e.readBoard(ctx, openBoard(now))
	if err != nil {
		return "", err
	}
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
	if in.has("all") {
		head += " (done and dropped: the last 7 days)"
	}
	if in.has("blocked") {
		head = fmt.Sprintf("WORK BOARD %d blocked (each: what it needs, from whom; nova-sprint work unblock <id> once it is met)", len(lines))
	}
	next := waitNext
	if claimable > 0 || len(held(board, in.actor, now)) > 0 {
		next = "nova-sprint work next --as " + in.actor
	}
	return done(next, append([]string{head}, lines...)...), nil
}

// workLine is one item as list prints it.
func workLine(it workItem, now time.Time) string {
	s := fmt.Sprintf("  %s %s", it.ID, it.State)
	switch it.State {
	case workClaimed:
		if now.Before(it.Lease) {
			s += " by " + it.Holder + " until " + stamp(it.Lease)
		} else {
			s += " by " + it.Holder + ", lease ran out at " + stamp(it.Lease) + " (claimable by " + orWord(it.For, "anyone") + ")"
		}
	case workBlocked:
		s += fmt.Sprintf(" on %q by %s since %s", it.On, it.Who, stamp(it.Since))
	case workDone, workDropped:
		s += fmt.Sprintf(" by %s at %s: %s", it.Who, stamp(it.Since), it.Result)
	}
	s += fmt.Sprintf(" | for %s, added by %s: %s", orWord(it.For, "anyone"), it.By, it.Title)
	if it.Note != "" {
		s += " | note: " + it.Note
	}
	return s
}

// woken is a's text with the one wake for a.wake, an item just made
// claimable for one friend (work add --for, work unblock), sent from actor
// to that friend once the op has committed, and a line saying so. Nothing
// else wakes: an item for anyone wakes no one (no broadcast), and a lease
// running out is read, not ticked. A send that fails is said, never a
// refusal: the item is on the board and next names it (WorkBoard.tla Wake).
func (e *Engine) woken(ctx context.Context, actor string, a boardAnswer) string {
	it := a.wake
	if it.ID == "" || it.For == "" || it.For == actor || e.Wake == nil {
		return a.text()
	}
	body := fmt.Sprintf("%s is on the work board for you: %s\nrun: nova-sprint work next --as %s", it.ID, it.Title, it.For)
	line := "WOKE " + it.For + ": one bus message from " + actor + " names " + it.ID
	if _, err := e.Wake.SendAs(ctx, actor, it.For, "work "+it.ID+" for you", body); err != nil {
		line = "WAKE NOT SENT to " + it.For + " (" + clip(errText(err)) + "): " + it.ID + " is on the board; tell them"
	}
	a.lines = append(a.lines, line)
	return a.text()
}

// boardFor counts what actor could go on with on the board now (items it
// holds and items it could claim): next points a friend with nothing else
// to do at the board. An unreadable board counts none.
func (e *Engine) boardFor(ctx context.Context, actor string) int {
	if e.Store == nil {
		return 0
	}
	now := e.Now()
	board, err := e.readBoard(ctx, now) // the open items only
	if err != nil {
		return 0
	}
	n := 0
	for _, it := range board {
		if it.claimable(actor, now) || it.heldBy(actor, now) {
			n++
		}
	}
	return n
}

func workBoardVerbs() []*verb {
	who := []string{"not on the bus: the bus hook (nova-sprint help playbook worker); no sprint hook is needed"}
	return []*verb{
		{name: "work add", group: "work board", role: roleFriend, usage: "\"<title>\" [--note \"<text>\"] [--for <friend>] --as <you>", flags: "note= for=", min: 1, max: -1, run: runWorkAdd,
			about: "adds an item to the work board, a shared list of ad-hoc work between friends outside the sprint (no stream, repository, tier, review or deal): a one-line title, an optional one-line note, and the one friend it is for (left out: anyone); prints its id. An item for one friend sends that friend one bus message from you naming it (its wake; nothing repeats it); an item for anyone wakes no one",
			needs: append(who, "no title, or a title or note with a line break: nova-sprint work add \"<title>\"")},
		{name: "work next", group: "work board", role: roleFriend, usage: "--as <you>", max: 0, run: runWorkNext,
			about: "your next item on the work board: one you hold already (the oldest, shown again with the others you hold), else it claims the oldest claimable for you, else the oldest for anyone, and prints it with its done and block commands; a claim holds for a lease of 2 hours (work renew starts it again), and an item whose lease runs out is claimable again by whoever it is for. " + workRule,
			needs: who},
		{name: "work done", group: "work board", role: roleFriend, usage: "<id> --result \"<one line>\" --as <you>", flags: "result=", min: 1, max: 1, run: runWorkDone,
			about: "marks an item you hold (or could claim) done with a one-line result and, in the same step, hands you your next item as work next does (one you hold, else a new claim)",
			needs: append(who, "no --result, or one with a line break: --result \"<one line>\"", "claimed by another friend with its lease running, blocked, or final: the line names it")},
		{name: "work block", group: "work board", role: roleFriend, usage: "<id> --on \"<what is needed, from whom>\" --as <you>", flags: "on=", min: 1, max: 1, run: runWorkBlock,
			about: "you hit a wall on an item you hold (or could claim): gives it back as blocked, with what it needs and from whom (work list --blocked shows it, for the coordinator or Glenn to clear), and in the same step hands you your next item as work next does. " + workRule,
			needs: append(who, "no --on, or one with a line break: --on \"<what is needed, from whom>\"", "claimed by another friend with its lease running, blocked, or final: the line names it")},
		{name: "work unblock", group: "work board", role: roleFriend, usage: "<id> --as <you>", min: 1, max: 1, run: runWorkUnblock,
			about: "returns a blocked item to the claimable pool once what it needed is met; anyone may. An item for one friend sends that friend one bus message, as work add does",
			needs: append(who, "not blocked: nova-sprint work list --blocked")},
		{name: "work list", group: "work board", role: roleFriend, usage: "[--blocked] [--all] --as <you>", flags: "blocked all", max: 0, run: runWorkList,
			about: "the work board, one line each: open, claimed (by whom, until when) and blocked (on what, by whom, since when); --blocked only the walls; --all the done and dropped of the last 7 days too (older ones are pruned from the board's reads, never from the log)"},
		{name: "work drop", group: "work board", role: roleFriend, usage: "<id> --reason \"<why>\" --as <you>", flags: "reason=", min: 1, max: 1, run: runWorkDrop,
			about: "takes an item off the work board that should not be done, with a one-line reason; anyone may, its holder's claim ends",
			needs: append(who, "no --reason, or one with a line break: --reason \"<why>\"", "done or dropped already")},
		{name: "work renew", group: "work board", role: roleFriend, usage: "<id> --as <you>", min: 1, max: 1, run: runWorkRenew,
			about: "starts the 2-hour lease of an item you hold again, for work that runs longer; a lease that ran out is renewed while no one else claimed the item",
			needs: append(who, "not claimed by you: nova-sprint work next")},
	}
}
