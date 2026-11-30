// Package roster is the sprint's view of who can work: the fleet's bench
// machines (workers) and the enabled friends (kin), read from nova-config,
// the one true source of that configuration. nova-sprint never copies it
// into its store (round 22: a store row is sprint state only); the deal
// guards take each row's width and tiers from a Roster value instead. A
// friend's width and tiers are the sprint's own (how many cards it works
// at once, which tiers it serves): they live in the sprint store as a
// friend:<name> data version (friend.go), and the roster reads them beside
// nova-config's friend record.
//
// The roster is read through a Source. The real one reads nova-config's
// PostgreSQL through nova-tools' config package (source.go). Layer 6 owns
// that read: it opens a pool of its own, with the same credential the
// store uses, and reads the roster in one REPEATABLE READ transaction.
// store.PG has no read seam for it and gets none: the store's pool reads
// the store, and nothing else.
package roster

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mas-bandwidth/nova-sprint/modules/store"
)

// WorkerHarness is the harness every worker runs.
const WorkerHarness = "nova-worker"

// The kinds Row reports.
const (
	KindWorker = "worker"
	KindKin    = "kin"
)

// Machine is a fleet machine as nova-config holds it. Routes are the
// devices and tools it has that a card may need (nova-config's machine
// routes).
type Machine struct {
	Name     string
	Roles    []string
	Routes   []string
	Cores    int
	OS, Arch string
}

// Friend is a friend as nova-config holds it, with its sprint settings
// (FriendSetting: Width, its own, no cap; Tiers). Unread is why its sprint
// settings could not be read ("" when they were): the friend is refused.
// Defaulted is true when the store holds no settings for it, so it works at
// DefaultFriend's (check warns of it).
type Friend struct {
	Name, Harness, Model string
	Width                int
	Tiers                []string
	Pronouns             string
	Enabled              bool
	Unread               string
	Defaulted            bool
}

// Source reads the machines and friends from nova-config.
type Source interface {
	Machines(ctx context.Context) ([]Machine, error)
	Friends(ctx context.Context) ([]Friend, error)
}

// Worker is a bench machine dealt to: every tier, the worker harness.
// Held is why the row is held at width 0 ("" when it is not): a bench
// with no cores in nova-config loads at width 0, shown held with that
// reason, and is dealt nothing until its cores are set.
type Worker struct {
	Name    string
	Width   int
	Tiers   []string
	Routes  []string // the routes and devices it serves (nova-config's machine routes)
	Harness string
	Held    string
	// OS is nova-config's machine os (linux, darwin): a trial stream's work
	// is dealt to linux benches only (CARD-CONTRACT "Trial isolation").
	OS string
}

// NoCores is the Held reason of a bench with no cores in nova-config.
const NoCores = "no cores in nova-config"

// Kin is an enabled friend dealt to: its own width, tiers, model and
// harness. Defaulted is its friend's: no settings recorded, the defaults.
type Kin struct {
	Name, Model, Harness string
	Width                int
	Tiers                []string
	Defaulted            bool
}

// Refused is a machine or friend nova-config holds that this read could not
// load, and why; it is skipped, never guessed, and the rest of the roster
// loads (one bench with 0 cores once emptied the whole board). Kind is the
// kind it was read as (KindWorker for a machine, KindKin for a friend).
type Refused struct {
	Name, Kind, Reason string
}

// Roster is one read of the roster, keyed by row name. Refused is the rows
// that could not be loaded, in source order.
type Roster struct {
	Workers map[string]Worker
	Kin     map[string]Kin
	Refused []Refused
	// Listed is every name nova-config lists in this read, whatever its
	// roles or enabled flag: a machine that is not a bench and a friend
	// that is disabled are listed though neither is a row of the roster.
	// Names reads it; nil (a roster built by hand) adds nothing.
	Listed map[string]bool
	// Friends is every friend nova-config lists in this read, enabled or
	// not: the names friend set takes.
	Friends map[string]bool
	// Prices is each model's price as its nova-config model record gives it
	// (both price_in and price_out set; a model without is unpriced, never
	// $0), and Concurrency each enabled provider's cap on runs at once
	// across the fleet (its record's concurrency, above 0; none: no cap).
	Prices      map[string]Price
	Concurrency map[string]int
}

// Price is a model's price in micro-dollars per million tokens: in, read
// from the provider's cache, and out.
type Price struct{ In, CacheRead, Out int64 }

// Names says whether nova-config names row name in this read: a worker, a
// kin, a refused row, or any machine or friend it lists (Listed). A store
// row it does not name is not in the fleet (Glenn, 2026-11-15: "the
// nova-sprint system and dash follows the set of machines defined
// automatically in nova-config"): the run retires it and the board leaves
// it out.
func (r Roster) Names(name string) bool {
	_, w := r.Workers[name]
	_, k := r.Kin[name]
	_, x := r.RefusedNamed(name)
	return w || k || x || r.Listed[name]
}

// Empty says whether the read has no worker and no kin: the roster of a
// failed read, or a nova-config with nothing in it. Nothing is judged absent
// from an empty roster: the run retires no row on it and the board shows
// every store row (a fault must never wipe the fleet).
func (r Roster) Empty() bool { return len(r.Workers) == 0 && len(r.Kin) == 0 }

// Clone is a deep copy: a reader that keeps a roster keeps its own.
func (r Roster) Clone() Roster {
	r.Workers = maps.Clone(r.Workers)
	for n, w := range r.Workers {
		w.Tiers, w.Routes = slices.Clone(w.Tiers), slices.Clone(w.Routes)
		r.Workers[n] = w
	}
	r.Kin = maps.Clone(r.Kin)
	for n, k := range r.Kin {
		k.Tiers = slices.Clone(k.Tiers)
		r.Kin[n] = k
	}
	r.Refused = slices.Clone(r.Refused)
	r.Listed, r.Friends = maps.Clone(r.Listed), maps.Clone(r.Friends)
	r.Prices, r.Concurrency = maps.Clone(r.Prices), maps.Clone(r.Concurrency)
	return r
}

// RefusedNamed is the refusal of row name, if this read refused it.
func (r Roster) RefusedNamed(name string) (Refused, bool) {
	for _, x := range r.Refused {
		if x.Name == name {
			return x, true
		}
	}
	return Refused{}, false
}

// Load reads src once: every machine with the bench role is a worker at
// width min(cores, cap) serving every tier and its machine record's routes;
// every enabled friend is kin at its sprint settings' width and tiers
// (FriendSetting). cap is policy's limits().fleet_width_cap (drift
// row 26; the built-in says 8). A cap below 1 and a failed read are errors.
// A bench with no cores loads at width 0, Held NoCores (Glenn,
// 2026-11-07: a machine with no core count is held, never refused). A row
// that cannot be loaded (no name, a name given twice, sprint settings that
// cannot be read, a negative width, an unknown tier) is skipped and named
// in Refused: the roster is not
// guessed, and one bad row never empties it.
func Load(ctx context.Context, src Source, cap int) (Roster, error) {
	if cap < 1 {
		return Roster{}, fmt.Errorf("roster: width cap %d is below 1", cap)
	}
	ms, err := src.Machines(ctx)
	if err != nil {
		return Roster{}, fmt.Errorf("roster: machines: %w", err)
	}
	fs, err := src.Friends(ctx)
	if err != nil {
		return Roster{}, fmt.Errorf("roster: friends: %w", err)
	}
	r := Roster{Workers: map[string]Worker{}, Kin: map[string]Kin{}, Listed: map[string]bool{}, Friends: map[string]bool{}}
	for _, m := range ms {
		r.Listed[m.Name] = true
	}
	for _, f := range fs {
		r.Listed[f.Name], r.Friends[f.Name] = true, true
	}
	delete(r.Listed, "")
	delete(r.Friends, "")
	r.addWorkers(ms, cap)
	r.addKin(fs)
	return r, nil
}

func (r *Roster) refuse(name, kind, reason string) {
	r.Refused = append(r.Refused, Refused{Name: name, Kind: kind, Reason: reason})
}

func (r *Roster) addWorkers(ms []Machine, cap int) {
	for _, m := range ms {
		if !slices.Contains(m.Roles, "bench") {
			continue
		}
		if why := r.fresh(m.Name); why != "" {
			r.refuse(m.Name, KindWorker, "machine "+why)
			continue
		}
		w := Worker{Name: m.Name, Width: min(m.Cores, cap), Tiers: slices.Clone(store.Tiers), Routes: routesOf(m.Routes), Harness: WorkerHarness, OS: m.OS}
		if m.Cores < 1 {
			w.Width, w.Held = 0, NoCores
		}
		r.Workers[m.Name] = w
	}
}

func (r *Roster) addKin(fs []Friend) {
	for _, f := range fs {
		if !f.Enabled {
			continue
		}
		if why := r.fresh(f.Name); why != "" {
			r.refuse(f.Name, KindKin, "friend "+why)
			continue
		}
		if f.Unread != "" {
			r.refuse(f.Name, KindKin, fmt.Sprintf("friend %s's sprint settings cannot be read: %s", f.Name, f.Unread))
			continue
		}
		if f.Width < 0 {
			r.refuse(f.Name, KindKin, fmt.Sprintf("friend %s has width %d", f.Name, f.Width))
			continue
		}
		if i := slices.IndexFunc(f.Tiers, func(t string) bool { return !slices.Contains(store.Tiers, t) }); i >= 0 {
			r.refuse(f.Name, KindKin, fmt.Sprintf("friend %s has tier %q, not one of %v", f.Name, f.Tiers[i], store.Tiers))
			continue
		}
		r.Kin[f.Name] = Kin{Name: f.Name, Model: f.Model, Harness: f.Harness, Width: f.Width, Tiers: slices.Clone(f.Tiers), Defaulted: f.Defaulted}
	}
}

// fresh is why name cannot be added (empty, or already in the roster or
// already refused), or "".
func (r Roster) fresh(name string) string {
	_, w := r.Workers[name]
	_, k := r.Kin[name]
	_, x := r.RefusedNamed(name)
	switch {
	case name == "":
		return "with no name"
	case w || k || x:
		return name + " is named twice"
	}
	return ""
}

// Row is what the deal guards read for a row: its kind (KindWorker or
// KindKin), width and tiers; ok is false for a name not in the roster.
func (r Roster) Row(name string) (kind string, width int, tiers []string, ok bool) {
	if w, ok := r.Workers[name]; ok {
		return KindWorker, w.Width, slices.Clone(w.Tiers), true
	}
	if k, ok := r.Kin[name]; ok {
		return KindKin, k.Width, slices.Clone(k.Tiers), true
	}
	return "", 0, nil, false
}

// Routes is the routes row name serves (none for kin, or a name not in the
// roster).
func (r Roster) Routes(name string) []string {
	return slices.Clone(r.Workers[name].Routes)
}

// ServesRoutes is whether row name serves every route of routes (true for
// none).
func (r Roster) ServesRoutes(name string, routes []string) bool {
	for _, x := range routes {
		if !slices.Contains(r.Workers[name].Routes, x) {
			return false
		}
	}
	return true
}

// routesOf is a machine's routes, sorted, once each, blanks dropped. A card
// declares the routes it needs (card.NeedsRoutes) and is dealt only to rows
// that serve them all.
func routesOf(routes []string) []string {
	var out []string
	for _, name := range routes {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Advertised is r with each worker's width and tiers as its own row says
// it can serve (defect 74): a worker's heartbeat advertises the tiers its
// harness adapter serves and its nova-reserve slots (store.Row Tiers and
// SlotsTotal). A worker that advertised serves exactly those tiers, at width
// min(its width, its slots) when it read its slots (0 of 0 when it could
// not: its width stays). A worker that advertised nothing keeps
// nova-config's shape (every tier, width min(cores, cap)). An advertisement
// holds for the session that made it (the store clears it at unhook and at
// a new hook), so a worker probing before its hook is asked every tier's
// models, never only last session's.
// A worker whose row's binary is behind version, the run's release (Behind),
// serves no tier: its take receipt may not be the run's (defect D3,
// 2026-11-07: a stale bench faulted every card it took). version "" (or any
// build that is not a release) pins nothing; the probe and the board pass "".
// Kin are untouched: a friend's width and tiers are its sprint settings.
func (r Roster) Advertised(rows map[string]store.Row, version string) Roster {
	out := r.Clone()
	for name, w := range out.Workers {
		row, ok := rows[name]
		if ok && row.Tiers != "" {
			w.Tiers = store.SplitTiers(row.Tiers)
			if row.SlotsTotal > 0 {
				w.Width = min(w.Width, row.SlotsTotal)
			}
		}
		if Behind(row.Version, version) {
			w.Tiers = nil
		}
		out.Workers[name] = w
	}
	return out
}

// Behind says whether have, a row's binary release, is below want, the
// run's: never when want is not a release vMAJOR.MINOR.PATCH (a dev build
// pins nothing); always when have is not one (a binary that did not say).
func Behind(have, want string) bool {
	w, ok := release(want)
	if !ok {
		return false
	}
	h, ok := release(have)
	return !ok || slices.Compare(h[:], w[:]) < 0
}

// release is v as vMAJOR.MINOR.PATCH's three numbers, false when it is not one.
func release(v string) ([3]uint64, bool) {
	var out [3]uint64
	rest, ok := strings.CutPrefix(v, "v")
	parts := strings.Split(rest, ".")
	if !ok || len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil || strings.Trim(p, "0123456789") != "" || (len(p) > 1 && p[0] == '0') {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
