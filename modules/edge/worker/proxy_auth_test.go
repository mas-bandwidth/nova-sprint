package worker

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// authProxy_internal is a one-route proxy whose upstream counts the requests
// that reach it and answers 503, so a forwarded request's job is recorded.
func authProxy_internal(reached *int) *KeyProxy {
	return &KeyProxy{Routes: map[string]ProxyRoute{"deepseek": {Name: "deepseek", UpstreamURL: "https://api.deepseek.com", AllowedHosts: []string{"api.deepseek.com"}, Key: func() (string, error) { return "sk-live", nil }}},
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			*reached++
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
		})}
}

// The key proxy refuses (401) every request whose key does not carry its
// job's MAC under this process's secret, before routing: another login on
// the host that reaches the loopback port cannot spend the routes' keys.
// The old fixed placeholder, a wrong MAC, a truncated one and no key at all
// are refused and never reach the upstream.
func TestKeyProxyRefusesRequestsWithoutTheProcessToken(t *testing.T) {
	t.Parallel()
	mac := jobMAC_internal("p1.w1")
	wrong := strings.Repeat("0", proxyMACLen_internal)
	if wrong == mac {
		wrong = strings.Repeat("1", proxyMACLen_internal)
	}
	for _, tc := range []struct{ name, header, value string }{
		{"no key", "", ""},
		{"old placeholder", "Authorization", "Bearer " + ProxyPlaceholderKey + "-p1.w1"},
		{"bare placeholder", "Authorization", "Bearer " + ProxyPlaceholderKey},
		{"old placeholder in x-api-key", "X-Api-Key", ProxyPlaceholderKey + "-p1.w1"},
		{"wrong token", "Authorization", "Bearer " + ProxyPlaceholderKey + "-" + wrong + "-p1.w1"},
		{"wrong token in x-api-key", "X-Api-Key", ProxyPlaceholderKey + "-" + wrong + "-p1.w1"},
		{"short token", "Authorization", "Bearer " + ProxyPlaceholderKey + "-" + mac[:proxyMACLen_internal-1] + "-p1.w1"},
		{"token without bearer", "Authorization", ProxyKey("p1.w1")},
		{"a real key", "Authorization", "Bearer sk-live"},
	} {
		reached := 0
		p := authProxy_internal(&reached)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7000/deepseek/v1/chat/completions", strings.NewReader(`{}`))
		if tc.header != "" {
			req.Header.Set(tc.header, tc.value)
		}
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "proxy refused") {
			t.Errorf("%s: code %d body %q, want 401 proxy refused", tc.name, rec.Code, rec.Body.String())
		}
		if reached != 0 {
			t.Errorf("%s: reached the upstream %d times, want never", tc.name, reached)
		}
		if strings.Contains(rec.Body.String(), mac) || strings.Contains(rec.Body.String(), hex.EncodeToString(proxySecret_internal)) {
			t.Errorf("%s: the refusal quotes a job's MAC or the proxy secret", tc.name)
		}
	}
}

// With the process's key (ProxyKey), in Authorization or x-api-key, the
// request is forwarded with the real key and its job recorded as before.
func TestKeyProxyForwardsTheProcessTokenAndRecordsTheJob(t *testing.T) {
	t.Parallel()
	for _, header := range []string{"Authorization", "X-Api-Key"} {
		reached := 0
		p := authProxy_internal(&reached)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7000/deepseek/v1/chat/completions", strings.NewReader(`{}`))
		v := ProxyKey("p1.w1")
		if header == "Authorization" {
			v = "Bearer " + v
		}
		req.Header.Set(header, v)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || reached != 1 {
			t.Errorf("%s: code %d, reached %d, want the upstream's 503 once", header, rec.Code, reached)
		}
		if got := p.ConsumeStatus("p1.w1"); got != http.StatusServiceUnavailable {
			t.Errorf("%s: job p1.w1 status %d, want 503 recorded", header, got)
		}
	}
}

// The secret is 256 random bits and never in a key; ProxyKey carries its
// job's 128-bit MAC, and the wall's key pattern admits the key while
// refusing the bare placeholder.
func TestProxyKeyCarriesA128BitToken(t *testing.T) {
	t.Parallel()
	if len(proxySecret_internal) < 32 || proxyMACLen_internal*4 < 128 || len(jobMAC_internal("p1.w1")) != proxyMACLen_internal {
		t.Fatalf("secret %d bytes, MAC %d hex digits: want >= 32 bytes and %d hex digits (>= 128 bits)", len(proxySecret_internal), len(jobMAC_internal("p1.w1")), proxyMACLen_internal)
	}
	if bytes.Equal(newProxySecret_internal(), proxySecret_internal) {
		t.Errorf("two secrets are equal: not random")
	}
	k := ProxyKey("p1.w1")
	if !strings.Contains(k, jobMAC_internal("p1.w1")) || !proxyKey_internal.MatchString(k) {
		t.Errorf("ProxyKey %q does not carry its job's MAC or fails the wall's pattern", k)
	}
	if want := ProxyPlaceholderKey + "-" + jobMAC_internal("p1.w1") + "-p1.w1"; k != want || strings.Contains(k, hex.EncodeToString(proxySecret_internal)) {
		t.Errorf("ProxyKey %q, want exactly %q (placeholder, the job's MAC, the job), never the secret", k, want)
	}
	if proxyKey_internal.MatchString(ProxyPlaceholderKey + "-p1.w1") {
		t.Errorf("the wall's pattern admits the old placeholder")
	}
	if job, ok := keyJob_internal(ProxyKey("p1.w1@h:x-y")); !ok || job != "p1.w1@h:x-y" {
		t.Errorf("keyJob = %q %v, want the consumer back", job, ok)
	}
}
