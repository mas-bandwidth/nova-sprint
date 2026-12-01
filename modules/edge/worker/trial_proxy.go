package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// A trial run's proxy never forwards the attempt's request: it builds the
// upstream request itself (CARD-CONTRACT "Trial isolation", the run's
// proxy). The body is read within maxTrialBody_internal, parsed strictly
// (no key twice, no two keys that differ only in case, anywhere in it), cut
// to the endpoint's allowed fields, its tools only the attempt's own
// (client-side functions or custom tools, never a provider's server tool),
// its model the card's, an OpenAI stream asked for its usage, and
// serialized again; the headers are a fixed set the proxy writes. So the
// upstream request is a function of the card and the allowed fields of
// the attempt's body, nothing else.

// trialFields_internal are the fields of a trial request's body each
// endpoint keeps; any other (n, a model, a beta, a provider's options) is
// dropped. model is always the proxy's.
var trialFields_internal = map[string][]string{
	"/v1/chat/completions":      {"messages", "max_tokens", "max_completion_tokens", "temperature", "top_p", "stop", "stream", "tools", "tool_choice"},
	"/v1/messages":              {"messages", "system", "max_tokens", "temperature", "top_p", "top_k", "stop_sequences", "stream", "tools", "tool_choice"},
	"/v1/messages/count_tokens": {"messages", "system", "tools", "tool_choice"},
}

// strictJSON_internal refuses body unless it is one JSON value whose every
// object names each key once, case-sensitively distinct from the others (a
// key twice, or "Model" beside "model", is the way to smuggle a value past
// one parser to another).
func strictJSON_internal(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value func() error
	value = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch d {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string)
				if seen[strings.ToLower(k)] {
					return fmt.Errorf("the key %q is given twice, or beside another that differs only in case", k)
				}
				seen[strings.ToLower(k)] = true
				if err := value(); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := value(); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token() // the closing delimiter
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one JSON value")
	}
	return nil
}

// trialBody_internal is the upstream body of a trial request to path for
// model (the card's, as the provider names it): strict, cut to the
// endpoint's fields, its tools checked, its model set, an OpenAI stream
// asked for its usage; or why it is refused.
func trialBody_internal(path string, body []byte, model string) ([]byte, error) {
	allowed, ok := trialFields_internal[path]
	if !ok {
		return nil, fmt.Errorf("%s is no trial endpoint", path)
	}
	if err := strictJSON_internal(body); err != nil {
		return nil, fmt.Errorf("a trial request's body is not strict JSON: %w", err)
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("a trial request's body is not a JSON object: %w", err)
	}
	out := map[string]json.RawMessage{}
	for _, k := range allowed {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	if tools, ok := out["tools"]; ok {
		if err := trialTools_internal(path, tools); err != nil {
			return nil, err
		}
	}
	for _, k := range []string{"messages", "system"} {
		if v, ok := out[k]; ok {
			if err := trialContent_internal(v); err != nil {
				return nil, fmt.Errorf("a trial request's %s: %w", k, err)
			}
		}
	}
	m, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	out["model"] = m
	if path == "/v1/chat/completions" {
		var stream bool
		if s, ok := out["stream"]; ok && json.Unmarshal(s, &stream) == nil && stream {
			out["stream_options"] = json.RawMessage(`{"include_usage":true}`) // its usage counts toward the run's cap
		}
	}
	return json.Marshal(out)
}

// trialContent_internal refuses a trial request's messages or system if
// any content block in them names something the provider would fetch for
// the attempt (seventh review, finding 3): a source of a type other than
// inline data or text (an Anthropic image or document by "url", a "file"),
// an OpenAI image_url other than a data: URL, or a file_id of any kind.
// Its own content travels only inline, so the provider reaches nothing
// on the attempt's behalf.
func trialContent_internal(raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	var walk func(any) error
	walk = func(v any) error {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		case map[string]any:
			if t, _ := x["type"].(string); t == "tool_use" {
				// its input is the model's own JSON for the attempt's own
				// tool, never content the provider fetches: not walked
				for k, e := range x {
					if k == "input" {
						continue
					}
					if err := walk(e); err != nil {
						return err
					}
				}
				return nil
			}
			if _, ok := x["file_id"]; ok {
				return errors.New("a file_id is refused: a trial's content travels inline")
			}
			if src, ok := x["source"].(map[string]any); ok {
				if t, _ := src["type"].(string); t != "base64" && t != "text" && t != "content" {
					return fmt.Errorf("a content source of type %q is refused: only inline data (base64, text, content)", t)
				}
			}
			if iu, ok := x["image_url"]; ok {
				u, _ := iu.(string)
				if m, ok := iu.(map[string]any); ok {
					u, _ = m["url"].(string)
				}
				if !strings.HasPrefix(u, "data:") {
					return errors.New("an image_url other than a data: URL is refused: the provider would fetch it")
				}
			}
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(v)
}

// trialTools_internal refuses a trial request's tools unless each is the
// attempt's own: an OpenAI function ({"type":"function","function":{...}})
// or an Anthropic custom tool (no type, or "custom", with a name and an
// input schema); a provider's server tool (web search, web fetch, code
// execution, a computer, a plugin) is never one.
func trialTools_internal(path string, raw json.RawMessage) error {
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return fmt.Errorf("a trial request's tools are not a list of objects: %w", err)
	}
	for i, t := range tools {
		var typ string
		if v, ok := t["type"]; ok && json.Unmarshal(v, &typ) != nil {
			return fmt.Errorf("tool %d's type is not a string", i)
		}
		keys := slices.Sorted(maps.Keys(t))
		switch path {
		case "/v1/chat/completions":
			if typ != "function" || !slices.Equal(keys, []string{"function", "type"}) {
				return fmt.Errorf("tool %d (type %q, keys %v) is no plain function: a trial reaches no provider tool", i, typ, keys)
			}
		default:
			if typ != "" && typ != "custom" {
				return fmt.Errorf("tool %d is the provider's %q: a trial reaches no server tool", i, typ)
			}
			for _, k := range keys {
				if !slices.Contains([]string{"name", "description", "input_schema", "type", "cache_control"}, k) {
					return fmt.Errorf("tool %d carries %q: a trial's tools are custom tools alone", i, k)
				}
			}
		}
	}
	return nil
}

// trialUsage_internal is a trial response's token usage read as it passes:
// each server-sent event's JSON (a stream's usage, Anthropic's message_start
// and message_delta, OpenAI's last chunk), or the whole body's, the most
// each count reached. Total is total_tokens when given, else the sum.
type trialUsage_internal struct {
	sse     bool
	pending []byte
	max     map[string]int64
}

// trialUsageBodyMax is the most of a non-streamed response body kept to
// read its usage.
const trialUsageBodyMax = 16 << 20

func (u *trialUsage_internal) Add(b []byte) {
	u.pending = append(u.pending, b...)
	if !u.sse {
		if len(u.pending) > trialUsageBodyMax {
			u.pending = u.pending[:trialUsageBodyMax]
		}
		return
	}
	for {
		i := bytes.IndexByte(u.pending, '\n')
		if i < 0 {
			if len(u.pending) > trialUsageBodyMax { // a line past any event's size: not one
				u.pending = u.pending[:0]
			}
			return
		}
		line := bytes.TrimSpace(u.pending[:i])
		u.pending = u.pending[i+1:]
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			u.parse(bytes.TrimSpace(data))
		}
	}
}

// Total is the response's tokens, the body's parsed at the end when it was
// no stream.
func (u *trialUsage_internal) Total() int64 {
	if !u.sse {
		u.parse(u.pending)
		u.pending = nil
	}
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

func (u *trialUsage_internal) parse(b []byte) {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return
	}
	if u.max == nil {
		u.max = map[string]int64{}
	}
	var walk func(any, bool)
	walk = func(x any, inUsage bool) {
		switch t := x.(type) {
		case map[string]any:
			for k, c := range t {
				if n, ok := c.(float64); ok && inUsage && strings.HasSuffix(k, "_tokens") && int64(n) > u.max[k] {
					u.max[k] = int64(n)
				}
				walk(c, inUsage || k == "usage")
			}
		case []any:
			for _, c := range t {
				walk(c, inUsage)
			}
		}
	}
	walk(v, false)
}
