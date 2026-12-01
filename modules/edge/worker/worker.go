// Package worker implements nova-worker (layer 4): the per-bench runner.
package worker

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mas-bandwidth/nova-sprint/modules/edge"
	"github.com/mas-bandwidth/nova-sprint/modules/store"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type (
	EdgeRequest = edge.EdgeRequest
	EdgeResult  = edge.EdgeResult
)

// resultID_internal is the op id the report verb writes a consumer's
// report under (store.ConsumerOpID), which the receipt is checked against.
func resultID_internal(epoch int, consumer string, gen int) string {
	return store.ConsumerOpID("report", cmp.Or(epoch, 1), consumer, gen)
}

const (
	JobNone, JobTaken, JobStaged, JobRunning, JobHarvested = "none", "taken", "staged", "running", "harvested"
	JobRebased, JobCIWait, JobReporting, JobRecorded       = "rebased", "ciwait", "reporting", "recorded"
	JobCleaned                                             = "cleaned"
	MaxReasonBytes                                         = 4096
)

type Timeouts struct {
	Stage, Probe, LaunchGrace                                                                                                              time.Duration
	LaunchTries                                                                                                                            int
	LaunchBackoff1Min, LaunchBackoff1Max, LaunchBackoff2Min, LaunchBackoff2Max, TerminateGrace, RebaseAndTest, Push, BusClaim, ReserveWait time.Duration
}

func DefaultTimeouts() Timeouts {
	return Timeouts{
		Stage: 120 * time.Second, Probe: 120 * time.Second, LaunchGrace: 15 * time.Second, LaunchTries: 3,
		LaunchBackoff1Min: 5 * time.Second, LaunchBackoff1Max: 20 * time.Second,
		LaunchBackoff2Min: 30 * time.Second, LaunchBackoff2Max: 60 * time.Second,
		TerminateGrace: edge.TerminateGrace, RebaseAndTest: 2 * time.Minute,
		Push: 60 * time.Second, BusClaim: 60 * time.Second, ReserveWait: 5 * time.Second,
	}
}
func (t Timeouts) WithDefaults() Timeouts {
	d := DefaultTimeouts()
	t.Stage, t.Probe, t.LaunchGrace, t.LaunchTries = cmp.Or(t.Stage, d.Stage), cmp.Or(t.Probe, d.Probe), cmp.Or(t.LaunchGrace, d.LaunchGrace), cmp.Or(t.LaunchTries, d.LaunchTries)
	t.LaunchBackoff1Min, t.LaunchBackoff1Max = cmp.Or(t.LaunchBackoff1Min, d.LaunchBackoff1Min), cmp.Or(t.LaunchBackoff1Max, d.LaunchBackoff1Max)
	t.LaunchBackoff2Min, t.LaunchBackoff2Max = cmp.Or(t.LaunchBackoff2Min, d.LaunchBackoff2Min), cmp.Or(t.LaunchBackoff2Max, d.LaunchBackoff2Max)
	t.TerminateGrace, t.RebaseAndTest, t.Push = cmp.Or(t.TerminateGrace, d.TerminateGrace), cmp.Or(t.RebaseAndTest, d.RebaseAndTest), cmp.Or(t.Push, d.Push)
	t.BusClaim, t.ReserveWait = cmp.Or(t.BusClaim, d.BusClaim), cmp.Or(t.ReserveWait, d.ReserveWait)
	return t
}

type (
	Job struct {
		Consumer, Producer, Kind, Row, Stream, Repo, Base, StreamRef, Branch, BaseSHA, PriorHead, Head, Tier, Model, HarnessName, Brief, Prose, Finding string
		Paths, DoneWhen, StreamGates, Siblings                                                                                                          []string
		Epoch, Gen, Attempt, Review, SlotWeight, ProxyStatus                                                                                            int
		JobDir, WorktreeDir, ProxyAddr, CommitName, CommitEmail, Forge                                                                                  string
		Deadline                                                                                                                                        time.Duration
		Needs                                                                                                                                           Needs // the harness's wall, from its adapter
		// Models are declared to the harness beside Model (the probe's
		// listing: every tier candidate with a key-proxy route).
		Models []string
		// Routes are the key proxy's route names: a harness declares only
		// models whose provider is one of them.
		Routes []string
		// PreMerge is staging's merge of the stream tip into a retry's prior
		// head (JobRecord.PreMerge), for the prompt and JOB.md.
		PreMerge *PreMerge
		// Trial: a work attempt of a trial stream (trial.go): a plain tree,
		// a wall that reads no clone and reaches only the key proxy.
		// RefereeDir is its referee's directory, which that wall must never
		// reach (trialWallRefusal_internal); never written to the job
		// directory.
		Trial      bool
		RefereeDir string
		// ProxyToken is a trial run's ident at the key proxy,
		// <consumer>.<random>, bound to the consumer there (KeyProxy.Bind):
		// only a request carrying it records a provider status for it.
		ProxyToken string
		// TrialUser: the wall runs as a trial user (trial_users.go), its
		// inputs (a name under the slot to its source) copied in, run in
		// TrialCwd under the slot, its TrialOutputs copied out into
		// TrialOutDir under the trial's checks, an output named in
		// TrialKeep only within those PATHS (the attempt's repo: its card's).
		TrialUser    bool
		TrialInputs  map[string]string
		TrialCwd     string
		TrialOutputs []string
		TrialOutDir  string
		TrialKeep    map[string][]string
		// OnLaunch marks a trial's start (the record's, then the store's
		// cursor), called by a TrialLauncher wall the instant before its
		// command's exec, every pre-start check passed; its error is no
		// start.
		OnLaunch func() error `json:"-"`
		// TrialRead is the stream's toolchain allow-list, the only reads
		// a trial's walls get beside the harness binary and the siblings.
		TrialRead string
		// TrialLang is the card's language (its TAGS lang=), whose tools
		// a trial wall's PATH is checked for (trialLangTools).
		TrialLang string
	}
	// PreMerge is the merge staging made of the stream's tip into the prior
	// head a retry starts from (checkoutJob_internal), so the harness starts
	// on the base the stream step will merge after it: a retry that started
	// on the old head met the same conflict again after every attempt
	// (2026-11-15: sm-a1-c-unnamed-record-check, four on mini-m5). Head is the
	// merge commit the harness starts on; Conflicts, when the merge did not
	// go clean, are the files it left with conflict markers, committed in
	// Head for the harness to resolve; Unmarked, the conflicted files git
	// left no marker in (a binary file, one deleted on one side), committed
	// as the prior head has them. Model: tla/Runner.tla Stage, stale.
	PreMerge struct {
		Tip       string
		Head      string
		Conflicts []string `json:",omitempty"`
		Unmarked  []string `json:",omitempty"`
	}
	// Staged is what StageWorktree made: the head the harness starts on and
	// staging's merge of the stream tip, nil when none was made.
	Staged struct {
		Head  string
		Merge *PreMerge
	}
	Outcome struct {
		Result, Head, Reason, Finding string
		Retryable5xx                  bool
		// NoVerdict: the harness wrote no verdict this worker can read (no
		// result.json, an unknown one, ok on a failed exit). A work job
		// reports it "fail: no verdict"; a read, a fault (ReadOutcomeOf).
		NoVerdict bool `json:",omitempty"`
	}
	// Cost is what a run's harness reported: its own dollar figure (MicroUSD,
	// Priced when it had one), sent as --cost, the charged evidence; and
	// Usage, its tokens by class as package usage's words, sent as --usage,
	// which the engine prices (never the worker).
	Cost struct {
		MicroUSD int64  `json:"micro_usd"`
		Priced   bool   `json:"priced"`
		Usage    string `json:"usage,omitempty"`
	}
	JobRecord struct {
		Consumer, Producer, Kind, Row, Stream, Repo, Base, StreamRef, Branch, BaseSHA, PriorHead, TargetHead string
		DoneWhen                                                                                             []string
		Epoch, Gen, Attempt, PID                                                                             int
		ResultID, State, Nonce, PushedHead, Forge                                                            string
		StartedAt, DeadlineAt                                                                                int64
		Outcome                                                                                              Outcome
		Cost                                                                                                 Cost
		// Refusals counts the sends of this record's report the sprint
		// refused the same way in a row (LastRefusal); at RefusalLimit the
		// record is set aside for a reader (defect 69).
		Refusals    int    `json:",omitempty"`
		LastRefusal string `json:",omitempty"`
		// StartTip is the card's branch on origin when the job was staged
		// ("": absent). Every push leases from PushedHead, the head this job
		// last pushed, or else from StartTip (defect 78).
		StartTip string `json:",omitempty"`
		// PriorFinished is the receipt's: an attempt reported ok at PriorHead,
		// so the card machine refuses that head as this attempt's finish, and
		// an ok that adds nothing to it is a fail (rebaseAndTestStep_internal).
		PriorFinished bool `json:",omitempty"`
		// StreamGates are the stream's gates from the take receipt, run after
		// DoneWhen at the same head (streamGates_internal).
		StreamGates []string `json:",omitempty"`
		// Harness is the harness the job ran (Job.HarnessName), so the
		// clean step knows where its own log is (keepJobLogs_internal).
		Harness string `json:",omitempty"`
		// PreMerge is staging's merge of the stream tip into PriorHead (nil:
		// none). A harness that adds nothing over its Head added nothing over
		// the prior head (harvestWorkHead_internal).
		PreMerge *PreMerge `json:",omitempty"`
		// Isolation is the receipt's ("trial": trial.go), TrialRead its
		// toolchain allow-list; RefereeRequired: the receipt named a
		// referee, so the attempt is never green without its verdict.
		// RefereeHead and RefereeBase are the referee's verdicts, "green" or
		// "red", at the head and at the untouched base ("": not run).
		Isolation       string `json:",omitempty"`
		TrialRead       string `json:",omitempty"`
		TrialLang       string `json:",omitempty"`
		RefereeRequired bool   `json:",omitempty"`
		RefereeBaseRed  bool   `json:",omitempty"` // the referee runs at the base too: twice its budget is reserved
		// TrialReserve is the referee's time reserved out of DeadlineAt, in
		// seconds: every bound of the attempt (its harness, its gates) is
		// computed from DeadlineAt less it, never from a resume's now.
		TrialReserve int64 `json:",omitempty"`
		// BaseGates are a trial's stream gates' verdicts at its pinned base
		// (true: red there), run at staging before the harness, so the
		// candidate cannot starve them.
		BaseGates map[string]bool `json:",omitempty"`
		// TrialStarted: the harness was launched (RunStartedAt, unix
		// seconds, on TrialProvider's model). From then no fault exists: an
		// outcome the worker cannot judge is a fail (trialFinal_internal).
		TrialStarted  bool   `json:",omitempty"`
		RunStartedAt  int64  `json:",omitempty"`
		TrialProvider string `json:",omitempty"`
		TrialOutDir   string `json:",omitempty"` // the agent's outputs, copied out of its trial user's (collectTrial_internal)
		RefereeHead   string `json:",omitempty"`
		RefereeBase   string `json:",omitempty"`
	}
	StepLogger struct {
		mu       sync.Mutex
		StateDir string
		MaxBytes int64
		Now      func() time.Time
	}
)

func WriteJobRecord(jobDir string, rec JobRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeKept_internal(jobDir, "job.json", append(data, '\n'))
}
func ReadJobRecord(jobDir string) (JobRecord, error) {
	data, err := readKept_internal(jobDir, "job.json")
	var rec JobRecord
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, fmt.Errorf("job record %s: %s", filepath.Join(filepath.Base(jobDir), "job.json"), edge.ParseFailure(err, data))
	}
	return rec, nil
}

// RecordsDir holds, outside every job directory (which the wall can
// write), the worker's own copy of each job's record and take receipt:
// <root>/records/<consumer>/. The worker reads only that copy; a job
// directory whose copy differs is refused (ErrJobDirChanged).
const RecordsDir = "records"

// ErrJobDirChanged: a job directory's record or receipt is not the copy the
// worker kept outside it.
var ErrJobDirChanged = errors.New("refused: the job directory's copy is not the one the worker kept outside it: the job directory was changed after the worker wrote it, and the worker acts only on its own copy")

// keptDir_internal is the worker's own copy of a job directory
// <root>/jobs/<consumer>: <root>/records/<consumer>; "" for any other
// directory (a retired record's, which is itself outside the job).
func keptDir_internal(jobDir string) string {
	if filepath.Base(filepath.Dir(jobDir)) != "jobs" {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Dir(jobDir)), RecordsDir, filepath.Base(jobDir))
}

// writeKept_internal writes name's data in the job directory and in the
// worker's kept copy, each through a new file (O_EXCL: a link the harness
// left is never followed) renamed into place.
func writeKept_internal(jobDir, name string, data []byte) error {
	dirs := []string{jobDir}
	if trialKept_internal(jobDir) { // a trial's record and receipt are the worker's alone
		dirs = nil
	}
	if kept := keptDir_internal(jobDir); kept != "" {
		dirs = append(dirs, kept)
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		tmp := filepath.Join(dir, name+".tmp")
		if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp, filepath.Join(dir, name))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// readKept_internal is name as the worker kept it outside jobDir, refused
// when the job directory's copy is missing or differs.
func readKept_internal(jobDir, name string) ([]byte, error) {
	kept := keptDir_internal(jobDir)
	if kept == "" {
		return os.ReadFile(filepath.Join(jobDir, name))
	}
	data, err := os.ReadFile(filepath.Join(kept, name))
	if trialKept_internal(jobDir) { // the job directory's copy is not read: there is none, and the attempt owns the directory
		return data, err
	}
	if errors.Is(err, os.ErrNotExist) && fileExists_internal(filepath.Join(jobDir, name)) { // a job taken before kept copies, or one the job dir made up
		return nil, fmt.Errorf("%s of %s: %w (the worker kept no copy: %w)", name, filepath.Base(jobDir), ErrJobDirChanged, err)
	}
	if err != nil {
		return nil, err
	}
	cp, err := os.ReadFile(filepath.Join(jobDir, name))
	if err != nil {
		return nil, fmt.Errorf("%s of %s: %w (read: %w)", name, filepath.Base(jobDir), ErrJobDirChanged, err)
	}
	if !bytes.Equal(cp, data) {
		return nil, fmt.Errorf("%s of %s: %w (its content differs)", name, filepath.Base(jobDir), ErrJobDirChanged)
	}
	return data, nil
}
func TailBytes(b []byte, max int) string {
	if max = cmp.Or(max, MaxReasonBytes); len(b) > max {
		b = b[len(b)-max:]
	}
	return strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(string(b), ""), "\x00", ""))
}

// GateTail is a red gate's output in at most max bytes (MaxReasonBytes
// when 0), for a report's reason. Output that fits is whole. Else the lines
// that say what failed (failingLine_internal) come first, in order, those
// the kept end does not already hold, in at most half the bytes (the first
// ones: a compiler's first error is the cause), the rest counted, never cut
// silently; then "..." and the output's end in what is left. With no such
// line it is the end alone (TailBytes). v1 kept only the end (gateWhy: "a
// failing run's last lines are the ones that say why"), which for `make -k`
// is the targets after the failing one. The half is a guess, not measured.
func GateTail(out []byte, max int) string {
	const cut, noteRoom = "\n...\n", 48 // noteRoom holds the count's line and its newline
	max = cmp.Or(max, MaxReasonBytes)
	s := TailBytes(out, len(out)+1) // cleaned, nothing cut
	if len(s) <= max {
		return s
	}
	type failing struct {
		end  int
		line string
	}
	var all []failing
	// Whole lines only, and none inside the least end kept.
	for at, rest := 0, s[:len(s)-(max-max/2-len(cut))]; ; {
		line, after, whole := strings.Cut(rest, "\n")
		if !whole {
			break
		}
		at, rest = at+len(line)+1, after
		if l := strings.TrimSpace(line); failingLine_internal(l) {
			all = append(all, failing{end: at, line: l})
		}
	}
	// pick is the failing lines that end by limit, as the reason's head.
	pick := func(limit int) string {
		var kept []string
		used, more := 0, 0
		for _, f := range all {
			switch {
			case f.end > limit: // the end kept holds it
			case used+len(f.line)+1 > max/2-noteRoom:
				more++
			default:
				kept, used = append(kept, f.line), used+len(f.line)+1
			}
		}
		if more > 0 {
			kept = append(kept, fmt.Sprintf("(%d more failing lines cut)", more))
		}
		return strings.Join(kept, "\n")
	}
	head := pick(len(s))
	end := max - len(head) - len(cut)
	if head = pick(len(s) - end); head == "" {
		return TailBytes(out, max)
	}
	return head + cut + TailBytes([]byte(s), end)
}

// failingLine_internal: line says what failed: make's "*** " (a target's
// error, no rule for a target), go test's "FAIL" and "--- FAIL", and a
// compiler's "error:" or "error[" in any case.
func failingLine_internal(line string) bool {
	low := strings.ToLower(line)
	return strings.Contains(line, " *** ") || strings.HasPrefix(line, "FAIL") || strings.Contains(line, "--- FAIL") ||
		strings.Contains(low, "error:") || strings.Contains(low, "error[")
}
func (l *StepLogger) Log(row, consumer, step, result string, d time.Duration) error {
	if l == nil || l.StateDir == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	dir := filepath.Join(l.StateDir, "nova-worker")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, row+".log")
	var rotateErr error
	if info, err := os.Stat(path); err == nil && info.Size() >= cmp.Or(l.MaxBytes, int64(10<<20)) {
		if err := os.Rename(path, path+".1"); err != nil {
			rotateErr = fmt.Errorf("step log rotation (the log keeps growing): %w", err)
		}
	}
	now := time.Unix(1000, 0).UTC()
	if l.Now != nil {
		now = l.Now().UTC()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	tok := strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ").Replace(result))
	_, err = fmt.Fprintf(f, "ts=%s row=%s consumer=%s step=%s result=%s dur_ms=%d\n",
		now.Format(time.RFC3339), row, consumer, step, tok, d.Milliseconds())
	return errors.Join(err, rotateErr)
}
func cloneStrings_internal(in []string) []string { return slices.Clone(in) }
