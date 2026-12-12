package verbs

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// runHook is `hook` (Stella's rulings, 2026-11-06): the name on the bus
// first; the session is the bus hook's, the id nova-bus who shows for the
// name (2026-11-11; the sprint minted its own before, bound to nothing);
// one hook per name and one
// coordinator per sprint; a worker only once the sprint has a commit
// identity; the identity's two git config lines and where the role's
// playbook is printed (help playbook: the hook is run after every
// wrap-around, and the playbook is read once). A worker's restart
// is the bus hook, its own unhook, this hook, then next.
func runHook(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	r := in.str("role")
	if r != "worker" && r != "coordinator" {
		return "", misuse("hook", "--role is worker or coordinator")
	}
	if err := e.onBus(ctx, in.actor); err != nil {
		return "", err
	}
	if r == "worker" {
		if err := e.namedForHook(ctx, in.actor); err != nil {
			return "", err
		}
	}
	snap, err := e.read(ctx, store.Scope{}) // the store credential finish and read need: without it, CredentialFix
	if err != nil {
		return "", err
	}
	if r == "worker" && !snap.Identity.Set() { // nothing commits until the sprint knows as whom
		return "", noIdentity()
	}
	warns := e.originsReadable(ctx, snap, r)
	out, err := e.hookAs(ctx, snap, in.actor, r)
	if err != nil {
		return "", err
	}
	return strings.Join(warns, "") + out, nil
}

// namedForHook refuses a worker's hook when nova-config does not name the
// row, judged as the tick judges a retire (steps.Retirable): only on a
// roster read that is ok and names someone. The run would retire the row
// on its next tick, and a live worker hooks again on every pass (worker
// pass.go rehook_internal), so the hook waits for nova-config instead; it
// succeeds once nova-config names the row (tla/RowAlive.tla RehookDue). A
// failed or empty read refuses nothing: a fault never keeps a row out.
func (e *Engine) namedForHook(ctx context.Context, name string) error {
	if e.Roster == nil {
		return nil
	}
	ro, err := e.Roster.ReadRosterAt(ctx, 1) // the width cap moves no name in or out of the roster
	if err != nil || ro.Empty() || ro.Names(name) {
		return nil
	}
	return refuse(name+" is not in nova-config; the run retires a row nova-config does not name", "nova-config machine add "+name+" (a machine) or nova-config friend add "+name+" (a friend), then hook again")
}

// originsReadable is hook's look at the stream origins finish and read
// will reach (intent rule 34), all read at once: one WARN line for each it
// could not read from this process, and the hook goes on. A stream whose
// origin is gone, or that this process has no credential for, never keeps
// a row out (nova-stella, 2026-12-11: its repository deleted, no hook as
// coordinator could succeed, so no one could hold or repoint it; and one
// dead stream would keep every worker off the live ones). Its cards are
// refused where they need it (take reads a work card's branch at origin).
// A held stream deals nothing, so its origin is not read; nor, for a
// worker, is the origin of a stream whose forge needs a credential this
// process does not hold (store.Workable: GH_GATE_TOKEN for github): it is
// dealt none of them (store.WorksForge), and one line says so. No forge
// token is asked of a row: the run does the forge work.
func (e *Engine) originsReadable(ctx context.Context, snap store.Snapshot, role string) []string {
	var warns, skipped []string
	ss := slices.DeleteFunc(streamsInOrder(snap), func(s store.Stream) bool {
		if s.Held {
			return true
		}
		if role == "worker" && !store.Workable(s.Forge, e.getenv) {
			skipped = append(skipped, s.Name)
			return true
		}
		return false
	})
	if len(skipped) > 0 {
		warns = append(warns, fmt.Sprintf("WARN %s is not in this process's environment: this worker is dealt no card of stream(s) %s (forge github), and works the rest\n",
			store.GitHubCredentialEnv, strings.Join(skipped, ", ")))
	}
	errs := make([]error, len(ss))
	var wg sync.WaitGroup
	for i, s := range ss {
		wg.Go(func() { _, errs[i] = e.baseTip(ctx, s, "hook again") })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			f := classify(err)
			warns = append(warns, fmt.Sprintf("WARN finish and read could not reach stream %s from this process: %s; its cards cannot finish until it can: to stop dealing it, nova-sprint hold %s --reason <why>; to repoint it, nova-sprint stream set %s --repo <url>\n",
				ss[i].Name, f.What, ss[i].Name, ss[i].Name))
		}
	}
	return warns
}

// hookAs records name's bus session and role on snap and prints the sprint's
// commit identity (the two git config lines) and the command that prints
// the role's playbook: the hook verb's, and up's and restore's for their
// coordinator. A row whose recorded bus session is the live one is already
// hooked in: it goes on (next), it never unhooks. One whose bus hook was
// started since is hooked again in place, in the role it has,
// the write naming the session it replaces: nothing is unhooked, so the row
// keeps its state, its hold and its hand, and a coordinator its seat (a
// session back from a wrap-around loses nothing; tla/Hook.tla, HandKept).
// A hooked row changes role only through unhook, on the live bus session or
// an earlier one: a hook in another role is refused, so no hook empties the
// seat without the run's notice or takes it with a worker's hand
// (tla/Hook.tla, RoleKept).
func (e *Engine) hookAs(ctx context.Context, snap store.Snapshot, name, r string) (string, error) {
	live, err := e.busSession(ctx, name)
	if err != nil {
		return "", err
	}
	row := snap.Rows[name]
	if row.Session == live && row.Role == r {
		return "", refuse(name+" is already hooked in as "+row.Role, "nova-sprint next --as "+name)
	}
	if c := coordinatorOf(snap); r == "coordinator" && c != "" && c != name {
		return "", refuse("the sprint's coordinator is "+c, "ask "+c+" to run nova-sprint unhook --as "+c+" first; only when the operator says so, take the seat: "+takeOverCommand(name))
	}
	if row.Session != "" && row.Role != r {
		keep := "nova-sprint hook --as " + name + " --role " + row.Role
		if row.Session == live {
			keep = "nova-sprint next --as " + name
		}
		return "", changeRole(name, row, "to stay "+row.Role+": "+keep+"; to change role: ", "nova-sprint hook --as "+name+" --role "+r)
	}
	op := e.newOp("hook", name, snap, live, r)
	op.Writes = []store.Write{store.PutRow{Name: name, Session: live, Role: r, Replaces: row.Session}}
	if r == "coordinator" { // one coordinator: no other hook may land between the read and this op
		op.Expect = []store.Expect{store.UnchangedSince{Seq: snap.Seq, Hooks: true}}
	}
	if _, err := e.commit(ctx, op, "nova-sprint hook --as "+name+" --role "+r+" again"); err != nil {
		return "", err
	}
	return done("nova-sprint next --as "+name, fmt.Sprintf("HOOKED %s role=%s", name, r), identityLines(snap), playbookLine(r)), nil
}

// takeOver is up --take-over --reason (Glenn, 2026-11-10: "Add takeover to
// up"): name takes the coordinator's seat without the old coordinator
// acting, whether it is gone or still on the bus (a seat handed over in
// conversation needs nothing from the old coordinator). In one op, logged under kind
// take-over with the reason as its note: the old coordinator's hook cleared
// as unhook clears it, its hand returned to the queue in the same op, and
// name hooked in as coordinator; the run's pusher tells the old coordinator
// (run.EventNotices). With no coordinator at all, this is the plain hook.
func (e *Engine) takeOver(ctx context.Context, snap store.Snapshot, name, reason string) (string, error) {
	old := coordinatorOf(snap)
	if old == "" || old == name { // name's own seat, its bus hook started since: the plain hook replaces it in place
		return e.hookAs(ctx, snap, name, "coordinator")
	}
	if row := snap.Rows[name]; row.Session != "" { // a worker (the seat is old's): taking the seat changes its role
		return "", changeRole(name, row, "", takeOverCommand(name))
	}
	session, err := e.busSession(ctx, name)
	if err != nil {
		return "", err
	}
	hand, line := handBack(snap, old, "unhooked by a take-over")
	op := e.newOp("take-over", name, snap, old, session, reason)
	op.Note = "took over from " + old + ": " + oneLine(reason)
	op.Expect = append([]store.Expect{store.UnchangedSince{Seq: snap.Seq, Hooks: true}}, hand.Expect...) // one coordinator: no other hook may land between the read and this op
	op.Writes = append([]store.Write{store.PutRow{Name: old}, store.PutRow{Name: name, Session: session, Role: "coordinator"}}, hand.Writes...)
	if _, err := e.commit(ctx, op, takeOverCommand(name)+" again"); err != nil {
		return "", err
	}
	return done("nova-sprint next --as "+name, "TOOK OVER from "+old+": "+oneLine(reason)+line, fmt.Sprintf("HOOKED %s role=coordinator", name), identityLines(snap), playbookLine("coordinator")), nil
}

// changeRole refuses a hook in another role than name's row has: the role
// changes only through unhook, which returns the hand (and frees a
// coordinator's seat, with the run's notice). before says how to stay in
// the role, first, when there is a way: a session that asked for the wrong
// role must not be led to unhook.
func changeRole(name string, row store.Row, before, then string) *Fail {
	return refuse(name+" is hooked in as "+row.Role+"; unhook first to change role", before+"nova-sprint unhook --as "+name+" (it returns your hand), then "+then)
}

// takeOverCommand is how name takes the coordinator's seat.
func takeOverCommand(name string) string {
	return `nova-sprint up --as ` + name + ` --take-over --reason "<why>"`
}

// playbookLine is where role's playbook is: read it once, not on every hook.
func playbookLine(role string) string {
	return "playbook: nova-sprint help playbook " + role + " (read it once; every output names its next command)"
}

// runUnhook is `unhook`: one's own hook needs the name on the bus (a
// worker's restart starts with it); another row's is the coordinator's.
// It reads the row's hand, never every card (a far bench pays for every
// byte), then each card's producer and siblings, as the withdraw reads them.
func runUnhook(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	target := in.arg(0)
	if target == "" || target == in.actor {
		if err := e.onBus(ctx, in.actor); err != nil {
			return "", err
		}
		snap, err := e.read(ctx, store.Scope{Holder: in.actor})
		if err == nil {
			snap, err = e.handSnap(ctx, snap, in.actor)
		}
		if err != nil {
			return "", err
		}
		return e.unhook(ctx, snap, in.actor, in.actor)
	}
	snap, err := e.hooked(ctx, in, roleCoordinator, store.Scope{Holder: target})
	if err == nil {
		snap, err = e.handSnap(ctx, snap, target)
	}
	if err != nil {
		return "", err
	}
	return e.unhook(ctx, snap, target, in.actor)
}

// handSnap is snap read again with row's hand and each card's producer and
// siblings; snap itself when the hand is empty.
func (e *Engine) handSnap(ctx context.Context, snap store.Snapshot, row string) (store.Snapshot, error) {
	var ids []string
	for id, c := range snap.Cards {
		if c.Holder == row && live(c) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return snap, nil
	}
	slices.Sort(ids)
	return e.read(ctx, store.Scope{IDs: ids, Holder: row})
}

func (e *Engine) unhook(ctx context.Context, snap store.Snapshot, target, actor string) (string, error) {
	if snap.Rows[target].Session == "" && target == actor { // a restart's unhook: already true
		return done("nova-sprint hook --as "+target+" --role worker", target+" is not hooked in; nothing to unhook"), nil
	}
	if snap.Rows[target].Session == "" {
		return "", refuse(target+" is not hooked in", "nova-sprint show "+target)
	}
	hand, line := handBack(snap, target, "unhooked")
	op := e.newOp("unhook", actor, snap, target)
	op.Expect = append([]store.Expect{store.RowGen{Row: target, Gen: snap.Rows[target].Gen}}, hand.Expect...)
	op.Writes = append([]store.Write{store.PutRow{Name: target}}, hand.Writes...)
	if _, err := e.commit(ctx, op, "nova-sprint show "+target); err != nil {
		return "", err
	}
	return done("nova-sprint hook --as "+target+" --role worker", "UNHOOKED "+target+line), nil
}

// handBack is the plan returning row's whole hand to the queue, each card
// released with its branch and head kept, for the op that unhooks the row
// (Glenn, 2026-11-10: "The cards should be redistributed when anybody goes
// to held or down automatically"), and the receipt's words for it; empty
// for an empty hand. A card the card machine refuses to withdraw never
// blocks the unhook (the escape hatch): it is named, and the run's next
// tick returns it or names its refusal as an engine judgement.
func handBack(snap store.Snapshot, row, why string) (card.Plan, string) {
	var plans []card.Plan
	var back, kept []store.Card
	for _, id := range slices.Sorted(maps.Keys(snap.Cards)) {
		c := snap.Cards[id]
		if c.Holder != row || !live(c) {
			continue
		}
		if p, err := withdraw(snap, []store.Card{c}, card.Returned(row, why)); err == nil {
			plans, back = append(plans, p), append(back, c)
		} else {
			kept = append(kept, c)
		}
	}
	plan, refused := card.Merge(plans...)
	if refused != nil { // the cards conflict in one op: the run's next tick returns them
		plan, kept, back = card.Plan{}, append(kept, back...), nil
	}
	line := ""
	if len(back) > 0 {
		line += "; its hand returned to the queue, branches and heads kept: " + idList(back)
	}
	if len(kept) > 0 {
		line += "; returned by the run's next tick: " + idList(kept)
	}
	return plan, line
}

// runWake is `wake`, nova-bus hook's --exec (Stella's and Johnny's ask,
// 2026-11-07): the hook takes, the friend works. Each deal line of a
// message from sprint that names this row is taken here, before the session
// wakes, and replaced by take's own output (TAKEN with the brief, or the
// refusal); every other line, and every other message, passes unchanged.
// It never fails a message: nova-bus would end the hook on a non-zero exit,
// and it answers within wakeBudget: nova-bus ends the hook on an --exec cut
// off by its limit too. A take that would start after the budget, or was cut
// off by it, leaves its line as the sprint wrote it, for the session to run.
func runWake(e *Engine, ctx context.Context, in *input, _ store.Snapshot) (string, error) {
	if in.actor == "" {
		return "", misuse("wake", "pass --as <you>")
	}
	raw, err := io.ReadAll(e.Stdin)
	if err != nil {
		return "", RefusalOr(err, broken("stdin unreadable ("+clip(err.Error())+")", "nova-bus help hook"))
	}
	line := strings.TrimSuffix(string(raw), "\n")
	f := strings.SplitN(line, "\t", 5)
	if len(f) != 5 || f[1] != "sprint" {
		return line + "\n", nil
	}
	body := strings.Split(busUnescape.Replace(f[4]), "\n")
	end := e.Now().Add(wakeBudget)
	for i, l := range body {
		ref, epoch, ok := takeLine(l, in.actor)
		if !ok {
			continue
		}
		left := end.Sub(e.Now())
		if left <= 0 {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, left)
		out := e.Execute(tctx, []string{"take", ref, "--epoch", epoch, "--as", in.actor}).Output
		cut := tctx.Err() != nil
		cancel()
		if !cut {
			body[i] = strings.TrimSuffix(out, "\n")
		}
	}
	f[4] = busEscape.Replace(strings.Join(body, "\n"))
	return strings.Join(f, "\t") + "\n", nil
}

// wakeBudget is how long wake spends on takes: nova-bus hook cuts an --exec
// off at 8 s (cmd/nova-bus/README.md in nova-tools). 5 s is a guess,
// unmeasured: 3 s left for starting this process, the --exec wrapper and the
// reply.
const wakeBudget = 5 * time.Second

// takeLine is the take a sprint line tells row to run ("run nova-sprint
// take <ref> --epoch <e> --as <row>" in a DEAL, "run: nova-sprint take <ref>
// --as <row> --epoch <e>" in a NUDGE, either flag order): its ref and epoch.
func takeLine(l, row string) (ref, epoch string, ok bool) {
	_, cmd, found := strings.Cut(l, "nova-sprint take ")
	w := strings.Fields(cmd)
	if !found || len(w) < 5 {
		return "", "", false
	}
	flags := map[string]string{w[1]: w[2], w[3]: w[4]}
	if flags["--as"] != row || flags["--epoch"] == "" {
		return "", "", false
	}
	return w[0], flags["--epoch"], true
}

// nova-bus's line escapes, both ways.
var (
	busEscape   = strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	busUnescape = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r", `\t`, "\t")
)
