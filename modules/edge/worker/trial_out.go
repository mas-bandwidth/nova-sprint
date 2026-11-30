package worker

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// errTrialOutCap marks a trial user's output over a cap (a file over
// trialOutMaxFile, more than trialOutMaxFiles entries): the tree as copied
// is incomplete.
var errTrialOutCap = errors.New("the trial's output is over its cap")

// TrialIncompleteName is the worker's note, beside a trial user's copied
// outputs (Job.TrialOutDir), that they are not whole: the collect commits
// nothing from them (a missing file in PATHS is never a deletion).
const TrialIncompleteName = "incomplete.json"

// trialIncomplete_internal is the note: Cap when an output was over a cap
// (the attempt's own output), else the worker could not read them (its
// kill or its copy failing).
type trialIncomplete_internal struct {
	Cap bool   `json:"cap"`
	Why string `json:"why"`
}

// markTrialIncomplete_internal writes the note into outDir.
func markTrialIncomplete_internal(outDir string, err error) error {
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return err
	}
	b, merr := json.Marshal(trialIncomplete_internal{Cap: errors.Is(err, errTrialOutCap), Why: err.Error()})
	if merr != nil {
		return merr
	}
	return os.WriteFile(filepath.Join(outDir, TrialIncompleteName), b, 0o600)
}

// readTrialIncomplete_internal is outDir's note, and whether it has one.
func readTrialIncomplete_internal(outDir string) (trialIncomplete_internal, bool) {
	b, err := os.ReadFile(filepath.Join(outDir, TrialIncompleteName))
	if err != nil {
		return trialIncomplete_internal{}, false
	}
	var n trialIncomplete_internal
	if json.Unmarshal(b, &n) != nil || n.Why == "" {
		n.Why = "the worker's note of an incomplete copy does not parse"
	}
	return n, true
}

// trialPathsKeep_internal: rel (a path inside an output, '/'-separated) is
// in PATHS (git's pathspecs as pathspecs_internal gives them: a literal
// path and everything under it, a glob with '**' across directories and
// everything under a match). With dir, rel is a directory that may hold a
// path in PATHS (a prefix of one) or lie in one.
func trialPathsKeep_internal(paths []string, rel string, dir bool) bool {
	segs := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	for _, p := range paths {
		p = strings.Trim(filepath.ToSlash(p), "/")
		if p == "" {
			continue
		}
		if globSegs_internal(strings.Split(p, "/"), segs, dir) {
			return true
		}
	}
	return false
}

// globSegs_internal matches path segments s against pattern segments pat
// ('**' any number of segments; under a match is a match; with prefix, s
// may also be the start of a match).
func globSegs_internal(pat, s []string, prefix bool) bool {
	if len(pat) == 0 {
		return true
	}
	if len(s) == 0 {
		if prefix {
			return true
		}
		for _, p := range pat {
			if p != "**" {
				return false
			}
		}
		return true
	}
	if pat[0] == "**" {
		return globSegs_internal(pat[1:], s, prefix) || globSegs_internal(pat, s[1:], prefix)
	}
	ok, err := path.Match(pat[0], s[0])
	return err == nil && ok && globSegs_internal(pat[1:], s[1:], prefix)
}
