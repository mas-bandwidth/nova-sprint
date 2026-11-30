package worker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const ProxyPlaceholderKey = "nova-proxy-placeholder"

// ProxyKey is the placeholder key a job's harness is given: the proxy
// swaps it for the route's real key, and reads the job from it, so a
// provider status is the job's that made the request.
func ProxyKey(consumer string) string { return ProxyPlaceholderKey + "-" + consumer }

type (
	ProxyRoute struct {
		Name, UpstreamURL string
		AllowedHosts      []string
		Key               func() (string, error)
		// API is how the key is sent: "anthropic" in x-api-key, else
		// Authorization: Bearer. NoKey: the provider takes none (a local
		// model), and none is sent.
		API   string
		NoKey bool
		// HealthKey is the provider's health key, a key of its own apart
		// from the attempts' (the key's name with _HEALTH, when the worker's
		// environment holds it): the only key the health probe sends, so the
		// probe never shares the attempts' key or rate limit. nil: none.
		HealthKey func() (string, error)
	}
	KeyProxy struct {
		Routes     map[string]ProxyRoute
		Transport  http.RoundTripper
		rmu        sync.RWMutex // Routes, replaced by SetRoutes while requests are served
		mu         sync.Mutex
		tick       int                        // numbers each request sent and each status recorded, in the order they happen
		lastStatus map[string]status_internal // per job (ProxyKey's consumer)
		// bound are the trial runs' idents (Bind), each to its consumer.
		bound map[string]string
		// Strict: a trial's proxy. It serves only a request carrying a
		// bound ident, a POST to an inference endpoint
		// (trialPathAllowed_internal); anything else is refused, 403, with
		// no status recorded. Parent: the proxy whose routes and transport
		// it uses (nil: its own).
		Strict bool
		Parent *KeyProxy
		// OnUpstream hears each upstream request's outcome by route (ok:
		// answered; else 402, 429, 5xx or no answer): the worker's provider
		// health, which only gates the deal of a trial card.
		OnUpstream func(route string, ok bool)
		// A trial run's proxy is bound to its card: Route the only route it
		// serves, Model the only model a request body may name (its
		// "model", the card's model or its part after the route); at most
		// MaxRequests requests and MaxTokens tokens (the usage its
		// responses report) in the run, then every request is refused
		// (0: no cap). runRequests and runTokens are the run's so far.
		Route, Model string
		MaxRequests  int
		MaxTokens    int64
		runRequests  int
		runTokens    int64
	}
	// status_internal is a job's provider status and the tick it was recorded at.
	status_internal struct{ code, at int }
)

// maxBody_internal is the most of one response body the proxy passes on.
const maxBody_internal = 16 << 20

// observe_internal tells the proxy's OnUpstream (the worker's provider
// health) what an upstream request to route came to: answered, or failed
// (402, 429, 5xx, no answer). A trial run's proxy tells nothing.
func (p *KeyProxy) observe_internal(route string, ok bool) {
	if p != nil && p.Parent != nil {
		return // a trial run's traffic is the attempt's: it never decides the provider's health
	}
	if p != nil && p.OnUpstream != nil {
		p.OnUpstream(route, ok)
	}
}

// RecordStatus keeps code as job's last provider status: a failure (402,
// 429, 5xx, a response cut short as 502). An answered request ends it only
// when that request was sent after it (answered_internal).
func (p *KeyProxy) RecordStatus(job string, code int) {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.lastStatus == nil {
			p.lastStatus = map[string]status_internal{}
		}
		p.tick++
		p.lastStatus[job] = status_internal{code, p.tick}
	}
}

// ConsumeStatus is job's last provider status, forgotten once read.
func (p *KeyProxy) ConsumeStatus(job string) int {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		code := p.lastStatus[job].code
		delete(p.lastStatus, job)
		return code
	}
	return 0
}

// sent_internal numbers a request as it is sent upstream.
func (p *KeyProxy) sent_internal() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tick++
	return p.tick
}

// answered_internal ends job's failure when the request now answered was
// sent after the failure was recorded: the harness got past it. A request
// sent before the failure and answered after it says nothing of the kind
// (two requests in flight: one is cut and the harness dies, the other's
// answer arrives), and the failure stands.
func (p *KeyProxy) answered_internal(job string, sent int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.lastStatus[job]; ok && s.at < sent {
		delete(p.lastStatus, job)
	}
}

// identOf_internal is the ident a request's placeholder key names ("" for
// the bare placeholder), sent as a Bearer token or, by an Anthropic client,
// in x-api-key.
func identOf_internal(r *http.Request) string {
	if id, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "+ProxyKey("")); ok {
		return id
	}
	id, _ := strings.CutPrefix(r.Header.Get("X-Api-Key"), ProxyKey(""))
	return id
}

// Bind ties ident (a trial run's whole ProxyToken) to consumer job: a
// Strict proxy serves only bound idents. Unbind ends every ident of job.
func (p *KeyProxy) Bind(job, ident string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bound == nil {
		p.bound = map[string]string{}
	}
	p.bound[ident] = job
}

// Unbind ends every binding of consumer job (Bind).
func (p *KeyProxy) Unbind(job string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for ident, j := range p.bound {
		if j == job {
			delete(p.bound, ident)
		}
	}
}

// jobOf_internal is the job a request records its status for, and whether
// it carries a bound ident: the bound consumer of its whole ident (a
// consumer id may hold dots, p.w1: an ident is never split), else the
// ident itself, unbound.
func (p *KeyProxy) jobOf_internal(r *http.Request) (string, bool) {
	ident := identOf_internal(r)
	if p == nil {
		return ident, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if job, ok := p.bound[ident]; ok {
		return job, true
	}
	return ident, false
}

// maxTrialBody_internal is the most of a trial request's body the run's
// proxy reads to check its model.
const maxTrialBody_internal = 32 << 20

// runRefusal_internal is why a trial run's proxy refuses r to route ("" to
// serve it): another route than the card's, a body naming another model
// than the card's, or the run's request or token cap reached. The body is
// read (within maxTrialBody_internal) and put back for the forward.
func (p *KeyProxy) runRefusal_internal(r *http.Request, route string) string {
	if p.Route != "" && route != p.Route {
		return fmt.Sprintf("a trial run reaches only its card's route %s, not %s", p.Route, route)
	}
	if p.Model != "" {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxTrialBody_internal+1))
		if err != nil || len(body) > maxTrialBody_internal {
			return "a trial request's body could not be read within its cap"
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var head struct {
			Model string `json:"model"`
		}
		_, short, _ := strings.Cut(p.Model, "/")
		if json.Unmarshal(body, &head) != nil || (head.Model != p.Model && head.Model != short) {
			return fmt.Sprintf("a trial run's requests name only its card's model %s, not %q", p.Model, head.Model)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.MaxRequests > 0 && p.runRequests >= p.MaxRequests:
		return fmt.Sprintf("the trial run's %d requests are spent", p.MaxRequests)
	case p.MaxTokens > 0 && p.runTokens >= p.MaxTokens:
		return fmt.Sprintf("the trial run's %d tokens are spent", p.MaxTokens)
	}
	p.runRequests++
	return ""
}

// usageTokens_internal finds a response's reported usage: the most each
// count reached (a stream repeats them, cumulative).
var usageTokens_internal = regexp.MustCompile(`"(input_tokens|output_tokens|prompt_tokens|completion_tokens|total_tokens|cache_creation_input_tokens|cache_read_input_tokens)"\s*:\s*([0-9]+)`)

// usage_internal is one response's token count as its bytes pass: Add each
// chunk, Total at the end (its total_tokens, else the sum of the others).
type usage_internal struct {
	tail []byte
	max  map[string]int64
}

func (u *usage_internal) Add(b []byte) {
	u.tail = append(u.tail[max(0, len(u.tail)-128):], b...)
	if u.max == nil {
		u.max = map[string]int64{}
	}
	for _, m := range usageTokens_internal.FindAllSubmatch(u.tail, -1) {
		if n, err := strconv.ParseInt(string(m[2]), 10, 64); err == nil && n > u.max[string(m[1])] {
			u.max[string(m[1])] = n
		}
	}
}

func (u *usage_internal) Total() int64 {
	if t := u.max["total_tokens"]; t > 0 {
		return t
	}
	var n int64
	for k, v := range u.max {
		if k != "total_tokens" {
			n += v
		}
	}
	return n
}

// trialEndpoints_internal are the provider endpoints a trial's harness
// calls (opencode's openai-compatible chat, Anthropic's messages and their
// token count): nothing else, no file, batch or other storage or management
// API, reaches a provider from a trial.
var trialEndpoints_internal = []string{"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens"}

// trialPathAllowed_internal: a trial's request is a POST to an inference
// endpoint.
func trialPathAllowed_internal(r *http.Request) bool {
	return r.Method == http.MethodPost && slices.Contains(trialEndpoints_internal, r.URL.Path)
}
func (p *KeyProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route, ok := p.resolveRoute_internal(r)
	if !ok {
		http.Error(w, "proxy refused: no route for this request: the harness's base URL is /<provider>/v1 for a --providers route", http.StatusBadGateway)
		return
	}
	job, bound := p.jobOf_internal(r)
	if p.Strict && (!bound || !trialPathAllowed_internal(r)) {
		// a trial reaches only the inference endpoints, with its own run's
		// ident; the refusal records nothing
		http.Error(w, "proxy refused: a trial's harness reaches only "+strings.Join(trialEndpoints_internal, ", ")+" by POST, with its own run's key", http.StatusForbidden)
		return
	}
	if p.Strict {
		if why := p.runRefusal_internal(r, route.Name); why != "" {
			http.Error(w, "proxy refused: "+why, http.StatusForbidden)
			return
		}
	}
	u, targetHost, err := resolveTargetURL_internal(route, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !hostAllowed_internal(targetHost, route.AllowedHosts) {
		http.Error(w, fmt.Sprintf("proxy refused: host %s is not on policy's egress allowlist for route %s: add %s to the route allowlist in policy", targetHost, route.Name, targetHost), http.StatusForbidden)
		return
	}
	var key string
	var keyErr error
	if route.Key != nil {
		key, keyErr = route.Key()
		key = strings.TrimSpace(key)
	}
	if key == "" && !route.NoKey {
		cause := "no key source configured"
		if keyErr != nil {
			cause = keyErr.Error()
		} else if route.Key != nil {
			cause = "the key source returned an empty key"
		}
		p.RecordStatus(job, http.StatusServiceUnavailable) // the worker's own evidence: its key is missing
		http.Error(w, fmt.Sprintf("proxy refused: missing API key for route %s: %s", route.Name, edge.RedactN(cause, edge.FailureMax)), http.StatusServiceUnavailable)
		return
	}
	p.forward_internal(w, r, u, route.Name, route.API, key, job)
}

// resolveRoute_internal is the request's route: the first path segment when
// it names a route (ProxyBaseURL: the harness's base URL is /<provider>/v1,
// and the segment is cut from the path forwarded), else the one route there
// is.
func (p *KeyProxy) resolveRoute_internal(r *http.Request) (ProxyRoute, bool) {
	if p == nil {
		return ProxyRoute{}, false
	}
	if p.Parent != nil {
		return p.Parent.resolveRoute_internal(r)
	}
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	if len(p.Routes) == 0 {
		return ProxyRoute{}, false
	}
	first, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if route, ok := p.Routes[first]; ok && first != "" {
		r.URL.Path = "/" + rest
		return route, true
	}
	if len(p.Routes) == 1 && first == "v1" {
		for _, v := range p.Routes {
			return v, true
		}
	}
	return ProxyRoute{}, false
}

// ProxyBaseURL is the OpenAI-shaped base URL a harness inside the wall is
// given for model: the proxy at addr, the route of the model's provider
// prefix, /v1 (a model with no prefix takes the default route).
func ProxyBaseURL(addr, model string) string {
	base := strings.TrimSuffix(addr, "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	if provider, _, ok := strings.Cut(model, "/"); ok && provider != "" {
		base += "/" + provider
	}
	return base + "/v1"
}

// ProxyRouteURL is provider's route on the proxy at addr without /v1: the
// base an Anthropic client is given (it appends /v1/messages itself).
func ProxyRouteURL(addr, provider string) string {
	return strings.TrimSuffix(ProxyBaseURL(addr, provider+"/"), "/v1")
}

// Provider is one route of the key proxy as a flag or a nova-config
// provider record gives it: the model prefix it serves, the upstream it
// forwards to (and that URL's host, the one host it may reach), the name of
// the environment variable holding its key ("" for a provider that takes
// none), and its api (openai or anthropic: the wire protocol, and how the
// key is sent; a --providers entry's optional :anthropic or :openai tag).
type Provider struct{ Name, Upstream, Host, Key, API string }

// ProviderRecord is the route of one enabled nova-config provider record,
// or a refusal naming the nova-config verb that fixes it. A url ending in
// /v1 loses it: the harness's request path carries /v1.
func ProviderRecord(name, rawURL, api, key string) (Provider, error) {
	p := Provider{Name: name, Upstream: strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(rawURL), "/"), "/v1"), Key: key, API: cmp.Or(api, "openai")}
	u, err := url.Parse(p.Upstream)
	switch {
	case !providerName_internal.MatchString(name):
		return Provider{}, fmt.Errorf("worker refused: nova-config provider %q is not a provider prefix (lowercase letters, digits, '.', '_', '-'): add it as its models' provider/model prefix names it (nova-config provider add <name> --url <url> --api openai|anthropic --key <SECRET_NAME>) and remove this one", edge.Redact(name))
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil:
		return Provider{}, fmt.Errorf("worker refused: nova-config provider %s url %q is not an http(s) URL with a host and no credentials: nova-config provider set %s --url <its API base URL> --actor <you> --reason <why>", name, edge.Redact(rawURL), name)
	case p.API != "openai" && p.API != "anthropic":
		return Provider{}, fmt.Errorf("worker refused: nova-config provider %s api %q is neither openai nor anthropic: nova-config provider set %s --api openai|anthropic --actor <you> --reason <why>", name, edge.Redact(api), name)
	case key != "" && !keyName_internal.MatchString(key):
		return Provider{}, fmt.Errorf("worker refused: nova-config provider %s key %q is not an environment variable name: nova-config provider set %s --key <SECRET_NAME> --actor <you> --reason <why>", name, edge.Redact(key), name)
	}
	p.Host = u.Hostname()
	return p, nil
}

var (
	providerName_internal = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	// proxyKey_internal is a placeholder key (ProxyKey): never a real one.
	proxyKey_internal    = regexp.MustCompile(`^` + regexp.QuoteMeta(ProxyPlaceholderKey) + `-[A-Za-z0-9._@:-]*$`)
	keyName_internal     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	safeModelID_internal = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*(\/[A-Za-z0-9][A-Za-z0-9_.:-]*)*$`)
	openAIOnlyProviders  = []string{"deepseek", "inception", "opencode", "openrouter", "openai", "paperinstruments"}
)

func providerAnthropicCompatible_internal(p Provider) bool {
	if p.API != "" {
		return p.API == "anthropic"
	}
	return !slices.Contains(openAIOnlyProviders, p.Name)
}

// ParseProviders reads --providers: <name>=<upstream url>@<KEY NAME>[:anthropic|openai],
// comma separated, e.g. deepseek=https://api.example.com@DEEPSEEK_API_KEY. The
// key's value is never a flag: the worker reads it from its environment,
// where nova-secrets exec put it.
func ParseProviders(s string) ([]Provider, error) {
	var out []Provider
	for _, spec := range SplitList(s) {
		name, rest, _ := strings.Cut(spec, "=")
		at := strings.LastIndex(rest, "@")
		if at < 0 {
			return nil, fmt.Errorf("worker refused: --providers entry %q is not <name>=<url>@<KEY>: write it as deepseek=<upstream url>@DEEPSEEK_API_KEY", edge.Redact(spec))
		}
		key, api, hasAPI := strings.Cut(rest[at+1:], ":")
		upstream := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(rest[:at]), "/"), "/v1")
		p := Provider{Name: name, Upstream: upstream, Key: key, API: api}
		u, err := url.Parse(p.Upstream)
		switch {
		case !providerName_internal.MatchString(p.Name):
			return nil, fmt.Errorf("worker refused: --providers name %q is not a provider prefix: use the provider of the models' provider/model ids", edge.Redact(p.Name))
		case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil:
			return nil, fmt.Errorf("worker refused: --providers %s upstream %q is not an http(s) URL with a host and no credentials: pass the provider's API base URL", p.Name, edge.Redact(rest[:at]))
		case !keyName_internal.MatchString(p.Key):
			return nil, fmt.Errorf("worker refused: --providers %s key %q is not an environment variable name: pass the name nova-secrets exec sets, e.g. DEEPSEEK_API_KEY", p.Name, edge.Redact(p.Key))
		case hasAPI && p.API != "anthropic" && p.API != "openai":
			return nil, fmt.Errorf("worker refused: --providers %s api %q is neither anthropic nor openai: use <name>=<url>@<KEY>[:anthropic|openai]", p.Name, edge.Redact(p.API))
		case slices.ContainsFunc(out, func(q Provider) bool { return q.Name == p.Name }):
			return nil, fmt.Errorf("worker refused: --providers names %s twice: name each provider once", p.Name)
		}
		p.Host = u.Hostname()
		out = append(out, p)
	}
	return out, nil
}

// NewKeyProxy is one route per provider, each forwarding only to its
// upstream's host with the key read from the environment at each request
// (lookup is os.LookupEnv in the binary).
func NewKeyProxy(providers []Provider, lookup func(string) (string, bool)) *KeyProxy {
	p := &KeyProxy{}
	p.SetRoutes(providers, lookup)
	return p
}

// SetRoutes replaces the proxy's routes, one per provider (a provider with
// no key name takes none), while it serves.
func (p *KeyProxy) SetRoutes(providers []Provider, lookup func(string) (string, bool)) {
	routes := map[string]ProxyRoute{}
	for _, pr := range providers {
		route := ProxyRoute{Name: pr.Name, UpstreamURL: pr.Upstream, AllowedHosts: []string{pr.Host}, API: pr.API, NoKey: pr.Key == ""}
		if !route.NoKey {
			route.Key = EnvKey(pr.Key, lookup)
			if v, ok := lookup(pr.Key + HealthKeySuffix); ok && strings.TrimSpace(v) != "" {
				route.HealthKey = EnvKey(pr.Key+HealthKeySuffix, lookup)
			}
		}
		routes[pr.Name] = route
	}
	p.rmu.Lock()
	defer p.rmu.Unlock()
	p.Routes = routes
}

// EnvKey is a route's key source: the variable name from the environment,
// or a refusal naming it and how it gets there.
func EnvKey(name string, lookup func(string) (string, bool)) func() (string, error) {
	return func() (string, error) {
		if v, ok := lookup(name); ok && strings.TrimSpace(v) != "" {
			return v, nil
		}
		//lint:ignore ST1005 the trailing ",..." is the rest of the seat's --only list
		return "", fmt.Errorf("%s is not in the worker's environment: grant it to this bench's seat (nova-secrets grant) and run the worker under nova-secrets exec --only %s,...", name, name)
	}
}

// HasRoute: the proxy forwards for provider name.
func (p *KeyProxy) HasRoute(name string) bool {
	if p == nil {
		return false
	}
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	_, ok := p.Routes[name]
	return ok
}

// RouteNames are the providers the proxy forwards for, sorted; nil for none.
func (p *KeyProxy) RouteNames() []string {
	if p == nil {
		return nil
	}
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	return slices.Sorted(maps.Keys(p.Routes))
}

// MissingKeys are the routes whose key is absent, one line each naming the
// key and its fix; none is nil.
func (p *KeyProxy) MissingKeys() []string {
	var out []string
	if p == nil {
		return nil
	}
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	for _, name := range slices.Sorted(maps.Keys(p.Routes)) {
		if route := p.Routes[name]; route.Key != nil {
			if _, err := route.Key(); err != nil {
				out = append(out, "provider "+name+": "+err.Error())
			}
		}
	}
	return out
}
func resolveTargetURL_internal(route ProxyRoute, r *http.Request) (*url.URL, string, error) {
	base, err := url.Parse(route.UpstreamURL)
	if err != nil {
		return nil, "", fmt.Errorf("proxy refused: invalid upstream URL %q for route %s: %s", edge.Redact(route.UpstreamURL), route.Name, edge.Redact(err.Error()))
	}
	if base.Scheme == "" || base.Host == "" {
		return nil, "", fmt.Errorf("proxy refused: invalid upstream URL %q for route %s: no scheme or host", edge.Redact(route.UpstreamURL), route.Name)
	}
	targetHost := base.Hostname() // the route's upstream, never a header's: a request cannot name another host
	joined := *base
	reqPath := r.URL.Path
	if !strings.HasPrefix(reqPath, "/") {
		reqPath = "/" + reqPath
	}
	joined.Path, joined.RawQuery = strings.TrimSuffix(base.Path, "/")+reqPath, r.URL.RawQuery
	return &joined, strings.ToLower(targetHost), nil
}
func hostAllowed_internal(host string, allowed []string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, a := range allowed {
		cand := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(a), "."))
		if hCand, _, err := net.SplitHostPort(cand); err == nil {
			cand = hCand
		}
		if h != "" && h == cand {
			return true
		}
	}
	return false
}
func (p *KeyProxy) forward_internal(w http.ResponseWriter, r *http.Request, target *url.URL, routeName, api, apiKey, job string) {
	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
	if err != nil {
		http.Error(w, "proxy refused: invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Accept-Encoding stays the transport's own: it asks for what it decodes
	// itself, so the harness is sent plain bytes; the harness's forwarded, a
	// cut body is a decompression error inside the harness.
	for k, vals := range r.Header {
		if !slices.Contains([]string{"AUTHORIZATION", "X-API-KEY", "X-NOVA-ROUTE", "X-TARGET-HOST", "HOST", "ACCEPT-ENCODING"}, strings.ToUpper(k)) {
			outReq.Header[k] = slices.Clone(vals)
		}
	}
	switch {
	case apiKey == "": // a provider that takes no key
	case api == "anthropic":
		outReq.Header.Set("X-Api-Key", apiKey)
	default:
		outReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	outReq.Host = target.Host
	sent := p.sent_internal()
	transport := p.Transport
	if transport == nil && p.Parent != nil {
		transport = p.Parent.Transport
	}
	resp, err := cmp.Or(transport, upstream_internal).RoundTrip(outReq)
	if err != nil {
		// a harness that hung up before the answer is no provider failure
		if r.Context().Err() == nil {
			p.RecordStatus(job, http.StatusBadGateway)
			p.observe_internal(routeName, false)
		}
		http.Error(w, "proxy upstream fault: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPaymentRequired || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		p.RecordStatus(job, resp.StatusCode)
		p.observe_internal(routeName, false)
	} else {
		p.answered_internal(job, sent)
		p.observe_internal(routeName, true)
	}
	maps.Copy(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	sse := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	var tail []byte // the stream's last bytes, so an error event split across reads is seen
	sseErr := false
	var use usage_internal
	if p.MaxTokens > 0 {
		defer func() {
			p.mu.Lock()
			p.runTokens += use.Total()
			p.mu.Unlock()
		}()
	}
	buf, left := make([]byte, 32<<10), maxBody_internal
	for {
		n, readErr := resp.Body.Read(buf)
		if p.MaxTokens > 0 && n > 0 {
			use.Add(buf[:min(n, left)])
		}
		over := n > left
		if over {
			n = left
		}
		left -= n
		if sse && n > 0 && !sseErr {
			// a provider's error mid-stream (overloaded_error, api_error) is
			// its status, as a status line would have been
			tail = append(tail[max(0, len(tail)-64):], buf[:n]...)
			if sseErrorEvent_internal(tail) {
				sseErr = true
				p.RecordStatus(job, http.StatusServiceUnavailable)
			}
		}
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				reportTo(nil, "key proxy: the harness stopped reading its response", err)
				return
			}
			// sent as it arrives: unflushed, a stream's event waits in the
			// server's buffer for 4 KiB or the end
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if over {
			// the cap is the proxy's cut, and said as one: the harness gets
			// a broken connection, never the cap's bytes ending cleanly
			reportTo(nil, "key proxy: response body cut at the cap", fmt.Errorf("the upstream sent more than %d bytes", maxBody_internal))
			panic(http.ErrAbortHandler)
		}
		if readErr == io.EOF {
			return
		}
		if readErr != nil {
			// The upstream cut the body with the status already sent. The
			// worker's log says why; the job's provider status says it to the
			// classifier (ClassifyJob: a fault, "provider HTTP 502", never the
			// card's fail), unless the harness itself hung up; and the harness
			// gets a broken connection, never a short body that ends cleanly.
			reportTo(nil, "key proxy: response body cut short", readErr)
			if r.Context().Err() == nil {
				p.RecordStatus(job, http.StatusBadGateway)
			}
			panic(http.ErrAbortHandler)
		}
	}
}

// upstream_internal is the transport of a proxy given none: HTTP/1.1 only,
// so each request has a connection of its own and an upstream's reset cuts
// one job's request. HTTP/2 puts every job of the bench on one connection
// per provider, and one reset ends them all (2026-11-11, four jobs).
var upstream_internal http.RoundTripper = newUpstream_internal()

func newUpstream_internal() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	// the clone's config still offers h2 in ALPN
	t.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}}
	// net/http keeps 2 idle connections per host, and every request past
	// them pays a TLS handshake. 32 is two for each job of a 16-wide row:
	// a number from the row's width, not a measured one.
	t.MaxIdleConnsPerHost = 32
	return t
}
func CheckLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("proxy refused: invalid listen address %q (%s): use 127.0.0.1:0", addr, edge.Redact(err.Error()))
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("proxy refused: listen address %s is not loopback: use 127.0.0.1:0", addr)
	}
	return nil
}
func (p *KeyProxy) ListenLoopback(addr string) (*http.Server, string, error) {
	addr = cmp.Or(addr, "127.0.0.1:0")
	if err := CheckLoopbackAddr(addr); err != nil {
		return nil, "", err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	srv := &http.Server{Handler: p}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			reportTo(nil, "key proxy stopped serving", err)
		}
	}()
	return srv, ln.Addr().String(), nil
}

// sseErrorEvent_internal: b holds a server-sent error event (event: error,
// or an event whose data is "type":"error").
func sseErrorEvent_internal(b []byte) bool {
	s := string(b)
	return strings.Contains(s, "event: error") || strings.Contains(s, `"type":"error"`) || strings.Contains(s, `"type": "error"`)
}

// A trial run's caps at its proxy (KeyProxy.MaxRequests, MaxTokens): far
// above an honest attempt's, a bound on one that spends.
const (
	TrialRunMaxRequests = 5000
	TrialRunMaxTokens   = 200_000_000
)

// HealthKeySuffix names a provider's health key: its key's name with it.
const HealthKeySuffix = "_HEALTH"

// ErrNoHealthKey: the provider has no health key apart from the attempts'
// key, so the worker does not probe it (health.go gates on the failures it
// saw instead).
var ErrNoHealthKey = errors.New("no health key apart from the attempts' key")

// ProbeRoute is the worker's own health probe of provider (health.go): a GET
// of its models list through its route with its health key, never the
// attempts' key (ErrNoHealthKey without one; a provider that takes no key
// is probed with none); nil when it answers below 500 and not 429.
func (p *KeyProxy) ProbeRoute(ctx context.Context, provider string) error {
	r := httptest_internal(ctx, provider)
	route, ok := p.resolveRoute_internal(r)
	if !ok {
		return fmt.Errorf("no route %s", provider)
	}
	if !route.NoKey && route.HealthKey == nil {
		return ErrNoHealthKey
	}
	u, _, err := resolveTargetURL_internal(route, r)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	if !route.NoKey {
		key, err := route.HealthKey()
		if err != nil || strings.TrimSpace(key) == "" {
			return fmt.Errorf("the worker's health key for %s is missing (%v)", provider, err)
		}
		if route.API == "anthropic" {
			req.Header.Set("X-Api-Key", strings.TrimSpace(key))
		} else {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(key))
		}
	}
	resp, err := cmp.Or(p.Transport, upstream_internal).RoundTrip(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // read nothing
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// httptest_internal is a probe's request through provider's route: its
// models list.
func httptest_internal(ctx context.Context, provider string) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://probe/"+provider+"/v1/models", nil) // a fixed, valid URL
	return r
}
