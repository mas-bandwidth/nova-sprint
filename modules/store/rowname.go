package store

import "strings"

// NexusPrefix is how Nexus shows its AIs to everything outside it (Glenn,
// 2026-11-30): nexus/rowan is the Nexus AI rowan, on nova-bus and in --as.
// It is not a name of its own: nexus/<name> is the seat of <name>, the same
// row, the same friend, the same kin. A real name never holds '/', and no
// prefix but this one is taken.
const NexusPrefix = "nexus/"

// Seat is the row an acting name acts as (--as, a row a verb names, a name
// in nova-bus who): nexus/<name> is <name>, and a name with no '/' is
// itself. ok is false for any other name holding '/' (another prefix, a
// bare or doubled nexus/, a '/' in the name after it, and nexus/sprint,
// which would stand in for the run's own name): the caller refuses
// it, and never stores, shows or looks it up. Seat checks nothing else
// about the name; the alphabet and length stay their caller's check, so a
// plain name is judged exactly as before.
func Seat(name string) (string, bool) {
	rest, nexus := strings.CutPrefix(name, NexusPrefix)
	switch {
	case !nexus:
		return name, !strings.Contains(name, "/")
	case rest == "" || strings.Contains(rest, "/") || rest == runActor:
		return name, false
	}
	return rest, true
}

// runActor is the run's own bus name and op actor (steps.Actor): no Nexus
// AI is the seat of it, so nexus/sprint never stands in for the run's hook.
const runActor = "sprint"
