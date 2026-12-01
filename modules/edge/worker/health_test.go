package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ProbeRoute is the worker's own request to a provider: a GET of its
// models list through the route's upstream with the provider's health key,
// never the attempts' key (x-api-key for anthropic, a bearer otherwise).
// Up: any answer under 500 but 429. Down: 5xx, 429, a transport error, a
// missing health key, no such route. A route with no health key is not
// probed at all (ErrNoHealthKey), nothing sent.
func TestProbeRoute(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []*http.Request
	status, terr := http.StatusOK, error(nil)
	p := &KeyProxy{
		Routes: map[string]ProxyRoute{
			"deepseek":  {Name: "deepseek", UpstreamURL: "https://api.deepseek.com", AllowedHosts: []string{"api.deepseek.com"}, Key: func() (string, error) { return "sk-attempts", nil }, HealthKey: func() (string, error) { return "sk-1", nil }},
			"anthropic": {Name: "anthropic", UpstreamURL: "https://api.anthropic.com", AllowedHosts: []string{"api.anthropic.com"}, API: "anthropic", Key: func() (string, error) { return "sk-attempts", nil }, HealthKey: func() (string, error) { return "sk-ant", nil }},
			"nokey":     {Name: "nokey", UpstreamURL: "https://api.nokey.com", AllowedHosts: []string{"api.nokey.com"}, Key: func() (string, error) { return "sk-attempts", nil }, HealthKey: func() (string, error) { return "", nil }},
			"shared":    {Name: "shared", UpstreamURL: "https://api.shared.com", AllowedHosts: []string{"api.shared.com"}, Key: func() (string, error) { return "sk-attempts", nil }},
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
		t.Fatalf("a missing health key: %v, %d requests, want down with none sent", err, len(seen)-n)
	}
	if err := p.ProbeRoute(ctx, "shared"); !errors.Is(err, ErrNoHealthKey) || len(seen) != n {
		t.Fatalf("no health key apart from the attempts': %v, %d requests, want ErrNoHealthKey and none sent", err, len(seen)-n)
	}
	for _, r := range seen {
		if strings.Contains(r.Header.Get("Authorization")+r.Header.Get("X-Api-Key"), "sk-attempts") {
			t.Fatalf("a probe sent the attempts' key: %v", r.Header)
		}
	}
	// SetRoutes takes the health key from <KEY>_HEALTH when the
	// environment holds it, and none otherwise
	env := map[string]string{"DS_KEY": "sk-attempts", "DS_KEY_HEALTH": "sk-h", "ZAI_KEY": "sk-z"}
	q := NewKeyProxy([]Provider{{Name: "deepseek", Upstream: "https://api.deepseek.com", Host: "api.deepseek.com", Key: "DS_KEY"}, {Name: "zai", Upstream: "https://api.z.ai", Host: "api.z.ai", Key: "ZAI_KEY"}},
		func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if hk := q.Routes["deepseek"].HealthKey; hk == nil {
		t.Fatal("DS_KEY_HEALTH: no health key")
	} else if k, _ := hk(); k != "sk-h" {
		t.Fatalf("the health key %q", k)
	}
	if q.Routes["zai"].HealthKey != nil {
		t.Fatal("no ZAI_KEY_HEALTH: a health key")
	}
	if err := p.ProbeRoute(ctx, "zai"); err == nil {
		t.Fatal("no such route: up")
	}
}

// The worker's gate across probes: a window opens at the probe that finds
// a provider down and closes at the one that finds it up; a probe within
// HealthEvery of the last is not made; each probe is bounded by
// ProbeTimeout; a provider with no health key is not probed; a probe the
// worker's stopping cut short opens nothing. Without probes, the failures
// the proxy saw from every job put a provider down at observedFailures in
// a row, until an answer or observedFor after the last.
func TestProviderHealthGate(t *testing.T) {
	t.Parallel()
	sec := int64(1000)
	r := &Runner{Now: func() time.Time { return time.Unix(sec, 0) }, Health: &ProviderHealth{},
		Proxy:   NewKeyProxy([]Provider{{Name: "deepseek", Upstream: "https://api.deepseek.com", Host: "api.deepseek.com"}, {Name: "zai", Upstream: "https://api.z.ai", Host: "api.z.ai"}}, func(string) (string, bool) { return "sk", true }),
		RootDir: t.TempDir(), Warn: func(string) {}}
	down, calls := false, 0
	r.ProbeProvider = func(ctx context.Context, name string) error {
		if name == "zai" {
			return ErrNoHealthKey
		}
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
	if !r.providerDown_internal("deepseek") || r.providerDown_internal("zai") {
		t.Fatal("down at 1060: not recorded, or zai (unprobed) down")
	}
	probe(1090, false) // within HealthEvery: not made
	if calls != 2 || !r.providerDown_internal("deepseek") {
		t.Fatalf("a probe within HealthEvery: %d calls", calls)
	}
	probe(1120, false) // closes [1060, 1120]
	if r.providerDown_internal("deepseek") {
		t.Fatal("up at 1120: still down")
	}
	if ws := r.Health.windows["deepseek"]; len(ws) != 1 || ws[0] != (healthWindow_internal{1060, 1120}) || len(r.Health.windows["zai"]) != 0 {
		t.Fatalf("windows %+v", r.Health.windows)
	}
	// zai, with no health key: the failures seen from every job
	at := func(n int64) time.Time { return time.Unix(n, 0) }
	r.Health.Observe("zai", false, at(1200))
	r.Health.Observe("zai", false, at(1201))
	if sec = 1202; r.providerDown_internal("zai") {
		t.Fatal("two failures: down")
	}
	r.Health.Observe("zai", false, at(1202))
	if !r.providerDown_internal("zai") {
		t.Fatal("three failures in a row: up")
	}
	if sec = 1202 + int64(observedFor/time.Second); r.providerDown_internal("zai") {
		t.Fatal("observedFor after the last failure: still down")
	}
	for i := range 3 {
		r.Health.Observe("zai", false, at(sec+int64(i)))
	}
	r.Health.Observe("zai", true, at(sec+3))
	if r.providerDown_internal("zai") {
		t.Fatal("an answer after the failures: still down")
	}
	// a trial run's proxy tells the gate nothing (the attempt's traffic
	// never decides the provider's health); the worker's own proxy's
	// requests (every other job's) do
	var heard []string
	parent := trialProxy_internal(http.StatusServiceUnavailable, "application/json", `{}`)
	parent.OnUpstream = func(route string, ok bool) { heard = append(heard, fmt.Sprintf("%s %v", route, ok)) }
	run := &KeyProxy{Strict: true, Parent: parent}
	run.Bind("p1.w1", "p1.w1.secret")
	run.ServeHTTP(httptest.NewRecorder(), trialRequest_internal(http.MethodPost, "/v1/chat/completions", "p1.w1.secret"))
	if len(heard) != 0 {
		t.Fatalf("a trial run's request was heard: %q", heard)
	}
	parent.Strict = false
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:1/deepseek/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+ProxyKey("p2.w1"))
	parent.ServeHTTP(httptest.NewRecorder(), req)
	if len(heard) != 1 || heard[0] != "deepseek false" {
		t.Fatalf("an ordinary job's request heard as %q", heard)
	}
	// with a health key the failures seen decide nothing
	keyed := &Runner{Now: r.Now, Health: &ProviderHealth{}, Proxy: &KeyProxy{Routes: map[string]ProxyRoute{"deepseek": {Name: "deepseek", HealthKey: func() (string, error) { return "h", nil }}}}}
	for range 3 {
		keyed.Health.Observe("deepseek", false, keyed.Now())
	}
	if keyed.providerDown_internal("deepseek") {
		t.Fatal("a provider with a health key put down by the failures seen")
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

// The resume: a worker restarting with a trial attempt started and its
// head not collected gives it to the store (nova-sprint release: scored a
// fail with its start's cursor, back free without it), never staged or run
// again; one whose head was collected (harvested) goes on to be judged on
// it. Reversed: an attempt not yet started resumes as ever, and an
// ordinary job's running record goes on.
func TestTrialResumeScoresAStartedAttempt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		iso      string
		started  bool
		state    string
		released bool
		want     string
	}{
		"started":     {IsolationTrial, true, JobRunning, true, ""},
		"collected":   {IsolationTrial, true, JobHarvested, false, JobHarvested},
		"not started": {IsolationTrial, false, JobRunning, false, JobStaged},
		"ordinary":    {"", false, JobRunning, false, JobStaged},
	} {
		sp := &cr2Sprint{}
		r, err := NewRunner(Runner{Now: (&gateClock_internal{sec: 1600}).now, Sleep: noSleep_internal, Host: "vision", RootDir: t.TempDir(), Sprint: sp, Wall: &gateWall_internal{}, DefaultHarness: &ScriptHarness{}, Warn: func(string) {}})
		if err != nil {
			t.Fatal(err)
		}
		rec := JobRecord{Epoch: 3, Consumer: "p1.w1", Kind: "work", Row: "vision.ds", Gen: 2, State: tc.state, StartedAt: 1500, DeadlineAt: 2400, Isolation: tc.iso, TrialStarted: tc.started}
		if tc.state == JobHarvested {
			rec.Outcome = Outcome{Result: "ok", Head: testCommitSHA}
		}
		jobDir := filepath.Join(r.RootDir, "jobs", rec.Consumer)
		if err := os.MkdirAll(filepath.Join(jobDir, "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeReceipt_internal(jobDir, TakeInfo{Consumer: rec.Consumer, Kind: "work", Model: "m1", Deadline: 900, CommitName: testCommitName, CommitEmail: testCommitEmail, Gen: 2, Epoch: 3}); err != nil {
			t.Fatal(err)
		}
		p := prepared_internal{launch_internal: launch_internal{ctx: context.Background(), c: ConsumerSummary{ID: rec.Consumer, Gen: 2}, resume: &rec}}
		r.prepareResume_internal(NextResponse{Epoch: 3, Row: "vision.ds"}, &p)
		sp.mu.Lock()
		released := len(sp.releases) == 1
		sp.mu.Unlock()
		if released != tc.released || p.end != tc.released || (!tc.released && p.rec.State != tc.want) {
			t.Errorf("%s: released %v end %v state %s, want released %v (else %s)", name, released, p.end, p.rec.State, tc.released, tc.want)
		}
		if name == "collected" && p.rec.Outcome.Head != testCommitSHA {
			t.Errorf("collected: the head %q, want it judged", p.rec.Outcome.Head)
		}
	}
}
