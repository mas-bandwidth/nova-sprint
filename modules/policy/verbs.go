package policy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/roster"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// The verbs' logic (docs/LAYER-5-POLICY.md, "The verbs"), called by layer
// 6's verbs: checked before stored, stored before active, every change an
// event through the store's policy writes. A refusal is a *Refusal in the
// CORRECT-USE form; any other error is the store's.

// Caller is who runs a verb and the op it may write. Coordinator is layer
// 6's answer for Actor (the rows nova-config names).
type Caller struct {
	Actor       string
	Coordinator bool
	OpID        string
	At          time.Time
}

// Refusal is a verb's refusal: SPRINT REFUSED policy <verb>: <what>: <fix>.
type Refusal struct{ Verb, What, Fix string }

func (r *Refusal) Error() string {
	return "SPRINT REFUSED policy " + r.Verb + ": " + r.What + ": " + r.Fix
}

// Result is what a verb that writes did, and the next command.
type Result struct {
	Version   int
	Changes   int  // activate: the answers that change on the current snapshot
	Activated bool // set: none was active, so the version stored is active (defect 53)
	Next      string
}

// Up stores the built-in default as the next version and activates it, in
// one op fenced on no version stored since the snapshot, when no version is active; otherwise
// it changes nothing. A data row stored first (stream data) is only counted
// (Emma's probe: up once left no active version after one).
func Up(ctx context.Context, st store.Store, c Caller) (Result, error) {
	snap, err := st.Snapshot(ctx)
	if err != nil || snap.Policy > 0 {
		return Result{Version: snap.Policy, Next: "nova-sprint policy show"}, err
	}
	all, err := versions(ctx, st)
	if err != nil {
		return Result{}, err
	}
	v := len(all) + 1
	op := store.Op{ID: c.OpID, Epoch: snap.Epoch, Actor: c.Actor, Kind: "policy-set", At: c.At, Note: "up: the built-in default",
		Expect: []store.Expect{store.UnchangedSince{Seq: snap.Seq, Policies: true}},
		Writes: []store.Write{store.PutPolicy{Kind: "script", Name: "default.star", Body: defaultBody}, store.SetActivePolicy{Version: v}}}
	_, err = apply(ctx, st, op, snap.Seq, "up")
	return Result{Version: v, Next: "nova-sprint policy show"}, err
}

// Set compiles the file, checks its names and arity, runs it on the current
// snapshot read with ro, and stores it as the next version, not active
// (tla/Policy.tla Set), in an op fenced on the policies and judgements of
// the snapshot (fenced): a set that
// lands first (the same file from another shell) refuses this one, as
// "already stored" when it stored this body (rowan2's probe). When no
// version is active the same op activates it (defect 53: a fresh store took
// a policy only from up, and the run deals nothing without one) and answers
// the built-in's open policy judgements, as Activate does.
func Set(ctx context.Context, st store.Store, ro roster.Roster, e *Engine, c Caller, path, reason string) (Result, error) {
	if r := coordinator("set", c, reason); r != nil {
		return Result{}, r
	}
	name, body, r := readFile("set", path)
	if r == nil {
		r = unstorable("set", field{"the file's name", name, true}, field{"the file", body, false})
	}
	if r != nil {
		return Result{}, r
	}
	snap, err := st.Snapshot(ctx)
	if err != nil {
		return Result{}, err
	}
	if err := sameBody(ctx, st, body, "has this body"); err != nil {
		return Result{}, err
	}
	if _, fs := e.runFile(name, body, snap, ro); len(fs) > 0 {
		return Result{}, &Refusal{"set", fs[0].Error(), "nova-sprint policy check " + path}
	}
	writes, err := setWrites(ctx, st, snap, store.PutPolicy{Kind: "script", Name: name, Body: body}, reason)
	if err != nil {
		return Result{}, err
	}
	op := store.Op{ID: c.OpID, Epoch: snap.Epoch, Actor: c.Actor, Kind: "policy-set", At: c.At, Note: reason,
		Expect: []store.Expect{fenced(snap, snap.Policy == 0)}, Writes: writes}
	after, err := apply(ctx, st, op, snap.Seq, "set")
	for v := range after.Policies { // the one version the op stored
		if snap.Policy == 0 {
			return Result{Version: v, Activated: true, Next: "nova-sprint next"}, nil
		}
		return Result{Version: v, Next: fmt.Sprintf("nova-sprint policy check v%d", v)}, nil
	}
	if serr := sameBody(ctx, st, body, "already stores this body"); serr != nil {
		return Result{}, serr
	}
	return Result{}, err
}

// setWrites is a set's writes: the version stored, and when none is active
// its activation (the next version's number, as Up numbers it) with the
// built-in's open policy judgements answered.
func setWrites(ctx context.Context, st store.Store, snap store.Snapshot, put store.PutPolicy, reason string) ([]store.Write, error) {
	writes := []store.Write{put}
	if snap.Policy != 0 {
		return writes, nil
	}
	all, err := versions(ctx, st)
	if err != nil {
		return nil, err
	}
	v := len(all) + 1
	writes = append(writes, store.SetActivePolicy{Version: v})
	for _, id := range OpenJudgements(snap, 0) {
		writes = append(writes, store.AnswerJudgement{ID: id, Answer: fmt.Sprintf("v%d set and activated: %s", v, reason)})
	}
	return writes, nil
}

// sameBody is the refusal of body when a stored script version has it (a
// data row is never named: activate refuses it; cold read 3's probe), or
// the store's error.
func sameBody(ctx context.Context, st store.Store, body, what string) error {
	all, err := versions(ctx, st)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(all, func(v store.PolicyVersion) bool { return v.Kind == "script" && v.Body == body }); i >= 0 {
		return &Refusal{"set", fmt.Sprintf("v%d %s", all[i].Version, what), fmt.Sprintf("nova-sprint policy activate %d", all[i].Version)}
	}
	return nil
}

// field is one string a verb puts in an op: a name (an id or a name, at
// most store.MaxName bytes) or text.
type field struct {
	what, value string
	name        bool
}

// unstorable refuses, before any op is built, a string the store would
// refuse as invalid: text that is not valid UTF-8 or holds a NUL byte, a
// name over store.MaxName bytes (rowan2's probes: the verb's refusal names
// the field, never the store's ErrInvalid).
func unstorable(verb string, fs ...field) *Refusal {
	for _, f := range fs {
		switch {
		case !utf8.ValidString(f.value):
			return &Refusal{verb, f.what + " is not valid UTF-8", "give " + f.what + " in UTF-8"}
		case strings.IndexByte(f.value, 0) >= 0:
			return &Refusal{verb, f.what + " holds a NUL byte", "remove the NUL byte from " + f.what}
		case f.name && len(f.value) > store.MaxName:
			return &Refusal{verb, fmt.Sprintf("%s is over %d bytes", f.what, store.MaxName), fmt.Sprintf("give %s of at most %d bytes", f.what, store.MaxName)}
		}
	}
	return nil
}

// Activate re-runs check on the current snapshot (read with ro), then in
// one op fenced on that snapshot's policies and judgements (fenced; the
// model's one step) moves the
// active flag to v and answers the open policy judgements of the old
// version, of v (v now runs clean) and of the built-in (policy:v0: any
// clean activation answers it). It writes no card (tla/Policy.tla
// Activate, ActivateMovesNoCard).
func Activate(ctx context.Context, st store.Store, ro roster.Roster, e *Engine, c Caller, v int, reason string) (Result, error) {
	no := func(what, fix string) (Result, error) { return Result{}, &Refusal{"activate", what, fix} }
	if r := coordinator("activate", c, reason); r != nil {
		return Result{}, r
	}
	pv, err := script(ctx, st, "activate", v)
	if err != nil {
		return Result{}, err
	}
	if pv.Active {
		return no(fmt.Sprintf("policy version %d is already active", v), "nova-sprint policy show")
	}
	snap, err := st.Snapshot(ctx)
	if err != nil {
		return Result{}, err
	}
	rep, err := check(ctx, st, ro, e, snap, pv)
	if err != nil {
		return Result{}, err
	}
	if len(rep.Refusals) > 0 {
		return no(strings.Join(rep.Refusals, "; "), "nova-sprint policy check "+strconv.Itoa(v))
	}
	writes := []store.Write{store.SetActivePolicy{Version: v}}
	open := slices.Concat(OpenJudgements(snap, snap.Policy), OpenJudgements(snap, v), OpenJudgements(snap, 0))
	slices.Sort(open)
	for _, id := range slices.Compact(open) {
		writes = append(writes, store.AnswerJudgement{ID: id, Answer: fmt.Sprintf("v%d activated: %s", v, reason)})
	}
	op := store.Op{ID: c.OpID, Epoch: snap.Epoch, Actor: c.Actor, Kind: "policy-activate", At: c.At, Note: reason,
		Expect: []store.Expect{fenced(snap, true)}, Writes: writes}
	_, err = apply(ctx, st, op, snap.Seq, "activate")
	return Result{Version: v, Changes: len(rep.Changes), Next: "nova-sprint next"}, err
}

// fenced is set's and activate's fence: no version stored or activated
// since snap (the next number and the active version they read), and when
// the op answers the open judgements it read (activate; set when none is
// active), no judgement opened or answered since. Never the seq: every
// worker's beat moves it, and a tick that opens a judgement does not touch
// a set that answers none. The check is of snap; the snapshot moving
// between the check and the op is Policy.tla's Drift after Activate, which
// may break any version at any step.
func fenced(snap store.Snapshot, answers bool) store.Expect {
	return store.UnchangedSince{Seq: snap.Seq, Policies: true, Judgements: answers}
}

// coordinator refuses a caller who is not the coordinator, a blank reason,
// and a caller or reason the store would refuse (unstorable).
func coordinator(verb string, c Caller, reason string) *Refusal {
	switch {
	case !c.Coordinator:
		return &Refusal{verb, "policy is the coordinator's", "ask over the bus: nova-bus send --as " + c.Actor + " --to <coordinator>"}
	case strings.TrimSpace(reason) == "":
		return &Refusal{verb, "no reason given", "nova-sprint policy " + verb + " ... --reason <why>"}
	}
	return unstorable(verb, field{"the actor", c.Actor, true}, field{"the op id", c.OpID, true}, field{"the reason", reason, false})
}

// FirstPolicyFix is the command that makes the first policy active on any
// store, one up did not make included: the built-in written out, then set
// (the first set is also the activation).
const FirstPolicyFix = `nova-sprint policy show default --as <coordinator> > policy.star && nova-sprint policy set policy.star --as <coordinator> --reason "the first policy"`

func upFirst(verb string, err error) error {
	if err != nil {
		return err
	}
	return &Refusal{verb, "no policy is active", FirstPolicyFix}
}

// readFile reads a policy file of at most MaxBody bytes, reading no more
// than one byte past it; its name is the base name.
func readFile(verb, path string) (string, string, *Refusal) {
	f, err := os.Open(path)
	var b []byte
	if err == nil {
		b, err = io.ReadAll(io.LimitReader(f, MaxBody+1))
		_ = f.Close() // ignored: read-only, and everything needed is read
	}
	switch {
	case err != nil:
		return "", "", &Refusal{verb, "cannot read " + path + ": " + err.Error(), "name a readable file"}
	case len(b) > MaxBody:
		return "", "", &Refusal{verb, fmt.Sprintf("%s is over %d bytes", path, MaxBody), "make the file smaller"}
	}
	return filepath.Base(path), string(b), nil
}

// apply applies a verb's op planned on the read at seq read: the touched
// rows after it, or the store's refusal as the verb's (Refused).
func apply(ctx context.Context, st store.Store, op store.Op, read int64, verb string) (*store.State, error) {
	r, err := st.Apply(ctx, op)
	switch {
	case err != nil:
		return &store.State{}, err
	case !r.Accepted:
		return &store.State{}, &Refused{&Refusal{verb, r.Reason, "nova-sprint policy show --list"}, read, r.Seq}
	}
	return r.After, nil
}

// Refused is a verb's op the store refused: Read is the seq of the read it
// was planned on, Seq the refused op's own event. Between reports another
// write landing between the two (a fence on what the verb read may be all
// that refused it); without one the op itself was refused.
type Refused struct {
	*Refusal
	Read, Seq int64
}

func (r *Refused) Unwrap() error { return r.Refusal }

// Between is a write by another landing between the op's read and its
// commit.
func (r *Refused) Between() bool { return r.Seq > r.Read+1 }

// Stored is how many versions the store holds.
func Stored(ctx context.Context, st store.Store) (int, error) {
	all, err := versions(ctx, st)
	return len(all), err
}

// version is stored version v, or the refusal naming the list.
func version(ctx context.Context, st store.Store, verb string, v int) (store.PolicyVersion, error) {
	pv, err := st.Policy(ctx, v)
	if errors.Is(err, store.ErrNotFound) || v < 0 {
		return pv, &Refusal{verb, fmt.Sprintf("policy version %d does not exist", v), "nova-sprint policy show --list"}
	}
	return pv, err
}

// script is stored version v of kind script: a data row (stream data) is
// refused by every verb that runs a version (activate, check, catalog).
func script(ctx context.Context, st store.Store, verb string, v int) (store.PolicyVersion, error) {
	pv, err := version(ctx, st, verb, v)
	if err == nil && pv.Kind != "script" {
		err = &Refusal{verb, fmt.Sprintf("v%d is of kind %s, which policy does not run", v, pv.Kind), "name a script version: nova-sprint policy show --list"}
	}
	return pv, err
}

// versions are every stored version, oldest first: versions are numbered
// from 1 without gaps and never deleted.
func versions(ctx context.Context, st store.Store) ([]store.PolicyVersion, error) {
	var out []store.PolicyVersion
	for v := 1; ; v++ {
		pv, err := st.Policy(ctx, v)
		if errors.Is(err, store.ErrNotFound) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pv)
	}
}

// LoadVersions are the active version and the one active before it in snap
// (the previous from the log's last activation up to snap's seq; PrevOf),
// with Seq snap's seq: a tick answers with the snapshot its versions were
// read at, or AnswerContext refuses it (cold read 3's probe).
func LoadVersions(ctx context.Context, st store.Store, snap store.Snapshot) (Versions, error) {
	vs := Versions{Seq: snap.Seq}
	if snap.Policy == 0 {
		return vs, nil
	}
	active, err := st.Policy(ctx, snap.Policy)
	if err != nil {
		return vs, err
	}
	vs.Active = &active
	prev := 0
	err = walk(ctx, st, snap.Seq, func(e store.Event) {
		if p, ok := PrevOf(e); ok {
			prev = p
		}
	})
	if err != nil || prev == 0 {
		return vs, err
	}
	p, err := st.Policy(ctx, prev)
	vs.Prev = &p
	return vs, err
}

// PrevOf is, for an accepted event that changed the active version, the
// version active before it; layer 6 calls it as it folds events.
func PrevOf(e store.Event) (int, bool) {
	if !e.Accepted || e.Before == nil || e.After == nil {
		return 0, false
	}
	for v, p := range e.Before.Policies {
		if p.Active && !e.After.Policies[v].Active {
			return v, true
		}
	}
	return 0, false
}

// walk calls fn on every event in seq order up to seq to (a snapshot's,
// so what it folds is what the snapshot holds: Emma's probe), or every
// event when to is 0.
func walk(ctx context.Context, st store.Store, to int64, fn func(store.Event)) error {
	for after := int64(0); ; {
		es, err := st.Events(ctx, after, store.MaxEvents)
		if err != nil || len(es) == 0 {
			return err
		}
		for _, e := range es {
			if to > 0 && e.Seq > to {
				return nil
			}
			fn(e)
		}
		after = es[len(es)-1].Seq
	}
}
