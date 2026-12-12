package worker

import (
	"net/http"
	"net/http/httptest"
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
