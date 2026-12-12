package verbs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/roster"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// cardFacts are what admission reads of one producer, from a brief (add) or
// a stored card (restore, check): the store's fields and the brief's text.
type cardFacts struct {
	ID, Stream, Tier, Brief string
	Paths, DoneWhen         []string
}

func factsOfAdd(a card.Add) cardFacts {
	return cardFacts{ID: a.ID, Stream: a.Stream, Tier: a.Tier, Brief: a.Brief, Paths: a.Paths, DoneWhen: a.DoneWhen}
}

func factsOfCard(c store.Card) cardFacts {
	return cardFacts{ID: c.ID, Stream: c.Stream, Tier: c.Tier, Brief: c.Brief, Paths: c.Paths, DoneWhen: c.DoneWhen}
}

// streamAtBase is one stream as admission reads it once for all its cards:
// the stream, its clone address, the base tip, every file and directory at
// it, and the card branches at origin.
type streamAtBase struct {
	s        store.Stream
	url, tip string
	tree     map[string]bool
	branches map[string]string
	texts    map[string]string // the files read at the tip (gatesAtBase), by path
}

// admitCards proves each producer of facts (CORRECT-USE "Admission"): its
// stream is live (its repository and base read at origin now), its tier and
// routes have a serving row in nova-config, its PATHS exist at the base, its
// DONE-WHEN lines are each one command (edge.ParseGate), it names no bench by name,
// and its work is not already at the base. Each stream is read once, all at
// once; the result is each refused card's refusal, by id.
func (e *Engine) admitCards(ctx context.Context, snap store.Snapshot, facts []cardFacts) (map[string]error, error) {
	lim, _, err := e.rules(ctx, snap)
	if err != nil {
		return nil, err
	}
	ro, err := e.roster(ctx, lim, snap)
	if err != nil {
		return nil, err
	}
	streams, serr := e.readStreams(ctx, snap, facts)
	out := map[string]error{}
	for _, f := range facts {
		if err := cardLint(f, ro); err != nil {
			out[f.ID] = err
		} else if err := serr[f.Stream]; err != nil {
			named := admissionWhat(f.Stream, err)
			named.What = "card " + f.ID + ": " + named.What
			out[f.ID] = named
		} else if err := e.cardAtBase(ctx, streams[f.Stream], f); err != nil {
			out[f.ID] = err
		}
	}
	return out, nil
}

// readStreams reads every stream facts name at origin, at once.
func (e *Engine) readStreams(ctx context.Context, snap store.Snapshot, facts []cardFacts) (map[string]*streamAtBase, map[string]error) {
	names := map[string]bool{}
	for _, f := range facts {
		names[f.Stream] = true
	}
	out, errs := map[string]*streamAtBase{}, map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for n := range names {
		wg.Go(func() {
			sb, err := e.streamBase(ctx, snap, n)
			mu.Lock()
			out[n], errs[n] = sb, err
			mu.Unlock()
		})
	}
	wg.Wait()
	return out, errs
}

// streamBase is stream name read at origin: live (in the store, its base
// at origin), its tree at the base tip, and its card branches.
func (e *Engine) streamBase(ctx context.Context, snap store.Snapshot, name string) (*streamAtBase, error) {
	s, ok := snap.Streams[name]
	if !ok {
		return nil, refuse("no stream "+name, "nova-sprint stream add "+name+" --repo <org/repo>")
	}
	tip, err := e.baseTip(ctx, s, "add the card again")
	if err != nil {
		return nil, err
	}
	url, _ := streamURL(s) // baseTip read this address
	files, err := e.Origin.Tree(ctx, url, tip)
	if err != nil {
		return nil, RefusalOr(err, broken("the tree of "+s.Repo+" at "+shortSHA(tip)+" cannot be read ("+errText(err)+")", "make "+url+" cloneable from this host, then add the card again"))
	}
	branches, err := e.Origin.Branches(ctx, url, "sprint/"+s.Name+"/")
	if err != nil {
		return nil, RefusalOr(err, broken("the branches of "+s.Repo+" cannot be listed ("+errText(err)+")", "make "+url+" readable from this host, then add the card again"))
	}
	return &streamAtBase{s: s, url: url, tip: tip, tree: treeSet(files), branches: branches, texts: map[string]string{}}, nil
}

// treeSet is every file and every directory above one ("" is the root).
func treeSet(files []string) map[string]bool {
	set := map[string]bool{"": true}
	for _, f := range files {
		for p := f; p != "." && p != "" && !set[p]; p = path.Dir(p) {
			set[p] = true
		}
	}
	return set
}

// cardLint is the checks that need no repository: the tier and routes
// served by a row in nova-config (the AI row, when the brief pins one), DONE-WHEN parsing, and no bench named (a stored brief is re-linted the same way).
func cardLint(f cardFacts, ro roster.Roster) error {
	routes := card.NeedsRoutes(f.Brief)
	if ai := card.PinnedAI(f.Brief); ai != "" {
		if err := aiServes(ro, f.ID, ai, f.Tier, card.Effort(f.Brief), routes); err != nil {
			return err
		}
	} else if !served(ro, f.Tier, routes) {
		return refuse(fmt.Sprintf("card %s: no row in nova-config serves tier %s%s", f.ID, f.Tier, routeWords(routes)), serveFix(f.Tier, routes))
	}
	for _, d := range f.DoneWhen {
		if _, why := edge.ParseGate(d); why != "" {
			return refuse("card "+f.ID+": DONE-WHEN "+clip(d)+" is not one command: "+why, edge.GateFix+", then add the card again")
		}
	}
	lines := strings.Split(f.Brief, "\n")
	if n, bench := benchNamed(lines, ro); bench != "" {
		return refuse(fmt.Sprintf("card %s: line %d's gate names the bench %s", f.ID, n, bench), "a gate names the facts it needs (an OS, a tool), never a host; then nova-sprint add again")
	}
	return nil
}

// served is whether a row nova-config lists, at a width above 0, serves
// tier and every route.
func served(ro roster.Roster, tier string, routes []string) bool {
	for _, n := range append(slices.Collect(maps.Keys(ro.Workers)), slices.Collect(maps.Keys(ro.Kin))...) {
		_, width, tiers, _ := ro.Row(n)
		if width > 0 && slices.Contains(tiers, tier) && ro.ServesRoutes(n, routes) {
			return true
		}
	}
	return false
}

// aiServes refuses a card whose AI line names a row nova-config does not
// list, or one that does not serve the card's tier and routes at a width
// above 0: the pinned card would wait for ever; and an EFFORT a friend's
// harness does not take (card.EffortServed). A bench's harness is its
// worker's choice, which nova-config does not record, so a bench refuses an
// EFFORT it cannot run when it takes the card (a missing-route fault).
func aiServes(ro roster.Roster, id, ai, tier, effort string, routes []string) error {
	_, width, tiers, ok := ro.Row(ai)
	if !ok {
		return refuse(fmt.Sprintf("card %s: %s %s is no row in nova-config (no friend, no bench of that name)", id, card.AIField, ai),
			"name a friend or bench nova-config lists (nova-config friend list, nova-config machine list), or drop the "+card.AIField+" line, then add the card again")
	}
	if width <= 0 || !slices.Contains(tiers, tier) || !ro.ServesRoutes(ai, routes) {
		return refuse(fmt.Sprintf("card %s: %s %s does not serve tier %s%s", id, card.AIField, ai, tier, routeWords(routes)),
			"give "+ai+" the tier (nova-sprint friend set "+ai+" --tiers ...,"+tier+"), name another row on the "+card.AIField+" line, or change the brief's tier line, then add the card again")
	}
	if k, ok := ro.Kin[ai]; ok && effort != "" {
		if served, _ := card.EffortServed(k.Harness, effort); !served {
			return refuse(fmt.Sprintf("card %s: %s %s runs %s, which takes no %s %s (it takes: %s)", id, card.AIField, ai, k.Harness, card.EffortField, effort, cmp.Or(strings.Join(card.HarnessEfforts[k.Harness], ", "), "none")),
				"name an "+card.EffortField+" "+ai+"'s harness takes, drop the "+card.EffortField+" line, or name another row on the "+card.AIField+" line, then add the card again")
		}
	}
	return nil
}

func routeWords(routes []string) string {
	if len(routes) == 0 {
		return ""
	}
	return " with route(s) " + strings.Join(routes, ", ")
}

// serveFix is how a tier and routes come to be served.
func serveFix(tier string, routes []string) string {
	if len(routes) > 0 {
		return "give a bench that has it the route " + routes[0] + " (nova-config machine set <bench> --routes <its routes>," + routes[0] + " --actor <you> --reason <why>), or drop the " + card.RouteField + " line, then add the card again"
	}
	return "give a friend the tier (nova-sprint friend set <name> --tiers ...," + tier + "), give a bench cores, or change the brief's tier line, then add the card again"
}

// benchNamed is the first gate line (DONE-WHEN, TEST) naming a bench
// nova-config lists, as a word: a gate names facts, never a host.
func benchNamed(lines []string, ro roster.Roster) (int, string) {
	for i, line := range lines {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		if key != "DONE-WHEN" && key != "TEST" {
			continue
		}
		for _, n := range slices.Sorted(maps.Keys(ro.Workers)) {
			if hasWord(value, n) {
				return i + 1, n
			}
		}
	}
	return 0, ""
}

// cardAtBase is the checks at the base: PATHS exist (pathProblem), what
// the DONE-WHEN lines run is there (gatesAtBase), and the work is not
// already there: the card's branch at origin an ancestor of
// the base.
func (e *Engine) cardAtBase(ctx context.Context, sb *streamAtBase, f cardFacts) error {
	for _, p := range f.Paths {
		if why := pathProblem(sb.tree, f.Paths, p); why != "" {
			return refuse("card "+f.ID+": PATHS "+p+": "+why+" at "+sb.s.Repo+"'s "+sb.s.Base+" ("+shortSHA(sb.tip)+")",
				"correct the path, or declare a new directory as its own PATHS entry ending in / (its parent must exist), then add the card again")
		}
	}
	if err := e.gatesAtBase(ctx, sb, f); err != nil {
		return err
	}
	branch := "sprint/" + sb.s.Name + "/" + f.ID
	sha, ok := sb.branches[branch]
	if !ok {
		return nil
	}
	in, err := e.Origin.Contains(ctx, sb.url, sha, sb.tip)
	if err != nil {
		return RefusalOr(err, broken("git merge-base in "+sb.s.Repo+" failed ("+errText(err)+")", "add the card again"))
	}
	if in {
		return refuse("card "+f.ID+": its work is already at the base: its branch "+branch+" "+shortSHA(sha)+" is in "+sb.s.Base, "do not add it (nova-sprint show "+f.ID+" if it was added before), or brief the work that is still to do")
	}
	return nil
}

// pathProblem is why PATHS entry p is not admitted at the base, or "". A
// glob (* ? [) must match a file or directory there (path.Match, each
// segment; ** is not special). A literal is admitted when it is there, when
// its directory is (a file or directory the card creates), or when its
// directory is itself declared in PATHS as a new directory (an entry ending
// in /) whose parent is there.
func pathProblem(tree map[string]bool, paths []string, p string) string {
	clean := strings.TrimSuffix(p, "/")
	if strings.ContainsAny(clean, "*?[") {
		for f := range tree {
			if ok, err := path.Match(clean, f); err != nil {
				return "the glob does not parse (" + err.Error() + ")"
			} else if ok {
				return ""
			}
		}
		return "the glob matches nothing"
	}
	dir, newDir := parentDir(clean), ""
	switch {
	case tree[clean]:
		return ""
	case strings.HasSuffix(p, "/") && tree[dir]:
		newDir = clean
	case tree[dir]:
		return ""
	case slices.Contains(paths, dir+"/") && tree[parentDir(dir)]:
		newDir = dir
	default:
		if near := namesake(tree, dir); near != "" {
			return "neither it nor its directory " + dir + "/ is there (" + near + "/ is)"
		}
		return "neither it nor its directory " + dir + "/ is there"
	}
	// A new directory beside its near namesake is a wrong path far more
	// often than a new one (2026-11-09: test/ where tests/ is).
	if near := namesake(tree, newDir); near != "" {
		return newDir + "/ is not there, and " + near + "/ is: write " + near + "/ if that is meant (a new directory is never named so near an existing one)"
	}
	return ""
}

// namesake is the directory beside dir (the same parent) whose name differs
// from dir's only in case or a trailing s, or "".
func namesake(tree map[string]bool, dir string) string {
	if dir == "" {
		return ""
	}
	parent, name := parentDir(dir), path.Base(dir)
	for _, d := range slices.Sorted(maps.Keys(tree)) {
		if d == dir || parentDir(d) != parent || !tree[d] {
			continue
		}
		if n := path.Base(d); strings.EqualFold(n, name) || n == name+"s" || n+"s" == name {
			if isDir(tree, d) {
				return d
			}
		}
	}
	return ""
}

// isDir is whether p is a directory in tree: some entry is under it.
func isDir(tree map[string]bool, p string) bool {
	for k := range tree {
		if strings.HasPrefix(k, p+"/") {
			return true
		}
	}
	return false
}

// parentDir is p's directory, "" for the root.
func parentDir(p string) string {
	if d := path.Dir(p); d != "." && d != "/" {
		return d
	}
	return ""
}

// hasWord is whether word occurs in s with no name character
// (a-z A-Z 0-9 . _ -) on either side.
func hasWord(s, word string) bool {
	nameChar := func(i int) bool {
		c := s[i]
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
	}
	for at := 0; word != ""; {
		i := strings.Index(s[at:], word)
		if i < 0 {
			return false
		}
		i += at
		if end := i + len(word); (i == 0 || !nameChar(i-1)) && (end == len(s) || !nameChar(end)) {
			return true
		}
		at = i + 1
	}
	return false
}
