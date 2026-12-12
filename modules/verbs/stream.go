package verbs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/forgejo"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/git"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// forges are the forges the verb takes: none, github, or forgejo. The
// store keeps an open string; an empty forge is no PR and no CI, landed by
// hand. A forgejo stream also names its instance's API (--api): GitHub's
// is fixed, a Forgejo instance's is its own.
var forges = []string{"", "github", forgejo.Kind}

// runStreamAdd is `stream add`: a stream, its repository and base branch
// (checked at origin), its landing mode and forge, as store state.
func runStreamAdd(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	name, repo, base := in.arg(0), in.str("repo"), orWord(in.str("base"), "main")
	mode, forge, api, err := streamSettings(in, store.StreamAuto, "", "")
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
	switch {
	case !validName(name):
		return "", misuse("stream add", "a stream's name is 1 to 128 of a-z A-Z 0-9 . _ -")
	case repo == "":
		return "", misuse("stream add", "stream add names its repository: --repo <org/repo>")
	}
	if _, ok := snap.Streams[name]; ok {
		return "", refuse("stream "+name+" exists", "nova-sprint stream set "+name+" --mode <m> --forge <f>, or nova-sprint show "+name)
	}
	if forge == forgejo.Kind { // a github stream's repository is refused by git.CloneURL, naming its form
		if err := repoForge(name, repo, forge, "add"); err != nil {
			return "", err
		}
	}
	tip, err := e.admitStream(ctx, store.Stream{Name: name, Repo: repo, Base: base, Forge: forge, ForgeAPI: api, Land: land}, "add the stream again")
	if err != nil {
		return "", err
	}
	redLine := e.baseRedLine(ctx, store.Stream{Name: name, Repo: repo, Base: base, Forge: forge, ForgeAPI: api}, tip)
	if err := e.ensureGroup(ctx, store.Stream{Name: name, Repo: repo, Base: base, Mode: mode, Forge: forge, ForgeAPI: api}); err != nil {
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
		if api != "" {
			op.Writes = append(op.Writes, store.SetStreamForgeAPI{Stream: name, API: api})
		}
		if len(gates) > 0 {
			op.Writes = append(op.Writes, store.SetStreamGates{Stream: name, Gates: gates})
		}
		if land != store.StreamLandMain {
			op.Writes = append(op.Writes, store.SetStreamLand{Stream: name, Land: land})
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
	lines := []string{fmt.Sprintf("STREAM %s repo=%s base=%s mode=%s forge=%s%s%s applied at seq %d", name, repo, base, mode, orWord(forge, "none"), apiField(api), landField(land), r.Seq)}
	if len(gates) > 0 {
		lines = append(append(lines, gateLines(gates)...), e.gatelessWarn(ctx, snap, store.Stream{Name: name, Gates: gates})...)
	}
	if redLine != "" {
		lines = append(lines, redLine)
	}
	lines = append(lines, e.forgejoWarnings(ctx, store.Stream{Name: name, Repo: repo, Base: base, Forge: forge, ForgeAPI: api, Land: land})...)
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
		fix := "make " + url + " readable from this host (for GitHub: gh auth login on this host as an identity that can read it; for Forgejo: the host's ssh key or git credential for it), then " + again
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

// runStreamSet is `stream set`: a stream's mode, forge, gates, base or
// repository, one write each. A change of mode, forge, base or repository
// is admitted again (its repository, base and group branch); the gates
// change nothing there. A base change is refused while cards merged onto
// the old base wait for their promotion to main (it looks for them on the
// stream's base); cards merging have their gate let go and the group built
// on the new base by the landing's next pass (edges.go land), and cards
// working finish their attempt on the old base, their heads landing onto
// the new one. A repository change (a move) is refused unless the stream
// is held (repoHeld), while work in flight holds the old address
// (repoPinned) and unless every recorded head is at the new one (headsAt);
// tla/StreamMove.tla models it.
func runStreamSet(e *Engine, ctx context.Context, in *input, snap store.Snapshot) (string, error) {
	name := in.arg(0)
	s, ok := snap.Streams[name]
	if !ok {
		return "", refuse("no stream "+name, "nova-sprint stream add "+name+" --repo <org/repo>")
	}
	if !in.has("mode") && !in.has("forge") && !in.has("api") && !in.has("gate") && !in.has("base") && !in.has("land") && !in.has("repo") {
		return "", misuse("stream set", "stream set changes --mode, --forge, --api, --gate, --base, --land, --repo, or several")
	}
	oldRepo, repo := s.Repo, orWord(strings.TrimSpace(in.str("repo")), s.Repo)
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
	mode, forge, api, err := streamSettings(in, s.Mode, s.Forge, s.ForgeAPI)
	if err != nil {
		return "", err
	}
	gates, err := streamGates(in, name, s.Gates)
	if err != nil {
		return "", err
	}
	if repo != oldRepo || forge != s.Forge {
		if err := repoForge(name, repo, forge, "set"); err != nil {
			return "", err
		}
	}
	var heads []repoHead
	if repo != oldRepo {
		if err := repoHeld(snap, name); err != nil {
			return "", err
		}
		if err := repoPinned(snap, name); err != nil {
			return "", err
		}
		heads = repoHeads(snap, name)
	}
	var ws []store.Write
	if base != oldBase || repo != oldRepo { // overwrites repo, base, pos, mode and forge; keeps held and gates
		ws = append(ws, store.PutStream{Name: name, Repo: repo, Base: base, Pos: s.Pos, Mode: mode, Forge: forge})
	} else {
		if mode != orWord(s.Mode, store.StreamAuto) {
			ws = append(ws, store.SetStreamMode{Stream: name, Mode: mode})
		}
		if forge != s.Forge {
			ws = append(ws, store.SetStreamForge{Stream: name, Forge: forge})
		}
	}
	if api != s.ForgeAPI { // after a PutStream, which keeps the stream's API
		ws = append(ws, store.SetStreamForgeAPI{Stream: name, API: api})
	}
	// a forgejo stream switched to land on main is admitted again: its
	// promotion to main is gated by main's protection (forgejoActs)
	landing := len(ws) > 0 || forge == forgejo.Kind && land != s.Land && land != store.StreamLandBase
	if land != s.Land { // after a PutStream, which keeps the stream's land
		ws = append(ws, store.SetStreamLand{Stream: name, Land: land})
	}
	if !slices.Equal(gates, s.Gates) {
		ws = append(ws, store.SetStreamGates{Stream: name, Gates: gates})
	}
	if len(ws) == 0 {
		return done(waitNext, append([]string{fmt.Sprintf("STREAM %s mode=%s forge=%s%s%s unchanged", name, mode, orWord(forge, "none"), apiField(api), landField(land))}, gateLines(gates)...)...), nil
	}
	// the stream it makes is admitted as stream add admits one
	s.Mode, s.Forge, s.ForgeAPI, s.Base, s.Repo = mode, forge, api, base, repo
	adm := s // as admitted: with the land it will have (s.Land stays the land read, for the plan)
	adm.Land = land
	if landing {
		tip, err := e.admitStream(ctx, adm, "set the stream again")
		if err != nil {
			return "", err
		}
		if err := e.headsAt(ctx, s, tip, heads); err != nil {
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
		op := e.newOp("stream-set", in.actor, cur, name, mode, forge, api, gates, base, land, repo)
		op.Expect = []store.Expect{store.UnchangedSince{Seq: cur.Seq, Streams: true, Hooks: true}} // and the caller still the coordinator it was read as
		if repo != oldRepo {
			// the move was admitted on the cards as read, with the stream
			// held: no deal and no read cut lands while it is (each expects
			// the stream unheld), and an unhold is a stream write, which
			// the Streams fence refuses. A card that changes between this
			// plan and the commit (a report, a hold, a head) refuses the op
			// on its gen, and the next plan reads it
			if err := repoHeld(cur, name); err != nil {
				return store.Op{}, err
			}
			if err := repoPinned(cur, name); err != nil {
				return store.Op{}, err
			}
			if now := repoHeads(cur, name); !slices.Equal(now, heads) {
				return store.Op{}, refuse("the recorded heads of stream "+name+"'s cards changed since this verb read them", "nova-sprint stream set "+name+" --repo "+repo+" again")
			}
			op.Expect = append(op.Expect, liveCardGens(cur, name)...)
			op.Note = "repo " + oldRepo + " -> " + repo
		}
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
	line := fmt.Sprintf("STREAM %s mode=%s forge=%s%s%s applied at seq %d", name, mode, orWord(forge, "none"), apiField(api), landField(land), r.Seq)
	var moved []string
	if repo != oldRepo {
		line = fmt.Sprintf("STREAM %s repo=%s (was %s) base=%s mode=%s forge=%s%s%s applied at seq %d", name, repo, oldRepo, base, mode, orWord(forge, "none"), apiField(api), landField(land), r.Seq)
		url, _ := git.CloneURL(repo, forge) // admitted above: it has one
		moved = append(moved, "NOTE every card of "+name+" is taken, finished, read and landed at "+url+" from now on; a process that cannot read it is refused at hook")
		if len(heads) > 0 {
			ids := make([]string, len(heads))
			for i, h := range heads {
				ids[i] = h.Card
			}
			moved = append(moved, "NOTE cards whose recorded heads were found at "+url+" ("+strings.Join(ids, ", ")+") keep them")
		}
	} else if base != oldBase {
		line = fmt.Sprintf("STREAM %s base=%s (was %s) mode=%s forge=%s%s%s applied at seq %d", name, base, oldBase, mode, orWord(forge, "none"), apiField(api), landField(land), r.Seq)
		if len(merging) > 0 {
			moved = append(moved, "NOTE cards merging ("+strings.Join(merging, ", ")+"): the landing lets go of any gate built on "+oldBase+" and builds the group on "+base+" at its next pass")
		}
		if len(working) > 0 {
			moved = append(moved, "NOTE cards working ("+strings.Join(working, ", ")+"): each finishes its attempt on "+oldBase+" and its head lands onto "+base+"; cards taken from now on, and every retry, start from "+base)
		}
	}
	var warns []string
	if landing {
		warns = e.forgejoWarnings(ctx, adm)
	}
	return done(waitNext, append(append(append(append([]string{line}, moved...), gateLines(gates)...), e.gatelessWarn(ctx, snap, store.Stream{Name: name, Gates: gates})...), warns...)...), nil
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
		if a.Repo != b.Repo || a.Base != b.Base || a.Mode != b.Mode || a.Forge != b.Forge || a.ForgeAPI != b.ForgeAPI || a.Land != b.Land || !slices.Equal(a.Gates, b.Gates) {
			return fmt.Sprintf("stream %s changed since this verb read it (repo=%s base=%s mode=%s forge=%s land=%s gates=%d, now repo=%s base=%s mode=%s forge=%s land=%s gates=%d)",
				name, a.Repo, a.Base, orWord(a.Mode, store.StreamAuto), orWord(a.Forge, "none"), landWord(a.Land), len(a.Gates), b.Repo, b.Base, orWord(b.Mode, store.StreamAuto), orWord(b.Forge, "none"), landWord(b.Land), len(b.Gates))
		}
		return ""
	}
}

// repoForge refuses a repository a stream's forge cannot name: a github
// stream names its repository <org>/<repo> (gh -R), so a repository on
// another server is given with --forge forgejo (a Forgejo instance) or
// --forge none; a forgejo stream names it by its clone URL (what git
// clones; the API's <owner>/<repo> is its path), never <org>/<repo>, which
// names no server. verb is add or set, for the fix.
func repoForge(name, repo, forge, verb string) error {
	switch {
	case forge == "github" && !git.IsOrgRepo(repo):
		return refuse("stream "+name+" lands through github, which names its repository <org>/<repo>, not "+repo,
			"for a repository on another server, give it with --forge none: nova-sprint stream "+verb+" "+name+" --repo "+repo+" --forge none; on a Forgejo instance, with --forge forgejo --api https://<host>/api/v1")
	case forge == forgejo.Kind && git.IsOrgRepo(repo):
		return refuse("stream "+name+" lands through forgejo, which names its repository by its clone URL, not "+repo,
			"give --repo https://<host>/"+repo+".git, or its ssh:// URL, as git clones it")
	case forge == forgejo.Kind:
		if _, err := forgejo.RepoPath(repo); err != nil {
			return RefusalOr(err, refuse(errText(err), "give --repo as the clone URL https://<host>/<owner>/<repo>.git or ssh://git@<host>/<owner>/<repo>.git"))
		}
	}
	return nil
}

// repoHeld refuses moving stream name unless it is held: a read is cut on
// a producer in review without moving the producer's gen (card move.go
// oneRead), so no card fence sees it; the deal and the read cut each
// expect the stream unheld, so a held stream starts no consumer before the
// move commits (tla/StreamMove.tla, Break "noheld").
func repoHeld(snap store.Snapshot, name string) error {
	if !snap.Streams[name].Held {
		return refuse("stream "+name+" is not held; a move needs it held, so no consumer starts at the old repository while it moves",
			"nova-sprint hold "+name+" --reason \"<why>\", then set --repo again, and unhold it after")
	}
	return nil
}

// repoPinned refuses moving stream name while work in flight holds its old
// address: a consumer working (its take receipt named the clone URL, which
// the worker pushes and fetches at and refuses to change: runner.go
// jobRemote_internal) or a producer merging (the landing clones the
// repository once per request and keeps it for every pass: run/edges.go
// land). Either would act on a repository that is no longer the stream's.
func repoPinned(snap store.Snapshot, name string) error {
	var working, merging, holds []string
	for _, id := range slices.Sorted(maps.Keys(snap.Cards)) {
		c := snap.Cards[id]
		switch {
		case c.Stream != name:
		case c.Kind != "producer" && c.State == "working":
			working = append(working, id)
			holds = append(holds, c.Of)
		case c.Kind == "producer" && c.State == "merging":
			merging = append(merging, id)
		}
	}
	slices.Sort(holds)
	holds = slices.Compact(holds)
	switch {
	case len(working) > 0:
		return refuse("stream "+name+" has work in flight at its repository "+snap.Streams[name].Repo+" ("+strings.Join(working, ", ")+"), which would push to and read the old address",
			"hold those cards so their attempts are withdrawn (branches and heads kept): nova-sprint hold "+strings.Join(holds, " ")+" --reason \"<why>\", then set --repo again and unhold them")
	case len(merging) > 0:
		return refuse("stream "+name+" has cards merging ("+strings.Join(merging, ", ")+"), whose landing would land them at the old address",
			"let the landing settle them (landed, or a land judgement answered: nova-sprint judge), then set --repo again")
	}
	return nil
}

// repoHead is a card's recorded head on its branch, which a move needs at
// the new repository.
type repoHead struct{ Card, Branch, Head string }

// repoHeads is every producer of stream name that is not landed or failed
// and has a recorded head, by id: the work a move carries.
func repoHeads(snap store.Snapshot, name string) []repoHead {
	var out []repoHead
	for _, id := range slices.Sorted(maps.Keys(snap.Cards)) {
		c := snap.Cards[id]
		if c.Stream == name && c.Kind == "producer" && c.Head != "" && c.State != "landed" && c.State != "fail" {
			out = append(out, repoHead{Card: id, Branch: branchOf(snap, c), Head: c.Head})
		}
	}
	return out
}

// liveCardGens fences a move on every card of stream name that is not
// final: a deal, a take, a report or a hold between the plan and the
// commit refuses the op.
func liveCardGens(snap store.Snapshot, name string) []store.Expect {
	var out []store.Expect
	for _, id := range slices.Sorted(maps.Keys(snap.Cards)) {
		if c := snap.Cards[id]; c.Stream == name && !slices.Contains([]string{"landed", "fail", "done"}, c.State) {
			out = append(out, store.CardGen{Card: id, Gen: c.Gen})
		}
	}
	return out
}

// headsAt refuses moving stream s unless every head is at its new
// repository: the tip of its branch there, or an ancestor of that tip or of
// the base tip baseTip. One ls-remote of the card branches; a clone's fetch
// only for a head that is not a tip.
func (e *Engine) headsAt(ctx context.Context, s store.Stream, baseTip string, heads []repoHead) error {
	if len(heads) == 0 {
		return nil
	}
	url, err := streamURL(s)
	if err != nil {
		return err
	}
	tips, err := e.Origin.Branches(ctx, url, "sprint/"+s.Name+"/")
	if err != nil {
		return RefusalOr(err, broken("git ls-remote of "+url+" failed ("+errText(err)+")", "make "+url+" readable from this host, then set --repo again"))
	}
	var missing []string
	for _, h := range heads {
		tip, ok := tips[h.Branch]
		found := ok && tip == h.Head
		for _, at := range []string{tip, baseTip} {
			if found || at == "" {
				continue
			}
			// a head absent from the clone is not contained; an error is the
			// fetch's or git's, and says nothing of the head
			if found, err = e.Origin.Contains(ctx, url, h.Head, at); err != nil {
				return RefusalOr(err, broken("the clone of "+url+" could not be fetched or read to look for "+h.Card+"'s head "+short(h.Head)+" ("+errText(err)+")",
					"make "+url+" readable from this host, then set --repo again"))
			}
		}
		if !found {
			missing = append(missing, h.Card+" ("+h.Branch+" at "+short(h.Head)+")")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	what := fmt.Sprintf("%d recorded heads of stream %s's cards are not at %s: %s", len(missing), s.Name, url, strings.Join(missing, ", "))
	return refuse(what, "push each from a clone that has it (git push "+url+" <head>:refs/heads/<branch>), or replace a card whose work is lost (nova-sprint replace <card> --by <card> --reason \"<why>\"), then set --repo again")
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

// streamSettings is --mode, --forge and --api over the stream's own;
// `--forge none` clears the forge. A forgejo forge needs its API
// (forgejo.CheckAPI's form), kept from the stream when not given; another
// forge has none: --api with it is misuse, and a stream that leaves
// forgejo drops its API.
func streamSettings(in *input, mode, forge, api string) (string, string, string, error) {
	mode = orWord(in.str("mode"), orWord(mode, store.StreamAuto))
	if !slices.Contains(store.StreamModes, mode) {
		return "", "", "", misuse(in.verb, "--mode is one of "+strings.Join(store.StreamModes, " "))
	}
	if in.has("forge") {
		forge = in.str("forge")
	}
	if forge == "none" {
		forge = ""
	}
	if !slices.Contains(forges, forge) {
		return "", "", "", misuse(in.verb, "--forge is github, or none for no PR and no CI, or forgejo (with --api) for a Forgejo instance")
	}
	if in.has("api") {
		api = strings.TrimSuffix(strings.TrimSpace(in.str("api")), "/")
	}
	switch {
	case forge != forgejo.Kind && in.has("api") && api != "":
		return "", "", "", misuse(in.verb, "--api is a forgejo forge's API: give it only with --forge forgejo (github's is fixed; a stream with no forge has none)")
	case forge != forgejo.Kind:
		api = ""
	case api == "":
		return "", "", "", misuse(in.verb, "--forge forgejo needs --api https://<host>/api/v1, its instance's API (the web address followed by api/v1)")
	}
	if forge == forgejo.Kind {
		if err := forgejo.CheckAPI(api); err != nil {
			return "", "", "", RefusalOr(err, misuse(in.verb, errText(err)))
		}
	}
	return mode, forge, api, nil
}

// apiField is " api=<api>" for a stream with a forge API, else "".
func apiField(api string) string {
	if api == "" {
		return ""
	}
	return " api=" + api
}
