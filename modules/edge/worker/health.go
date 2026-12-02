package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Provider health for trials (CARD-CONTRACT "Trial isolation") gates the
// deal only: while a provider is down the worker takes no trial card of its
// models (it gives one back before the attempt starts). It never touches a
// started attempt, which is scored on its head whatever the provider did.
// A provider is down when the worker's own probe with its health key (a
// key apart from the attempts', ProbeRoute) found it so, or, without one,
// when the worker's requests to it from every job failed observedFailures
// times in a row, the last within observedFor.

// HealthEvery is how often the worker probes its providers, and
// ProbeTimeout how long one probe may take (a provider that does not answer
// in it is down).
const (
	HealthEvery  = time.Minute
	ProbeTimeout = 15 * time.Second
)

// healthLoop_internal probes the providers now and every HealthEvery until
// ctx ends: on its own goroutine, beside the passes, so a provider that
// hangs never stalls the worker's loop.
func (r *Runner) healthLoop_internal(ctx context.Context, row string) {
	if r.ProbeProvider == nil || r.Health == nil {
		return
	}
	for {
		r.probeHealth_internal(ctx, row)
		t := time.NewTimer(HealthEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// healthWindow_internal is one provider's outage: from the probe that
// found it down to the one that found it up again (0: still down).
type healthWindow_internal struct{ from, to int64 }

// ProviderHealth is the worker's record of its providers' outages.
type ProviderHealth struct {
	mu      sync.Mutex
	last    time.Time
	windows map[string][]healthWindow_internal
	// seen is the failures the worker saw in a row by provider, and when
	// the last was (Observe)
	seen map[string]observed_internal
}

// observed_internal is a provider's failures in a row and the last one's
// time.
type observed_internal struct {
	fails int
	last  time.Time
}

// The failures the worker saw from every job that put a provider down
// (when it has no health key): observedFailures in a row, the last within
// observedFor.
const (
	observedFailures = 3
	observedFor      = 5 * time.Minute
)

// Observe is the key proxy's OnUpstream: one upstream request to provider
// answered (ok) or failed, at now.
func (h *ProviderHealth) Observe(provider string, ok bool, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = map[string]observed_internal{}
	}
	if ok {
		delete(h.seen, provider)
		return
	}
	o := h.seen[provider]
	h.seen[provider] = observed_internal{fails: o.fails + 1, last: now}
}

// probeHealth_internal probes every provider route with the worker's own
// request (r.ProbeProvider), at most once per HealthEvery, opening or
// closing each one's outage window, and logs what it found.
func (r *Runner) probeHealth_internal(ctx context.Context, row string) {
	if r.ProbeProvider == nil || r.Health == nil {
		return
	}
	now := r.Now()
	h := r.Health
	h.mu.Lock()
	if !h.last.IsZero() && now.Sub(h.last) < HealthEvery {
		h.mu.Unlock()
		return
	}
	h.last = now
	h.mu.Unlock()
	for _, name := range r.Proxy.RouteNames() {
		pctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
		err := r.ProbeProvider(pctx, name)
		cancel()
		if ctx.Err() != nil {
			return // the worker stopping is no outage
		}
		if errors.Is(err, ErrNoHealthKey) {
			continue // no key apart from the attempts': the failures seen decide
		}
		h.mu.Lock()
		if h.windows == nil {
			h.windows = map[string][]healthWindow_internal{}
		}
		ws := h.windows[name]
		open := len(ws) > 0 && ws[len(ws)-1].to == 0
		switch {
		case err != nil && !open:
			h.windows[name] = append(ws, healthWindow_internal{from: now.Unix()})
			r.logStep_internal(row, "-", "health", fmt.Sprintf("provider %s down: %v", name, err), 0)
		case err == nil && open:
			ws[len(ws)-1].to = now.Unix()
			r.logStep_internal(row, "-", "health", "provider "+name+" up again", 0)
		}
		h.mu.Unlock()
	}
}

// providerDown_internal: the worker's gate has provider down: its own
// probe's window open, or the failures it saw in a row (Observe).
func (r *Runner) providerDown_internal(provider string) bool {
	if r.Health == nil {
		return false
	}
	r.Health.mu.Lock()
	defer r.Health.mu.Unlock()
	ws := r.Health.windows[provider]
	if len(ws) > 0 && ws[len(ws)-1].to == 0 {
		return true
	}
	if r.Proxy != nil {
		r.Proxy.rmu.RLock()
		hk := r.Proxy.Routes[provider].HealthKey
		r.Proxy.rmu.RUnlock()
		if hk != nil {
			return false // a health key's probe decides alone
		}
	}
	o := r.Health.seen[provider]
	return o.fails >= observedFailures && r.Now().Sub(o.last) < observedFor
}

// trialProvider_internal is the provider route of model (<route>/<model>),
// and whether this worker has a route of exactly that name: a trial's
// health is its provider's, so a model that names none is refused at
// staging (a configuration's), never matched loosely.
func (r *Runner) trialProvider_internal(model string) (string, bool) {
	provider, _, ok := strings.Cut(model, "/")
	if !ok || provider == "" {
		return "", false
	}
	return provider, slices.Contains(r.Proxy.RouteNames(), provider)
}

// trialTakeGate_internal is why this worker gives back the trial card it
// just took before its attempt starts ("" to go on): its provider down at
// the worker's gate, or too little disk to stage it (TrialRoom).
func (r *Runner) trialTakeGate_internal(info TakeInfo) string {
	if info.Kind != "work" || info.Isolation != IsolationTrial {
		return ""
	}
	if provider, _ := r.trialProvider_internal(info.Model); r.providerDown_internal(provider) {
		return "trial not started: provider " + provider + " is down at this worker's gate"
	}
	if w, ok := r.Wall.(interface{ TrialRoom(string, int) error }); ok {
		r.mu.Lock()
		held := len(r.trialReserved)
		if r.trialReserved[info.Consumer] {
			held--
		}
		r.mu.Unlock()
		if err := w.TrialRoom(r.RootDir, held+1); err != nil {
			return "trial not started: " + err.Error()
		}
	}
	// last, so a take given back for another cause holds no reservation
	if w, ok := r.Wall.(interface{ TrialSlots() int }); ok {
		if n := w.TrialSlots(); n > 0 && !r.reserveTrial_internal(info.Consumer, n) {
			return fmt.Sprintf("trial not started: this bench's %d trial users are all at work", n)
		}
	}
	return ""
}

// reserveTrial_internal reserves one of the bench's n trial users for
// consumer at its take, atomically against the others' reservations (so
// takes in one pass cannot pass n), and is false when all n are reserved.
// The reservation ends with the consumer's job (releaseTrial_internal).
func (r *Runner) reserveTrial_internal(consumer string, n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.trialReserved == nil {
		r.trialReserved = map[string]bool{}
	}
	if r.trialReserved[consumer] {
		return true
	}
	if len(r.trialReserved) >= n {
		return false
	}
	r.trialReserved[consumer] = true
	return true
}

// releaseTrial_internal ends consumer's trial-user reservation. Called
// with r.mu held.
func (r *Runner) releaseTrial_internal(consumer string) { delete(r.trialReserved, consumer) }
