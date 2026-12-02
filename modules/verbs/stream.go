package verbs

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/modules/edge/worker"
	"github.com/mas-bandwidth/nova-sprint/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// forges are the forges the verb takes: none, or github. The store keeps
// an open string; an empty forge is no PR and no CI, landed by hand.
var forges = []string{"", "github"}

// runStreamAdd is `stream add`: a stream, its repository and base branch
// (checked at origin), its landing mode and forge, as store state.
func runStreamAdd(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	name, repo, base := in.arg(0), in.str("repo"), orWord(in.str("base"), "main")
	mode, forge, err := streamSettings(in, store.StreamAuto, "")
	if err != nil {
		return "", err
	}
	land, err := streamLand(in, store.StreamLandMain)
	if err != nil {
		return "", err
	}
	gates, err := streamGates(in, name, nil)
	if err != nil {
		return "", err
	}
	trial, err := streamIsolation(in, store.Stream{Name: name})
	if err != nil {
		return "", err
	}
	if mode, err = trialMode(in, trial, mode); err != nil {
		return "", err
	}
	if trial.Isolation == store.StreamTrial && land == store.StreamLandBase {
		return "", misuse(in.verb, "a trial stream lands nothing: --land base is for a stream that lands; leave it main")
	}
	switch {
	case !validName(name):
		return "", misuse("stream add", "a stream's name is 1 to 128 of a-z A-Z 0-9 . _ -")
	case repo == "":
		return "", misuse("stream add", "stream add names its repository: --repo <org/repo>")
	}
	if _, ok := snap.Streams[name]; ok {
		return "", refuse("stream "+name+" exists", "nova-sprint stream set "+name+" --mode <m> --forge <f>, or nova-sprint show "+name)
	}
	tip, err := e.admitStream(ctx, store.Stream{Name: name, Repo: repo, Base: base, Forge: forge}, "add the stream again")
	if err != nil {
		return "", err
	}
	redLine := e.baseRedLine(ctx, store.Stream{Name: name, Repo: repo, Base: base, Forge: forge}, tip)
	if err := e.ensureGroup(ctx, store.Stream{Name: name, Repo: repo, Base: base, Mode: mode, Forge: forge}); err != nil {
		return "", err
	}
	// The admission reads the forge for seconds while a running sprint's
	// ticks move the store: the op is planned on a snapshot read after it
	// and fenced on the streams it read (the name absent, the next pos) and
	// the hooks (the caller the coordinator), never on the seq, which every
	// worker's beat moves. Another stream or another row's hook written
	// between is not its own: it reads again, the pos again (fenced).
	if snap, err = e.snapshot(ctx); err != nil {
		return "", err
	}
	if _, ok := snap.Streams[name]; ok {
		return "", refuse("stream "+name+" exists", "nova-sprint show "+name)
	}
	plan := func(s store.Snapshot) (store.Op, error) {
		pos := 0
		for _, st := range s.Streams {
			pos = max(pos, st.Pos+1)
		}
		op := e.newOp("stream-add", in.actor, s, name)
		op.Expect = []store.Expect{store.UnchangedSince{Seq: s.Seq, Streams: true, Hooks: true}} // and the caller still the coordinator it was read as
		op.Writes = []store.Write{store.PutStream{Name: name, Repo: repo, Base: base, Pos: pos, Mode: mode, Forge: forge}}
		if len(gates) > 0 {
			op.Writes = append(op.Writes, store.SetStreamGates{Stream: name, Gates: gates})
		}
		if land != store.StreamLandMain {
			op.Writes = append(op.Writes, store.SetStreamLand{Stream: name, Land: land})
		}
		if trial.Isolation != "" {
			op.Writes = append(op.Writes, trial)
		}
		return op, nil
	}
	added := func(_, now store.Snapshot) string {
		if _, ok := now.Streams[name]; ok {
			return "stream " + name + " was added since this verb read it"
		}
		return ""
	}
	r, _, err := e.fenced(ctx, snap, "nova-sprint show "+name, owns(hookChange(in.actor), added), plan)
	if err != nil {
		return "", err
	}
	lines := []string{fmt.Sprintf("STREAM %s repo=%s base=%s mode=%s forge=%s%s applied at seq %d", name, repo, base, mode, orWord(forge, "none"), landField(land), r.Seq)}
	if len(gates) > 0 {
		lines = append(append(lines, gateLines(gates)...), e.gatelessWarn(ctx, snap, store.Stream{Name: name, Gates: gates})...)
	}
	if trial.Isolation != "" {
		lines = append(lines, isolationLine(trial))
	}
	if redLine != "" {
		lines = append(lines, redLine)
	}
	if what, fix := e.agreementWarning(ctx, snap, store.Stream{Name: name, Repo: repo, Base: base, Forge: forge}); what != "" {
		lines = append(lines, "WARN "+oneLine(what)+": "+oneLine(fix))
	}
	return done("nova-sprint add --stream "+name+" --brief-file <f>", lines...), nil
}

// baseTip is the stream's base branch tip at origin, read through the git
// edge at the stream's clone address (git.CloneURL); again is what to do
// after the fix. A repository git cannot address, cannot read, or without
// the base is a refusal naming its fix.
func (e *Engine) baseTip(ctx context.Context, s store.Stream, again string) (string, error) {
	if e.Origin == nil {
		return "", broken("the git edge is not configured", "nova-sprint check")
	}
	url, err := git.CloneURL(s.Repo, s.Forge)
	if err != nil {
		return "", RefusalOr(err, refuse(err.Error(), "name the repository --repo <org>/<repo> with --forge github, or by its clone URL, then "+again))
	}
	sha, ok, err := e.Origin.Tip(ctx, url, s.Base)
	if err != nil {
		fix := "make " + url + " readable from this host (for GitHub: gh auth login on this host as an identity that can read it), then " + again
		if s.Forge == "" && git.IsOrgRepo(s.Repo) {
			fix = "an <org>/<repo> is cloned through its forge: give stream " + s.Name + " --forge github, then " + again
		}
		return "", RefusalOr(err, broken("git ls-remote of "+url+" failed ("+errText(err)+")", fix))
	}
	if !ok {
		return "", refuse("branch "+s.Base+" is not at "+s.Repo+"'s origin ("+url+")", "push it, or pass --base <branch>, then "+again)
	}
	return sha, nil
}

// runStreamSet is `stream set`: a stream's mode, forge, gates or base, one
// write each. A change of mode, forge or base is admitted again (its
// repository, base and group branch); the gates change nothing there. A
// base change is refused while cards merged onto the old base wait for
// their promotion to main (it looks for them on the stream's base); cards
// merging have their gate let go and the group built on the new base by
// the landing's next pass (edges.go land), and cards working finish their
// attempt on the old base, their heads landing onto the new one.
func runStreamSet(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	name := in.arg(0)
	s, ok := snap.Streams[name]
	if !ok {
		return "", refuse("no stream "+name, "nova-sprint stream add "+name+" --repo <org/repo>")
	}
	if !in.has("mode") && !in.has("forge") && !in.has("gate") && !in.has("base") && !in.has("land") && !isolationGiven(in) {
		return "", misuse("stream set", "stream set changes --mode, --forge, --gate, --base, --land, --isolation (with --referee, --referee-dir, --referee-base-red), or several")
	}
	land, err := streamLand(in, s.Land)
	if err != nil {
		return "", err
	}
	if err := promotionDue(snap, name, s.Land, land); err != nil {
		return "", err
	}
	oldBase, base := s.Base, orWord(in.str("base"), s.Base)
	var merging, working []string
	if base != oldBase {
		var based []string
		for _, id := range slices.Sorted(maps.Keys(snap.Cards)) {
			c := snap.Cards[id]
			_, onBase := store.BaseMerge(c.Reason)
			switch {
			case c.Stream != name || c.Kind != "producer":
			case c.State == "merging" && onBase:
				based = append(based, id)
			case c.State == "merging":
				merging = append(merging, id)
			case c.State == "working":
				working = append(working, id)
			}
		}
		switch {
		case len(based) > 0 && (s.Land == store.StreamLandBase || land == store.StreamLandBase):
			// a card recorded on the old base would be landed on the new one
			return "", refuse("stream "+name+" has cards recorded on "+oldBase+" ("+strings.Join(based, ", ")+")",
				"let the landing land them on "+oldBase+" (its next pass, or nova-sprint land <card> --reason \"<why>\"), then set the base again")
		case len(based) > 0:
			return "", refuse("stream "+name+" has cards merged onto "+oldBase+" that wait for their promotion to main ("+strings.Join(based, ", ")+")",
				"let the promotion land them on main (nova-sprint show "+name+"), then set the base again")
		}
	}
	mode, forge, err := streamSettings(in, s.Mode, s.Forge)
	if err != nil {
		return "", err
	}
	gates, err := streamGates(in, name, s.Gates)
	if err != nil {
		return "", err
	}
	trial, err := streamIsolation(in, s)
	if err != nil {
		return "", err
	}
	if mode, err = trialMode(in, trial, mode); err != nil {
		return "", err
	}
	if trial.Isolation == store.StreamTrial && land == store.StreamLandBase {
		return "", misuse(in.verb, "a trial stream lands nothing: --land base is for a stream that lands; leave it main")
	}
	var ws []store.Write
	if base != oldBase { // overwrites repo, base, pos, mode and forge; keeps held and gates
		ws = append(ws, store.PutStream{Name: name, Repo: s.Repo, Base: base, Pos: s.Pos, Mode: mode, Forge: forge})
	} else {
		if mode != orWord(s.Mode, store.StreamAuto) {
			ws = append(ws, store.SetStreamMode{Stream: name, Mode: mode})
		}
		if forge != s.Forge {
			ws = append(ws, store.SetStreamForge{Stream: name, Forge: forge})
		}
	}
	landing := len(ws) > 0
	if land != s.Land { // after a PutStream, which keeps the stream's land
		ws = append(ws, store.SetStreamLand{Stream: name, Land: land})
	}
	if !slices.Equal(gates, s.Gates) {
		ws = append(ws, store.SetStreamGates{Stream: name, Gates: gates})
	}
	if trial != isolationOf(s) {
		ws = append(ws, trial)
	}
	if len(ws) == 0 {
		return done(waitNext, append(append([]string{fmt.Sprintf("STREAM %s mode=%s forge=%s%s unchanged", name, mode, orWord(forge, "none"), landField(land))}, gateLines(gates)...), isolationLine(trial))...), nil
	}
	// the stream it makes is admitted as stream add admits one
	s.Mode, s.Forge, s.Base = mode, forge, base
	if landing {
		if _, err := e.admitStream(ctx, s, "set the stream again"); err != nil {
			return "", err
		}
		if err := e.ensureGroup(ctx, s); err != nil {
			return "", err
		}
	}
	// fenced on the streams (this one as read) and the hooks (the caller the
	// coordinator); another stream, this one's hold, or another row's hook
	// written between is not its own: it reads again (fenced)
	plan := func(cur store.Snapshot) (store.Op, error) {
		if err := promotionDue(cur, name, s.Land, land); err != nil {
			return store.Op{}, err
		}
		op := e.newOp("stream-set", in.actor, cur, name, mode, forge, gates, base, land, trial.Isolation, trial.Referee, trial.RefereeDir, trial.RefereeBaseRed)
		op.Expect = []store.Expect{store.UnchangedSince{Seq: cur.Seq, Streams: true, Hooks: true}} // and the caller still the coordinator it was read as
		if land != s.Land && land == store.StreamLandBase {
			// a card of the stream that goes on base after this read (a land
			// result) asks a promotion: the switch reads again
			for _, id := range slices.Sorted(maps.Keys(cur.Cards)) {
				if c := cur.Cards[id]; c.Kind == "producer" && c.Stream == name && c.State == "merging" {
					op.Expect = append(op.Expect, store.CardGen{Card: id, Gen: c.Gen})
				}
			}
		}
		op.Writes = ws
		return op, nil
	}
	r, _, err := e.fenced(ctx, snap, "nova-sprint show "+name, owns(hookChange(in.actor), streamChange(name)), plan)
	if err != nil {
		return "", err
	}
	line := fmt.Sprintf("STREAM %s mode=%s forge=%s%s applied at seq %d", name, mode, orWord(forge, "none"), landField(land), r.Seq)
	var moved []string
	if base != oldBase {
		line = fmt.Sprintf("STREAM %s base=%s (was %s) mode=%s forge=%s%s applied at seq %d", name, base, oldBase, mode, orWord(forge, "none"), landField(land), r.Seq)
		if len(merging) > 0 {
			moved = append(moved, "NOTE cards merging ("+strings.Join(merging, ", ")+"): the landing lets go of any gate built on "+oldBase+" and builds the group on "+base+" at its next pass")
		}
		if len(working) > 0 {
			moved = append(moved, "NOTE cards working ("+strings.Join(working, ", ")+"): each finishes its attempt on "+oldBase+" and its head lands onto "+base+"; cards taken from now on, and every retry, start from "+base)
		}
	}
	lines := append(append(append([]string{line}, moved...), gateLines(gates)...), e.gatelessWarn(ctx, snap, store.Stream{Name: name, Gates: gates})...)
	return done(waitNext, append(lines, isolationLine(trial))...), nil
}

// runStreamRemove is `stream remove`: a stream no card of the epoch names
// removed from the store (store.RemoveStream; Glenn, 2026-11-15, the empty
// rocketnet stream), so it shows nowhere (show, check, the board, the deal,
// the landing, policy's facts) until stream add puts it back. A card of any
// state names its stream for the epoch's record, so a stream with a card
// (landed, done and fail included) is refused, naming the count; there is
// no force. One op, fenced as stream set is; the plan reads the cards
// again on every try, and the store refuses a card added between the plan
// and the commit.
func runStreamRemove(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	name, reason := in.arg(0), in.str("reason")
	if reason == "" {
		return "", refuse("a stream remove needs its reason", "add --reason \"<why>\"")
	}
	if _, ok := snap.Streams[name]; !ok {
		return "", refuse("no stream "+name+" in the store (a removed stream is in no read)", "nova-sprint show")
	}
	if err := streamEmpty(snap, name); err != nil {
		return "", err
	}
	if in.has("dry-run") {
		return done(nextAfter(in), "STREAM "+name+" removed (dry run)"), nil
	}
	// fenced on the streams (this one as read) and the hooks (the caller the
	// coordinator); the cards are read again on every plan, and the store
	// refuses the removal while any card names the stream
	plan := func(cur store.Snapshot) (store.Op, error) {
		if err := streamEmpty(cur, name); err != nil {
			return store.Op{}, err
		}
		op := e.newOp("stream-remove", in.actor, cur, name, reason)
		op.Expect = []store.Expect{store.UnchangedSince{Seq: cur.Seq, Streams: true, Hooks: true}} // and the caller still the coordinator it was read as
		op.Writes, op.Note = []store.Write{store.RemoveStream{Stream: name}}, reason
		return op, nil
	}
	r, _, err := e.fenced(ctx, snap, "nova-sprint show "+name, owns(hookChange(in.actor), streamChange(name)), plan)
	if err != nil {
		return "", err
	}
	return done(nextAfter(in), fmt.Sprintf("STREAM %s removed at seq %d", name, r.Seq)), nil
}

// streamEmpty refuses stream name while any card of snap names it, in any
// state, naming how many and the first few.
func streamEmpty(snap store.Snapshot, name string) error {
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(snap.Cards)) {
		if snap.Cards[id].Stream == name {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	shown := strings.Join(ids[:min(len(ids), 5)], ", ")
	if len(ids) > 5 {
		shown += ", ..."
	}
	return refuse(fmt.Sprintf("stream %s has %d cards (%s); a stream is removed only when no card of the epoch names it, in any state (landed, done and fail included)", name, len(ids), shown),
		"keep the stream, or hold it so nothing more is dealt from it: nova-sprint hold "+name+" --reason \"<why>\"; its cards end with the epoch (nova-sprint help clear)")
}

// streamChange is stream name's own record changed: what stream set read
// and admitted (repository, base, mode, forge, land, gates), or the stream gone.
// Its hold and its position are not stream set's.
func streamChange(name string) func(was, now store.Snapshot) string {
	return func(was, now store.Snapshot) string {
		a, b := was.Streams[name], now.Streams[name]
		if _, ok := now.Streams[name]; !ok {
			return "stream " + name + " is gone since this verb read it"
		}
		if a.Repo != b.Repo || a.Base != b.Base || a.Mode != b.Mode || a.Forge != b.Forge || a.Land != b.Land || !slices.Equal(a.Gates, b.Gates) || isolationOf(a) != isolationOf(b) {
			return fmt.Sprintf("stream %s changed since this verb read it (repo=%s base=%s mode=%s forge=%s land=%s gates=%d, now repo=%s base=%s mode=%s forge=%s land=%s gates=%d)",
				name, a.Repo, a.Base, orWord(a.Mode, store.StreamAuto), orWord(a.Forge, "none"), landWord(a.Land), len(a.Gates), b.Repo, b.Base, orWord(b.Mode, store.StreamAuto), orWord(b.Forge, "none"), landWord(b.Land), len(b.Gates))
		}
		return ""
	}
}

// streamGates is --gate over the stream's own gates: each given one
// replaces the whole list, in order; `--gate none` alone clears it. Each
// is one command as a DONE-WHEN is (edge.ParseGate, the parser the bench
// worker runs), refused naming the gate and the fix as add refuses a bad
// DONE-WHEN.
func streamGates(in *input, stream string, gates []string) ([]string, error) {
	if !in.has("gate") {
		return gates, nil
	}
	given := in.list("gate")
	if slices.Equal(given, []string{"none"}) {
		return nil, nil
	}
	for _, g := range given {
		if g == "none" {
			return nil, misuse(in.verb, "--gate none clears the gates and is given alone")
		}
		if _, why := edge.ParseGate(g); why != "" {
			return nil, refuse("stream "+stream+": gate "+clip(g)+" is not one command: "+why, edge.GateFix+", then nova-sprint "+in.verb+" "+stream+" --gate <command> again")
		}
	}
	return slices.Clone(given), nil
}

// gatelessWarn is the WARN line stream add and stream set print when s has
// gates and hooked bench rows run a worker that does not run them
// (gatelessRows): their cards of s finish without them. Nothing is refused.
func (e *Engine) gatelessWarn(ctx context.Context, snap store.Snapshot, s store.Stream) []string {
	if len(s.Gates) == 0 {
		return nil
	}
	if what := gatelessLine(s, e.gatelessRows(ctx, snap)); what != "" {
		return []string{"WARN " + oneLine(what) + ": " + oneLine(gatelessFix)}
	}
	return nil
}

// gateLines are a stream's gates as stream add and stream set print them:
// one GATE line each, or GATES none.
func gateLines(gates []string) []string {
	if len(gates) == 0 {
		return []string{"GATES none"}
	}
	out := make([]string, 0, len(gates))
	for _, g := range gates {
		out = append(out, "GATE "+g)
	}
	return out
}

// promotionDue refuses switching stream name to land on its base (was ->
// land) while a promotion of its base to main is in flight or due for any
// of its cards (steps.PromotionDue): it would merge the base into main
// after the switch. The coordinator retries once it settles: the promotion
// lands them, or a land judgement on each stops it.
func promotionDue(snap store.Snapshot, name, was, land string) error {
	if land != store.StreamLandBase || was == store.StreamLandBase {
		return nil
	}
	due := steps.PromotionDue(snap, name)
	if len(due) == 0 {
		return nil
	}
	return refuse("stream "+name+" has a promotion to main in flight or due for "+strings.Join(due, ", "),
		"let it settle (it lands them on main, or opens a land judgement on each: nova-sprint show "+name+"), then set --land base again")
}

// streamLand is --land over the stream's own: main (stored as "") or base.
func streamLand(in *input, land string) (string, error) {
	if !in.has("land") {
		return land, nil
	}
	switch in.str("land") {
	case "main":
		return store.StreamLandMain, nil
	case store.StreamLandBase:
		return store.StreamLandBase, nil
	}
	return "", misuse(in.verb, "--land is main (landed when on the repository's default branch; the default) or base (landed when merged onto the stream's base, never promoted)")
}

// landWord is a stream's land as the verbs say it: main or base.
func landWord(land string) string { return orWord(land, "main") }

// landField is a stream's land in a STREAM line: nothing for main (the
// default, so the line reads as it did before --land), " land=base" else.
func landField(land string) string {
	if land == store.StreamLandMain {
		return ""
	}
	return " land=" + land
}

// streamSettings is --mode and --forge over the stream's own; `--forge
// none` clears the forge.
func streamSettings(in *input, mode, forge string) (string, string, error) {
	mode = orWord(in.str("mode"), orWord(mode, store.StreamAuto))
	if !slices.Contains(store.StreamModes, mode) {
		return "", "", misuse(in.verb, "--mode is one of "+strings.Join(store.StreamModes, " "))
	}
	if in.has("forge") {
		forge = in.str("forge")
	}
	if forge == "none" {
		forge = ""
	}
	if !slices.Contains(forges, forge) {
		return "", "", misuse(in.verb, "--forge is github, or none for no PR and no CI")
	}
	return mode, forge, nil
}

// isolationGiven: the verb names any of the trial setting's flags.
func isolationGiven(in *input) bool {
	return in.has("isolation") || in.has("referee") || in.has("referee-dir") || in.has("referee-base-red") || in.has("trial-read")
}

// isolationOf is stream s's trial setting as its one write.
func isolationOf(s store.Stream) store.SetStreamIsolation {
	return store.SetStreamIsolation{Stream: s.Name, Isolation: s.Isolation, Referee: s.Referee, RefereeDir: s.RefereeDir, RefereeBaseRed: s.RefereeBaseRed, TrialRead: s.TrialRead}
}

// streamIsolation is --isolation, --referee, --referee-dir and
// --referee-base-red over stream s's own trial setting (CARD-CONTRACT
// "Trial isolation"). --isolation is trial or none (none clears the
// referee too); --referee is one command as a DONE-WHEN is (edge.ParseGate),
// none clearing it with its directory; --referee-dir an absolute,
// clean path on every bench; --referee-base-red yes or no. A referee
// needs a trial stream and its directory; the store refuses the same.
func streamIsolation(in *input, s store.Stream) (store.SetStreamIsolation, error) {
	t := isolationOf(s)
	if in.has("isolation") {
		switch v := in.str("isolation"); v {
		case store.StreamTrial:
			t.Isolation = v
		case "none":
			t = store.SetStreamIsolation{Stream: s.Name} // the referee and the trial read list go with it
		default:
			return t, misuse(in.verb, "--isolation is trial, or none for the default (the attempt's wall reads the work clone)")
		}
	}
	if in.has("referee") {
		t.Referee = in.str("referee")
		if t.Referee == "none" {
			t.Referee, t.RefereeDir, t.RefereeBaseRed = "", "", false
		} else if _, why := edge.ParseGate(t.Referee); why != "" {
			return t, refuse("stream "+s.Name+": referee "+clip(t.Referee)+" is not one command: "+why, edge.GateFix+", then nova-sprint "+in.verb+" "+s.Name+" --referee <command> again")
		}
	}
	if in.has("referee-dir") {
		d := in.str("referee-dir")
		if !benchPaths(d) {
			return t, misuse(in.verb, "--referee-dir is the referee's directory on every bench: absolute, clean paths or ~/ paths (the bench worker's home), ':'-separated, the first that exists on a bench used, e.g. "+DefaultRefereeDir)
		}
		if root := systemRootOf(d); root != "" {
			return t, refuse("--referee-dir "+d+" lies under "+root+", a root every trial wall reads (nova-sandbox's minimal roots), so every trial attempt would read the referee", "deploy the referee in the bench worker's home: --referee-dir "+DefaultRefereeDir)
		}
		t.RefereeDir = d
	} else if t.Referee != "" && t.RefereeDir == "" {
		t.RefereeDir = DefaultRefereeDir
	}
	if in.has("trial-read") {
		d := in.str("trial-read")
		if d == "none" {
			d = ""
		} else if !benchPaths(d) {
			return t, misuse(in.verb, "--trial-read is the toolchain directories a trial's walls read: absolute, clean paths or ~/ paths, ':'-separated, each a toolchain's own directory (e.g. ~/sdk/bin:~/sdk/zig-0.17.1), or none")
		} else if root := systemRootOf(d); root != "" {
			return t, refuse("--trial-read "+d+" lies under "+root+", a root every trial wall reads already (nova-sandbox's minimal roots)", "name only toolchain directories outside them, e.g. /opt/nova/sdk/zig-0.17.1")
		}
		t.TrialRead = d
	}
	if in.has("referee-base-red") {
		switch in.str("referee-base-red") {
		case "yes":
			t.RefereeBaseRed = true
		case "no":
			t.RefereeBaseRed = false
		default:
			return t, misuse(in.verb, "--referee-base-red is yes (the referee must also be red at the untouched start) or no")
		}
	}
	switch {
	case t.Referee != "" && t.Isolation != store.StreamTrial:
		return t, misuse(in.verb, "a referee runs only on a trial stream: add --isolation trial")
	case t.Referee != "" && t.RefereeDir == "":
		return t, misuse(in.verb, "a referee needs its directory on every bench: add --referee-dir <absolute path>")
	case t.Referee == "" && (t.RefereeDir != "" || t.RefereeBaseRed):
		return t, misuse(in.verb, "--referee-dir and --referee-base-red go with a referee: add --referee <command>")
	case t.TrialRead != "" && t.Isolation != store.StreamTrial:
		return t, misuse(in.verb, "--trial-read is a trial stream's: add --isolation trial")
	}
	return t, nil
}

// isolationLine is a stream's trial setting as stream add and stream set
// print it.
func isolationLine(t store.SetStreamIsolation) string {
	if t.Isolation == "" {
		return "ISOLATION none"
	}
	line := "ISOLATION " + t.Isolation
	if t.Referee != "" {
		line += fmt.Sprintf(" referee=%q referee_dir=%s referee_base_red=%t", t.Referee, t.RefereeDir, t.RefereeBaseRed)
	}
	return line + " trial_read=" + orWord(t.TrialRead, "none")
}

// benchPaths: d is ':'-separated paths on a bench, each absolute or ~/
// (the bench worker's home), clean, none the root or the home itself.
func benchPaths(d string) bool {
	for _, e := range strings.Split(d, ":") {
		p, home := strings.CutPrefix(e, "~/")
		switch {
		case p == "" || p == "." || p == "/" || filepath.Clean(p) != p:
			return false
		case home && (filepath.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../")):
			return false
		case !home && !filepath.IsAbs(e):
			return false
		}
	}
	return true
}

// DefaultRefereeDir is a referee's directory when --referee names none: in
// the bench worker's home, which no nova-sandbox system root holds.
const DefaultRefereeDir = "~/schema-referee"

// systemRootOf is the root every trial wall reads (Linux's nova-sandbox
// minimal roots: trials run on Linux alone) that an absolute entry of the
// ':'-separated d lies under, "" for none; a ~/ entry lies in a bench's
// home, under none. /opt is none of them: minimal roots drop it, so
// /opt/nova/sdk/<toolchain> is granted by --trial-read and a referee there
// is read by no attempt.
func systemRootOf(d string) string {
	for _, e := range strings.Split(d, ":") {
		if strings.HasPrefix(e, "~/") {
			continue
		}
		if root := worker.TrialRootOf(e); root != "" {
			return root
		}
	}
	return ""
}

// trialMode is a trial stream's landing mode: hand, so nothing lands it by
// itself, and the land verb refuses its cards (they are measured, never
// landed); another --mode with --isolation trial is refused.
func trialMode(in *input, t store.SetStreamIsolation, mode string) (string, error) {
	if t.Isolation != store.StreamTrial {
		return mode, nil
	}
	if in.has("mode") && mode != "hand" {
		return mode, misuse(in.verb, "a trial stream lands nothing: its --mode is hand")
	}
	return "hand", nil
}
