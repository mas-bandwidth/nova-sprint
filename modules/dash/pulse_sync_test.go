package dash

import (
	"regexp"
	"strings"
	"testing"
)

// The bar's cells pulsed out of step (the owner 2026-11-30: "the card visualization pulsing gets out
// of phase as cards are added/moved", most visible on working cells, but every state has it). A CSS
// animation's clock starts when its cell is made, so cells appended by setCells, or restarted when
// .stopped comes off, ran on their own clocks. app.js must pin every pulse in #overall, existing cells
// as well as new ones and whatever their state, to one start time after every render and every
// machine-state toggle.
func TestPulseCellsShareOneClock(t *testing.T) {
	t.Parallel()
	js, err := page.ReadFile("page/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)

	body := funcBody(t, src, "syncPulse")
	// every animation under the bar, not only cells made this render, and not filtered by state class
	if !strings.Contains(body, "getAnimations({ subtree: true })") {
		t.Error("syncPulse does not walk every animation under the bar (getAnimations({ subtree: true }))")
	}
	if !regexp.MustCompile(`animationName === "pulse"`).MatchString(body) {
		t.Error("syncPulse does not select the pulse animation")
	}
	if !strings.Contains(body, "a.startTime = 0") {
		t.Error("syncPulse does not pin each pulse to one shared start time (startTime = 0)")
	}
	for _, st := range []string{"working", "merging", "review", "fix", "ready", "waiting"} {
		if strings.Contains(body, st) {
			t.Errorf("syncPulse singles out state %q; every cell must share the clock", st)
		}
	}

	// renderOverall resyncs after cells are added, removed or re-shared between states
	ro := funcBody(t, src, "renderOverall")
	set, sync := strings.Index(ro, "setCells(box"), strings.Index(ro, "syncPulse(box)")
	if set < 0 || sync < set {
		t.Error("renderOverall does not call syncPulse(box) after setCells")
	}
	// the bar restarts its animations when .stopped comes off; resync there too
	sm := funcBody(t, src, "setMachine")
	tog, sync2 := strings.Index(sm, `classList.toggle("stopped"`), strings.Index(sm, "syncPulse(box)")
	if tog < 0 || sync2 < tog {
		t.Error("setMachine does not call syncPulse(box) after toggling .stopped")
	}
}

// funcBody returns the source of a top-level `function name(` up to the next top-level function.
func funcBody(t *testing.T, src, name string) string {
	t.Helper()
	i := strings.Index(src, "\nfunction "+name+"(")
	if i < 0 {
		t.Fatalf("app.js has no function %s", name)
	}
	rest := src[i+1:]
	if j := strings.Index(rest, "\nfunction "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}
