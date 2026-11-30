package worker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/card"
)

// ProbeRoute is the worker's own request to a provider: a GET of its
// models list through the route's upstream with the worker's key (x-api-key
// for anthropic, a bearer otherwise). Up: any answer under 500 but 429.
// Down: 5xx, 429, a transport error, a missing key, no such route.
func TestProbeRoute(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []*http.Request
	status, terr := http.StatusOK, error(nil)
	p := &KeyProxy{
		Routes: map[string]ProxyRoute{
			"deepseek":  {Name: "deepseek", UpstreamURL: "https://api.deepseek.com", AllowedHosts: []string{"api.deepseek.com"}, Key: func() (string, error) { return "sk-1", nil }},
			"anthropic": {Name: "anthropic", UpstreamURL: "https://api.anthropic.com", AllowedHosts: []string{"api.anthropic.com"}, API: "anthropic", Key: func() (string, error) { return "sk-ant", nil }},
			"nokey":     {Name: "nokey", UpstreamURL: "https://api.nokey.com", AllowedHosts: []string{"api.nokey.com"}, Key: func() (string, error) { return "", nil }},
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			seen = append(seen, r)
			s, e := status, terr
			mu.Unlock()
			if e != nil {
				return nil, e
			}
			return &http.Response{StatusCode: s, Body: http.NoBody, Header: http.Header{}}, nil
		}),
	}
	ctx := context.Background()
	if err := p.ProbeRoute(ctx, "deepseek"); err != nil {
		t.Fatalf("a 200: %v", err)
	}
	if r := seen[0]; r.Method != http.MethodGet || r.URL.Host != "api.deepseek.com" || !strings.HasSuffix(r.URL.Path, "/v1/models") || r.Header.Get("Authorization") != "Bearer sk-1" {
		t.Fatalf("the probe: %s %s auth %q", r.Method, r.URL, r.Header.Get("Authorization"))
	}
	if err := p.ProbeRoute(ctx, "anthropic"); err != nil || seen[1].Header.Get("X-Api-Key") != "sk-ant" || seen[1].Header.Get("Authorization") != "" {
		t.Fatalf("anthropic's key: %v %v", err, seen[1].Header)
	}
	for _, c := range []struct {
		status int
		err    error
		down   bool
	}{{http.StatusUnauthorized, nil, false}, {http.StatusServiceUnavailable, nil, true}, {http.StatusTooManyRequests, nil, true}, {http.StatusBadGateway, nil, true}, {0, errors.New("connection refused"), true}} {
		mu.Lock()
		status, terr = c.status, c.err
		mu.Unlock()
		if err := p.ProbeRoute(ctx, "deepseek"); (err != nil) != c.down {
			t.Errorf("status %d err %v: probe %v, want down %v", c.status, c.err, err, c.down)
		}
	}
	n := len(seen)
	if err := p.ProbeRoute(ctx, "nokey"); err == nil || len(seen) != n {
		t.Fatalf("a missing key: %v, %d requests, want down with none sent", err, len(seen)-n)
	}
	if err := p.ProbeRoute(ctx, "zai"); err == nil {
		t.Fatal("no such route: up")
	}
}

// Outage windows across probes: a window opens at the probe that finds a
// provider down and closes at the one that finds it up; a probe within
// HealthEvery of the last is not made; each probe is bounded by
// ProbeTimeout; a probe the worker's stopping cut short opens nothing. An
// attempt's run overlapping a closed window, or an open one, is in it;
// one before or after is not.
func TestProviderHealthWindows(t *testing.T) {
	t.Parallel()
	sec := int64(1000)
	r := &Runner{Now: func() time.Time { return time.Unix(sec, 0) }, Health: &ProviderHealth{},
		Proxy:   NewKeyProxy([]Provider{{Name: "deepseek", Upstream: "https://api.deepseek.com", Host: "api.deepseek.com"}}, func(string) (string, bool) { return "sk", true }),
		RootDir: t.TempDir(), Warn: func(string) {}}
	down, calls := false, 0
	r.ProbeProvider = func(ctx context.Context, _ string) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("a probe without its timeout")
		}
		if down {
			return errors.New("HTTP 503")
		}
		return nil
	}
	probe := func(at int64, d bool) {
		sec, down = at, d
		r.probeHealth_internal(context.Background(), "vision.ds")
	}
	probe(1000, false)
	probe(1060, true) // opens [1060, ...)
	if !r.providerDown_internal("deepseek") {
		t.Fatal("down at 1060: not recorded")
	}
	probe(1090, false) // within HealthEvery: not made
	if calls != 2 || !r.providerDown_internal("deepseek") {
		t.Fatalf("a probe within HealthEvery: %d calls", calls)
	}
	probe(1120, false) // closes [1060, 1120]
	if r.providerDown_internal("deepseek") {
		t.Fatal("up at 1120: still down")
	}
	probe(1180, true) // opens [1180, ...)
	for _, c := range []struct {
		from, to int64
		in       bool
	}{{1000, 1050, false}, {1050, 1070, true}, {1121, 1170, false}, {1170, 1200, true}, {1200, 1300, true}} {
		if _, _, ok := r.outageDuring_internal("deepseek", c.from, c.to); ok != c.in {
			t.Errorf("a run [%d, %d]: in an outage %v, want %v", c.from, c.to, ok, c.in)
		}
	}
	if ws := r.Health.windows["deepseek"]; len(ws) != 2 || ws[0] != (healthWindow_internal{1060, 1120}) || ws[1].from != 1180 || ws[1].to != 0 {
		t.Fatalf("windows %+v", ws)
	}
	// the worker stopping mid-probe: no window, and the loop ends
	r2 := &Runner{Now: func() time.Time { return time.Unix(5000, 0) }, Health: &ProviderHealth{}, Proxy: r.Proxy, RootDir: t.TempDir(), Warn: func(string) {}}
	ctx, cancel := context.WithCancel(context.Background())
	r2.ProbeProvider = func(c context.Context, _ string) error {
		cancel()
		<-c.Done() // a provider that hangs
		return c.Err()
	}
	done := make(chan struct{})
	go func() { r2.healthLoop_internal(ctx, "vision.ds"); close(done) }()
	<-done // the loop ends with the worker (else the test's own timeout)
	if r2.providerDown_internal("deepseek") {
		t.Fatal("the worker's own stop opened an outage window")
	}
}

// The resume (redesign 4): a worker restarting with a trial attempt
// started voids it, harvested with the void outcome to be reported, never
// staged or run again. Reversed: an attempt not yet started resumes as
// ever, and an ordinary job's running record goes on.
func TestTrialResumeVoidsAStartedAttempt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		iso     string
		started bool
		void    bool
	}{"started": {IsolationTrial, true, true}, "not started": {IsolationTrial, false, false}, "ordinary": {"", true, false}} {
		r, err := NewRunner(Runner{Now: (&gateClock_internal{sec: 1600}).now, Sleep: noSleep_internal, Host: "vision", RootDir: t.TempDir(), Sprint: &cr2Sprint{}, Wall: &gateWall_internal{}, DefaultHarness: &ScriptHarness{}, Warn: func(string) {}})
		if err != nil {
			t.Fatal(err)
		}
		rec := JobRecord{Epoch: 3, Consumer: "p1.w1", Kind: "work", Row: "vision.ds", Gen: 2, State: JobRunning, StartedAt: 1500, DeadlineAt: 2400, Isolation: tc.iso, TrialStarted: tc.started && tc.iso != ""}
		jobDir := filepath.Join(r.RootDir, "jobs", rec.Consumer)
		if err := os.MkdirAll(filepath.Join(jobDir, "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeReceipt_internal(jobDir, TakeInfo{Consumer: rec.Consumer, Kind: "work", Model: "m1", Deadline: 900, CommitName: testCommitName, CommitEmail: testCommitEmail, Gen: 2, Epoch: 3}); err != nil {
			t.Fatal(err)
		}
		p := prepared_internal{launch_internal: launch_internal{ctx: context.Background(), c: ConsumerSummary{ID: rec.Consumer, Gen: 2}, resume: &rec}}
		r.prepareResume_internal(NextResponse{Epoch: 3, Row: "vision.ds"}, &p)
		void := p.rec.State == JobHarvested && p.rec.Outcome.Result == "fail" && card.Void(p.rec.Outcome.Reason) && !p.stage && !p.end
		if void != tc.void {
			t.Errorf("%s: state %s outcome %+v stage %v end %v, want void %v", name, p.rec.State, p.rec.Outcome, p.stage, p.end, tc.void)
		}
		if !tc.void && p.rec.State != JobStaged {
			t.Errorf("%s: resumed at %s, want staged to run again", name, p.rec.State)
		}
	}
}
