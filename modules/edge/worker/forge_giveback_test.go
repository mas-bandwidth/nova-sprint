package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mas-bandwidth/nova-sprint/v2/modules/card"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

// forgeSprint is a sprint that deals the row the cards in hand and records
// every take and release; a take answers with the receipt's forge (or the
// card's own) and then the store being down, so no job runs past it.
type forgeSprint struct {
	mu          sync.Mutex
	hand        []ConsumerSummary
	receiptFrom map[string]string // consumer -> the forge its take receipt names, when not the next line's
	takes       []string
	releases    []string
	releaseErr  error
}

func (s *forgeSprint) Hook(context.Context, string) error   { return nil }
func (s *forgeSprint) Unhook(context.Context, string) error { return nil }
func (s *forgeSprint) Next(_ context.Context, row string) (NextResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return NextResponse{Epoch: 1, Width: 4, Row: row, State: card.Up, Working: append([]ConsumerSummary(nil), s.hand...)}, nil
}
func (s *forgeSprint) Take(_ context.Context, row, consumer string, gen int) (TakeInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.takes = append(s.takes, consumer)
	for _, c := range s.hand {
		if c.ID == consumer {
			f, ok := s.receiptFrom[consumer]
			if !ok {
				f = c.Forge
			}
			if f != c.Forge { // the stream's forge changed between next and take
				return TakeInfo{Consumer: consumer, Stream: c.Stream, Forge: f, Model: "m/m", Deadline: 60, CommitName: "n", CommitEmail: "e@x", Gen: gen}, nil
			}
		}
	}
	return TakeInfo{}, ErrStoreDown
}
func (s *forgeSprint) Report(context.Context, ReportRequest) (store.Receipt, error) {
	return store.Receipt{}, errors.New("no report in this test")
}
func (s *forgeSprint) Release(_ context.Context, row, consumer string, gen int, head, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.releaseErr != nil {
		return s.releaseErr
	}
	s.releases = append(s.releases, consumer+" "+reason)
	return nil
}

func forgeRunner_internal(t *testing.T, sp *forgeSprint, forges string) (*Runner, string) {
	t.Helper()
	root := t.TempDir()
	r, err := NewRunner(Runner{Host: "b1", RootDir: root, StateDir: root, Sprint: sp, Now: testClock_internal(), Sleep: noSleep_internal, Forges: forges, Warn: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	return r, filepath.Join(root, "nova-worker", "b1.log")
}

// A worker without GH_GATE_TOKEN (forges forgejo,none) gives back, untaken,
// a card of a github stream it is dealt: release with the reason naming the
// credential, no take, no job directory, no git; it is said once however
// many passes see it. A card of a stream with no forge or a forgejo forge is
// taken. With the token, the github card is taken too.
func TestWorkerGivesBackAGitHubCardWithoutTheToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	hand := []ConsumerSummary{
		{ID: "g1.w1", Producer: "g1", Kind: "work", Stream: "gh", Forge: "github", State: card.Working, Gen: 2},
		{ID: "n1.w1", Producer: "n1", Kind: "work", Stream: "robot", Forge: "", State: card.Working, Gen: 1},
		{ID: "f1.r1", Producer: "f1", Kind: "read", Stream: "fj", Forge: "forgejo", State: card.Working, Gen: 1},
	}
	sp := &forgeSprint{hand: hand}
	r, logPath := forgeRunner_internal(t, sp, "forgejo,none")
	for range 3 {
		_ = r.StepRow(ctx, "b1") // the takes end on the store being down: the pass's error
	}
	if len(sp.releases) != 3 || !strings.HasPrefix(sp.releases[0], "g1.w1 row b1 cannot work stream gh (forge github): GH_GATE_TOKEN is not in its worker's environment") {
		t.Fatalf("releases %q: the github card is given back on every pass it is dealt", sp.releases)
	}
	for _, c := range sp.takes {
		if c == "g1.w1" {
			t.Fatalf("a worker without the token took a github card: takes %q", sp.takes)
		}
	}
	if !strings.Contains(strings.Join(sp.takes, " "), "n1.w1") || !strings.Contains(strings.Join(sp.takes, " "), "f1.r1") {
		t.Fatalf("takes %q: the cards of forge none and forgejo are taken", sp.takes)
	}
	if _, err := os.Stat(filepath.Join(r.RootDir, "jobs", "g1.w1")); !os.IsNotExist(err) {
		t.Fatalf("a job directory for the given-back card: %v", err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(log), "released untaken"); n != 1 {
		t.Fatalf("the give-back is said %d times, want once:\n%s", n, log)
	}

	withToken := &forgeSprint{hand: hand}
	r2, _ := forgeRunner_internal(t, withToken, "forgejo,github,none")
	_ = r2.StepRow(ctx, "b1")
	if len(withToken.releases) != 0 || !strings.Contains(strings.Join(withToken.takes, " "), "g1.w1") {
		t.Fatalf("with the token: releases %q takes %q", withToken.releases, withToken.takes)
	}
}

// A release that fails is said once per cause and tried on the next pass.
func TestWorkerGiveBackRetriesAFailedRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sp := &forgeSprint{hand: []ConsumerSummary{{ID: "g1.w1", Producer: "g1", Kind: "work", Stream: "gh", Forge: "github", State: card.Working, Gen: 2}}, releaseErr: ErrStoreDown}
	r, logPath := forgeRunner_internal(t, sp, "forgejo,none")
	_ = r.StepRow(ctx, "b1")
	_ = r.StepRow(ctx, "b1")
	sp.mu.Lock()
	sp.releaseErr = nil
	sp.mu.Unlock()
	_ = r.StepRow(ctx, "b1")
	log, _ := os.ReadFile(logPath)
	if strings.Count(string(log), "release failed") != 1 || strings.Count(string(log), "released untaken") != 1 || len(sp.takes) != 0 {
		t.Fatalf("takes %q, log:\n%s", sp.takes, log)
	}
}

// A card next showed on a stream it can work, whose take receipt names a
// forge it cannot (the stream's forge set to github since), is given back
// after the take and never staged.
func TestWorkerGivesBackWhenTheReceiptNamesGitHub(t *testing.T) {
	t.Parallel()
	sp := &forgeSprint{hand: []ConsumerSummary{{ID: "n1.w1", Producer: "n1", Kind: "work", Stream: "s", Forge: "", State: card.Working, Gen: 1}},
		receiptFrom: map[string]string{"n1.w1": "github"}}
	r, _ := forgeRunner_internal(t, sp, "forgejo,none")
	if err := r.StepRow(context.Background(), "b1"); err != nil {
		t.Fatalf("pass: %v", err)
	}
	if len(sp.takes) != 1 || len(sp.releases) != 1 || !strings.Contains(sp.releases[0], "(forge github): GH_GATE_TOKEN") {
		t.Fatalf("takes %q releases %q", sp.takes, sp.releases)
	}
	if _, err := os.Stat(filepath.Join(r.RootDir, "jobs", "n1.w1")); !os.IsNotExist(err) {
		t.Fatalf("a job directory for the given-back card: %v", err)
	}
}

// The heartbeat advertises the runner's forges (beat --forges), so the deal
// goes by them.
func TestBeatAdvertisesTheWorkersForges(t *testing.T) {
	t.Parallel()
	var argv []string
	c := &CLISprintClient{Run: func(_ context.Context, a []string) ([]byte, int, error) { argv = a; return nil, 0, nil }}
	if err := c.Beat(context.Background(), "b1", Heartbeat{Cores: 2, Forges: "forgejo,none"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(argv, " "); !strings.Contains(got, "--forges forgejo,none") {
		t.Fatalf("beat argv %q", got)
	}
	if r, _ := NewRunner(Runner{Host: "b1", RootDir: t.TempDir(), Now: testClock_internal(), Sleep: noSleep_internal}); r.Forges != "forgejo,github,none" {
		t.Fatalf("a runner given no forges works every forge (a unit test's): %q", r.Forges)
	}
}
