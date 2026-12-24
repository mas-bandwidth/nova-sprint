package worker

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Each job's proxy key is its own: a job that holds its key cannot make
// another job's by changing the name in it, so it can neither spend the
// routes as another job nor record or clear another job's provider status
// (follow-up (a) of #879's cold read: the per-process token let any job
// name any other).
func TestKeyProxyRefusesAJobsKeyRenamedToAnotherJob(t *testing.T) {
	t.Parallel()
	own := ProxyKey("p1.w1")
	forged := strings.TrimSuffix(own, "p1.w1") + "p2.w1"
	for _, header := range []string{"Authorization", "X-Api-Key"} {
		reached := 0
		p := authProxy_internal(&reached)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7000/deepseek/v1/chat/completions", strings.NewReader(`{}`))
		v := forged
		if header == "Authorization" {
			v = "Bearer " + v
		}
		req.Header.Set(header, v)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || reached != 0 {
			t.Errorf("%s: p1.w1's key renamed to p2.w1: code %d, reached %d, want 401 and the upstream never reached", header, rec.Code, reached)
		}
		if got := p.ConsumeStatus("p2.w1"); got != 0 {
			t.Errorf("%s: p2.w1's status %d was recorded by p1.w1's key, want none", header, got)
		}
	}
}

// Two jobs' keys differ in more than the name: the part before it is the
// job's own, and neither job's key is a prefix of what another job needs.
func TestProxyKeysDifferPerJob(t *testing.T) {
	t.Parallel()
	a, b := ProxyKey("p1.w1"), ProxyKey("p2.w1")
	if strings.TrimSuffix(a, "p1.w1") == strings.TrimSuffix(b, "p2.w1") {
		t.Errorf("p1.w1 and p2.w1 share their key's secret part %q: one job can name another", strings.TrimSuffix(a, "p1.w1"))
	}
	if ProxyKey("p1.w1") != a {
		t.Errorf("ProxyKey is not stable for one job in one process")
	}
}

// A key another job forged cannot clear a job's provider status either: an
// answer the upstream gives the forged request never ends p2.w1's failure.
func TestKeyProxyARenamedKeyCannotClearAnotherJobsStatus(t *testing.T) {
	t.Parallel()
	reached := 0
	p := &KeyProxy{Routes: map[string]ProxyRoute{"deepseek": {Name: "deepseek", UpstreamURL: "https://api.deepseek.com", AllowedHosts: []string{"api.deepseek.com"}, Key: func() (string, error) { return "sk-live", nil }}},
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			reached++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
		})}
	p.RecordStatus("p2.w1", http.StatusTooManyRequests)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7000/deepseek/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSuffix(ProxyKey("p1.w1"), "p1.w1")+"p2.w1")
	p.ServeHTTP(httptest.NewRecorder(), req)
	if got := p.ConsumeStatus("p2.w1"); got != http.StatusTooManyRequests || reached != 0 {
		t.Errorf("p2.w1's 429 after p1.w1's renamed key: %d (upstream reached %d times), want it kept and the upstream never reached", got, reached)
	}
}

// A run's key and status are its own, not its consumer id's: a later gen,
// attempt or epoch of the same consumer is another name at the proxy, and
// the harness is given its run's key.
func TestAProxyKeyIsPerRun(t *testing.T) {
	t.Parallel()
	run := Job{Consumer: "p1.w1", Epoch: 2, Gen: 3, Attempt: 1}
	if got, want := ProxyKey(proxyJob_internal(run)), ProxyPlaceholderKey+"-"+jobMAC_internal("p1.w1@e2.g3.a1")+"-p1.w1@e2.g3.a1"; got != want || !proxyKey_internal.MatchString(got) {
		t.Fatalf("the run's key %q, want %q, admitted by the wall's pattern", got, want)
	}
	for _, later := range []Job{{Consumer: "p1.w1", Epoch: 2, Gen: 4, Attempt: 1}, {Consumer: "p1.w1", Epoch: 2, Gen: 3, Attempt: 2}, {Consumer: "p1.w1", Epoch: 3, Gen: 3, Attempt: 1}} {
		if proxyJob_internal(later) == proxyJob_internal(run) {
			t.Errorf("%+v goes by the same proxy name as %+v", later, run)
		}
		reached := 0
		p := authProxy_internal(&reached)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7000/deepseek/v1/chat/completions", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+ProxyKey(proxyJob_internal(run)))
		p.ServeHTTP(httptest.NewRecorder(), req)
		if got := p.ConsumeStatus(proxyJob_internal(later)); got != 0 {
			t.Errorf("the earlier run's key recorded %d for %+v, want none", got, later)
		}
		if got := p.ConsumeStatus(proxyJob_internal(run)); got != http.StatusServiceUnavailable {
			t.Errorf("the run's own status %d, want 503", got)
		}
	}
	_, env := (&ClaudeHarness{Proxied: true}).Command(Job{Consumer: "p1.w1", Epoch: 2, Gen: 3, Attempt: 1, Model: "ollama/qwen3:8b", Row: "amd-1", JobDir: "/w/j", ProxyAddr: "127.0.0.1:4000", Routes: []string{"ollama"}})
	if !slices.Contains(env, "ANTHROPIC_AUTH_TOKEN="+ProxyKey(proxyJob_internal(run))) {
		t.Errorf("the claude harness was not given its run's key")
	}
}
