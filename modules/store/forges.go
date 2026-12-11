package store

import (
	"cmp"
	"slices"
	"strings"
)

// Forges are a stream's forges by name, sorted: "none" is a stream with no
// forge (Stream.Forge "").
var Forges = []string{"forgejo", "github", "none"}

// ForgeName is forge f by its name in Forges: "" is "none".
func ForgeName(f string) string { return cmp.Or(f, "none") }

// GitHubCredentialEnv is the github credential a worker holds in its
// environment (forge.TokenEnv, the same name: edge/worker's tests hold them
// equal).
const GitHubCredentialEnv = "GH_GATE_TOKEN"

// WorkerCredential is the environment variable a worker must hold to work a
// card on a stream whose forge is f: GitHubCredentialEnv for github (the
// worker's clones, fetches and pushes reach https://github.com as that
// token), "" for none and forgejo, whose clone URLs carry the bench's own
// access (a forgejo forge's API work is the run's, as FORGEJO_TOKEN_<HOST>).
// A worker without it is dealt no card of such a stream, is refused its
// take, never runs one, and works every other stream (tla/WorkerForge.tla).
func WorkerCredential(f string) string {
	if f == "github" {
		return GitHubCredentialEnv
	}
	return ""
}

// Workable says whether a worker whose environment getenv reads can work a
// card on a stream whose forge is f: it needs no credential, or holds it.
func Workable(f string, getenv func(string) string) bool {
	k := WorkerCredential(f)
	return k == "" || strings.TrimSpace(getenv(k)) != ""
}

// WorkerForges are the forges a worker whose environment getenv reads can
// work, in Forges' order, as a comma list: what its heartbeat advertises
// (beat --forges; Row.Forges).
func WorkerForges(getenv func(string) string) string {
	var out []string
	for _, f := range Forges {
		if Workable(f, getenv) {
			out = append(out, f)
		}
	}
	return strings.Join(out, ",")
}

// WorksForge says whether worker row r may be dealt, and take, a card of a
// stream whose forge is f: a forge that needs no worker credential always;
// one that does only when r's heartbeat advertised it (Row.Forges), so a
// row that has not beaten in this session is dealt none of them. A friend
// row acts with its own credentials and is not asked this.
func WorksForge(r Row, f string) bool {
	return WorkerCredential(f) == "" || slices.Contains(strings.Split(r.Forges, ","), ForgeName(f))
}

// ParseForges is a beat's --forges as Row.Forges: each a name in Forges,
// once, in Forges' order; ok is false for a name that is not a forge.
func ParseForges(s string) (string, bool) {
	var out []string
	for _, f := range Forges {
		for x := range strings.SplitSeq(s, ",") {
			if strings.TrimSpace(x) == f {
				out = append(out, f)
				break
			}
		}
	}
	for x := range strings.SplitSeq(s, ",") {
		if x = strings.TrimSpace(x); x != "" && !slices.Contains(Forges, x) {
			return "", false
		}
	}
	return strings.Join(out, ","), true
}
