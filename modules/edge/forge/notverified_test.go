package forge

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/edge"
)

// TestNotVerifiedIsNoVerdict: nexus's -everywhere checks end green when a
// leg they stand for timed out, did not run or was cancelled (a timeout is
// never a failure), and say so in their title: "<name> (not verified: ...)".
// Such a check is never green (PR #1250 merged with both Windows legs never
// run and its -everywhere check green) and never red: it is a stopped
// check, no verdict, to be run again. Red with the marker (a leg finished
// red) stays red. Pure classification: no gh, no clock.
func TestNotVerifiedIsNoVerdict(t *testing.T) {
	t.Parallel()
	run := func(name, conclusion string) gqlNode {
		return gqlNode{Typename: "CheckRun", Name: name, Status: "COMPLETED", Conclusion: conclusion, DetailsURL: "https://github.com/o/r/actions/runs/7/job/9"}
	}
	for _, c := range []struct {
		name  string
		nodes []gqlNode
		want  CheckState
	}{
		{"not verified beside green", []gqlNode{run("app (linux-gcc)", "SUCCESS"), run("app-everywhere (not verified: 2 did not run)", "SUCCESS")}, CheckFault},
		{"the verdict did not run", []gqlNode{run("app (linux-gcc)", "SUCCESS"), run("app-everywhere (not verified: the verdict did not run)", "SUCCESS")}, CheckFault},
		{"red with the marker stays red", []gqlNode{run("app (linux-gcc)", "FAILURE"), run("app-everywhere (not verified: 1 timed out at 2m)", "FAILURE")}, CheckRed},
		{"plain green", []gqlNode{run("app (linux-gcc)", "SUCCESS"), run("app-everywhere", "SUCCESS")}, CheckGreen},
		{"a name that only mentions it", []gqlNode{run("docs (not verified: is a phrase) tail", "SUCCESS")}, CheckGreen},
	} {
		r := classifyRollup_internal(breakSHA, "SUCCESS", c.nodes)
		if r.State != c.want {
			t.Errorf("%s: %s (%q), want %s", c.name, r.State, r.Reason, c.want)
		}
	}
	if words, ok := NotVerified("app-ui-kit-everywhere (not verified: 1 timed out at 2m, 2 did not run)"); !ok || words != "not verified: 1 timed out at 2m, 2 did not run" {
		t.Errorf("NotVerified = %q %v", words, ok)
	}
	if _, ok := NotVerified("app-ui-kit-everywhere"); ok {
		t.Error("a plain name read as not verified")
	}
}

// Failures names a not-verified check as stopped, by its marker's words,
// so the landing reads it as no verdict (rerun), never as a failure.
func TestFailuresNamesNotVerifiedAsStopped(t *testing.T) {
	t.Parallel()
	now := int64(1000)
	c, _ := ghClient_internal(&now, func(argv []string) edge.Result {
		node := func(name, conclusion, url string) map[string]any {
			return map[string]any{"__typename": "CheckRun", "name": name, "status": "COMPLETED", "conclusion": conclusion, "detailsUrl": url, "annotations": map[string]any{"nodes": []any{}}}
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"c0": map[string]any{
			"statusCheckRollup": map[string]any{"contexts": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
				node("app (linux-gcc)", "SUCCESS", "u0"),
				node("app-everywhere (not verified: 2 did not run)", "SUCCESS", "u1"),
			}}}}}}})
		return edge.Result{Stdout: string(b)}
	})
	got, err := c.Failures(context.Background(), "o/r", breakSHA)
	want := []Failure{{"app-everywhere (not verified: 2 did not run)", "u1", "not verified: 2 did not run"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Failures = %+v (%v), want %+v", got, err, want)
	}
}
