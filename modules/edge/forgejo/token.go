// Package forgejo is the Forgejo edge of layer 4 (docs/LAYER-4-EDGES.md,
// docs/LANDING.md "A stream on Forgejo"): the landing's forge.Forge over
// Forgejo's REST API (/api/v1), and admission's reads of a repository's
// permission and its base branch's protection.
//
// Forgejo's API is GitHub-like (pulls, commit statuses, merge), but it has
// no merge queue, no GraphQL and no API to cancel or rerun an Actions run.
// The landing's gate on Forgejo is the base branch's protection: required
// status checks (Forgejo names an Actions check "<workflow> / <job>
// (<event>)") and block-on-outdated-branch, which Forgejo enforces on every
// merge, so a merge onto a base that moved after the gate is refused by the
// forge itself, whatever the landing read a moment before.
package forgejo

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Kind is the forge's name in a stream (stream add/set --forge forgejo).
const Kind = "forgejo"

// TokenPrefix opens the name of the environment variable that holds this
// seat's Forgejo access token for one instance: TokenPrefix + the API's
// host (and port), upper-cased, every other character an underscore
// (TokenEnv). One name per instance, because one process may land streams
// on several (robothub and mashub); the seat is whoever runs the process
// (the run's seat, or the coordinator's), and nova-secrets exec puts the
// seat's secret of that name into its environment.
const TokenPrefix = "FORGEJO_TOKEN_"

// TokenEnv is the environment variable that holds the token for the
// Forgejo instance whose API is api: FORGEJO_TOKEN_ROBOTHUB_EXAMPLE_COM
// for https://robothub.example.com/api/v1.
func TokenEnv(api string) (string, error) {
	u, err := parseAPI_internal(api)
	if err != nil {
		return "", err
	}
	return TokenPrefix + strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, u.Host), nil
}

// IsTokenEnv is whether name is a Forgejo token's environment variable
// (a service may carry one per instance it lands on).
func IsTokenEnv(name string) bool {
	rest, ok := strings.CutPrefix(name, TokenPrefix)
	return ok && rest != "" && strings.Trim(rest, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == ""
}

// CheckAPI is nil when api is a Forgejo API base nova-sprint takes:
// https://<host>[:port]/<path>/api/v1, with no user, query or fragment;
// else why not, naming the form.
func CheckAPI(api string) error {
	_, err := parseAPI_internal(api)
	return err
}

func parseAPI_internal(api string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(api))
	form := "give the API as https://<host>/api/v1, the instance's web address followed by api/v1"
	switch {
	case api == "":
		return nil, fmt.Errorf("forgejo refused: no API base: %s", form)
	case err != nil:
		return nil, fmt.Errorf("forgejo refused: API base %q does not parse: %s", api, form)
	case u.Scheme != "https":
		return nil, fmt.Errorf("forgejo refused: API base %q is not https (the token goes in every request): %s", api, form)
	case u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return nil, fmt.Errorf("forgejo refused: API base %q names no host, or has a user, query or fragment: %s", api, form)
	case !strings.HasSuffix(strings.TrimSuffix(u.Path, "/"), "/api/v1"):
		return nil, fmt.Errorf("forgejo refused: API base %q does not end in api/v1: %s", api, form)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// APIKey is api as one key per instance: the scheme, the host in lower
// case and the path with no trailing slash, so two spellings of one API
// share one client (and its locks) in a process; api as it is when it does
// not parse.
func APIKey(api string) string {
	u, err := parseAPI_internal(api)
	if err != nil {
		return api
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + u.Path
}

// Seat is this process's token for the instance at api, read from its
// environment by TokenEnv's name: the name, and the token (never printed,
// logged or stored). A missing token is a refusal naming the variable and
// how to supply it; the token itself appears in no message.
func Seat(api string, env func(string) string) (name, token string, err error) {
	name, err = TokenEnv(api)
	if err != nil {
		return "", "", err
	}
	if env == nil {
		env = os.Getenv
	}
	token = strings.TrimSpace(env(name))
	if token == "" {
		return name, "", &MissingTokenError{Name: name, API: api}
	}
	return name, token, nil
}

// MissingTokenError is a Forgejo token absent from the process's
// environment.
type MissingTokenError struct{ Name, API string }

func (e *MissingTokenError) Error() string {
	return fmt.Sprintf("forgejo refused: %s is not in this process's environment, and it is this seat's token for %s", e.Name, e.API)
}

// Fix is what supplies the token: an access token of this seat's own
// Forgejo account, kept as the seat's secret of that name and handed to
// nova-sprint by nova-secrets exec.
func (e *MissingTokenError) Fix() string {
	return "create an access token for this seat's own account on the instance (scope write:repository), keep it as this seat's secret " + e.Name +
		" (nova-secrets set " + e.Name + "), and run nova-sprint with it in its environment (nova-secrets exec --only " + e.Name + " -- nova-sprint ...; for the run, add " + e.Name + " to sprint-run's keys)"
}
