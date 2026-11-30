package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// LanesHealthTimeout bounds one read of the provider's /health: a lane
// count that does not come back at once is not read (a guess).
const LanesHealthTimeout = 2 * time.Second

// ParseLanes reads inky's /health body: max_admitted_lanes, active_lanes
// and queued_requests. A body without max_admitted_lanes is not a lane count.
func ParseLanes(body []byte) (Lanes, error) {
	var h struct {
		Admitted *int `json:"max_admitted_lanes"`
		Active   int  `json:"active_lanes"`
		Queued   int  `json:"queued_requests"`
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return Lanes{}, fmt.Errorf("the provider's /health is not JSON: %w", err)
	}
	if h.Admitted == nil {
		return Lanes{}, fmt.Errorf("the provider's /health names no max_admitted_lanes")
	}
	return Lanes{Admitted: *h.Admitted, Active: h.Active, Queued: h.Queued}, nil
}

// HTTPLaneReader reads url (inky's /health, e.g. http://127.0.0.1:8096/health)
// with the client; ok false, and warn told why, when it cannot.
func HTTPLaneReader(url string, client *http.Client, warn func(string)) LaneReader {
	return func(ctx context.Context) (Lanes, bool) {
		ctx, cancel := context.WithTimeout(ctx, LanesHealthTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		var l Lanes
		if err == nil {
			var resp *http.Response
			if resp, err = client.Do(req); err == nil {
				body, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				err = rerr
				if cerr := resp.Body.Close(); err == nil {
					err = cerr
				}
				if err == nil && resp.StatusCode != http.StatusOK {
					err = fmt.Errorf("status %d", resp.StatusCode)
				}
				if err == nil {
					l, err = ParseLanes(body)
				}
			}
		}
		if err != nil {
			reportTo(warn, "reading the provider's lanes at "+url+" (unread, an auto width runs one attempt and one reviewer, and a fixed width runs as asked)", err)
			return Lanes{}, false
		}
		return l, true
	}
}

// ParseWidth reads --attempts or --reviews: "" (off), a count, "auto" or
// "auto:<cap>". what names the flag in a refusal.
func ParseWidth(what, s string) (n, autoCap int, err error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return 0, 0, nil
	case s == "auto":
		return AutoWidth, 0, nil
	case strings.HasPrefix(s, "auto:"):
		c, ok := count_internal(strings.TrimPrefix(s, "auto:"))
		if !ok || c < 1 {
			return 0, 0, fmt.Errorf("worker refused: --%s %s: the cap after auto: is a count from 1 to 64", what, s)
		}
		return AutoWidth, c, nil
	}
	c, ok := count_internal(s)
	if !ok {
		return 0, 0, fmt.Errorf("worker refused: --%s %s is not auto, auto:<cap> or a count from 0 to 64", what, s)
	}
	return c, 0, nil
}

// count_internal is s as a count from 0 to 64.
func count_internal(s string) (int, bool) {
	c, err := strconv.Atoi(s)
	return c, err == nil && c >= 0 && c <= 64
}
