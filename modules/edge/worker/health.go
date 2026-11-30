package worker

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Provider health for trials (CARD-CONTRACT "Trial isolation"): the
// worker's own probe of each provider, never a status an attempt's traffic
// drew, records outage windows. While a provider is down the worker takes
// no trial card of its models (it gives one back before the attempt
// starts), and a trial attempt whose run overlapped a recorded window is
// void (trialFinal_internal).

// HealthEvery is how often the worker probes its providers.
const HealthEvery = time.Minute

// healthWindow_internal is one provider's outage: from the probe that
// found it down to the one that found it up again (0: still down).
type healthWindow_internal struct{ from, to int64 }

// ProviderHealth is the worker's record of its providers' outages.
type ProviderHealth struct {
	mu      sync.Mutex
	last    time.Time
	windows map[string][]healthWindow_internal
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
		err := r.ProbeProvider(ctx, name)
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

// providerDown_internal: the worker's own probe last found provider down.
func (r *Runner) providerDown_internal(provider string) bool {
	if r.Health == nil {
		return false
	}
	r.Health.mu.Lock()
	defer r.Health.mu.Unlock()
	ws := r.Health.windows[provider]
	return len(ws) > 0 && ws[len(ws)-1].to == 0
}

// outageDuring_internal is the first recorded outage of provider that
// overlaps [from, to] (an open one runs to now), and whether there is one.
func (r *Runner) outageDuring_internal(provider string, from, to int64) (int64, int64, bool) {
	if r.Health == nil || provider == "" {
		return 0, 0, false
	}
	r.Health.mu.Lock()
	defer r.Health.mu.Unlock()
	for _, w := range r.Health.windows[provider] {
		end := w.to
		if end == 0 {
			end = to
		}
		if w.from <= to && end >= from {
			return w.from, end, true
		}
	}
	return 0, 0, false
}
