package steps_test

import (
	"context"
	"time"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge/bus"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/steps"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/verbs"
)

// The steps trace walk drives the verbs layer for real in its landbase
// scenario (stream set --land, land): the verbs import steps, so only this
// external test package of steps can reach them, and it hands the walk
// steps.TraceVerb (trace_test.go) before any test runs.
func init() {
	steps.TraceVerb = func(st store.Store, now time.Time, l steps.TraceLander, actor string, args ...string) (int, string) {
		e := &verbs.Engine{Store: st, Bus: traceBus{actor}, Lander: traceLander{l}, Now: func() time.Time { return now }, Actor: actor, Version: "v2.0.0-walk"}
		r := e.Execute(context.Background(), args)
		return r.Exit, r.Output
	}
}

// traceBus is nova-bus who with the walk's coordinator on it, hooked as
// the walk's store records ("hook-<row>").
type traceBus struct{ actor string }

func (b traceBus) Who(context.Context) (map[string]bus.Presence, error) {
	return map[string]bus.Presence{b.actor: {Name: b.actor, Session: "hook-" + b.actor}}, nil
}

// traceLander is verbs.Lander on the walk's answers (the model's
// HandOnMain and the base it never moves).
type traceLander struct{ l steps.TraceLander }

func (t traceLander) Land(_ context.Context, s store.Stream, _, _ string) (string, string, error) {
	return t.l.Merge, "", nil
}
func (t traceLander) Heads(context.Context, store.Stream) (map[string]string, error) {
	return map[string]string{}, nil
}
func (t traceLander) CreateGroup(context.Context, store.Stream, string) error { return nil }
func (t traceLander) OnMain(_ context.Context, s store.Stream, sha string) (bool, error) {
	return t.l.OnMain(s.Name, sha), nil
}
func (t traceLander) OnBase(context.Context, store.Stream, string) (bool, error) { return true, nil }
