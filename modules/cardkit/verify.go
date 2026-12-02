package cardkit

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	fileLine     = regexp.MustCompile(`([A-Za-z0-9_./-]+\.[A-Za-z0-9]+):(\d+)`)
	errorWord    = regexp.MustCompile(`(?i)error|refus|panic|fail|undefined|cannot|not implemented|unimplemented`)
	environment  = regexp.MustCompile(`(?i)no such file or directory|permission denied|command not found|read-only file system|executable file not found|no space left|connection refused|could not resolve host|\._[A-Za-z0-9_-]+`)
	witnessStubs = regexp.MustCompile(`(?i)unimplemented|not implemented|missing witness|TODO|stub`)
)

// Judge reads a gate run at BASE (its exit status and its combined output):
// the card is sound when the gate is red, the red names a file of PATHS or
// a not-implemented stub, no error line points at a BASE file outside PATHS
// (class D/E: the red is a shared file's or another slot's), and nothing in
// it is the environment's (class I).
func Judge(b Brief, t *Tree, exit int, output string) []Finding {
	if exit == 0 {
		return []Finding{{"D", 0, "the gate is green at BASE: the card has nothing to do", "make the PATHS stubs fail at BASE, or drop the card"}}
	}
	var out []Finding
	namesPaths := false
	for _, line := range strings.Split(output, "\n") {
		if environment.MatchString(line) {
			out = append(out, Finding{"I", 0, "red at BASE from the environment: " + clip(line), "fix the runner (TMPDIR, toolchain, archive), not the card"})
		}
		if mentionsPaths(b, line) || witnessStubs.MatchString(line) {
			namesPaths = true
		}
		if !errorWord.MatchString(line) {
			continue
		}
		for _, m := range fileLine.FindAllStringSubmatch(line, -1) {
			if f, ok := baseFile(t, m[1]); ok && !b.InPaths(f) && !isTest(f) {
				out = append(out, Finding{"E", 0, fmt.Sprintf("red at BASE comes from %s:%s, outside PATHS: %s", f, m[2], clip(line)), "add the file to PATHS, land the slot it needs first (NEEDS), or narrow the test"})
			}
		}
	}
	if !namesPaths {
		out = append(out, Finding{"D", 0, "the red at BASE names no PATHS file and no stub", "make the red come from the card's own test or stub"})
	}
	return dedupe(out)
}

// RedLine is the first output line that names a PATHS file or a stub: the
// red's evidence ("" when there is none).
func RedLine(b Brief, output string) string {
	for _, line := range strings.Split(output, "\n") {
		if mentionsPaths(b, line) || witnessStubs.MatchString(line) {
			return clip(line)
		}
	}
	return ""
}

func mentionsPaths(b Brief, line string) bool {
	for _, p := range b.Paths {
		if strings.Contains(line, path.Base(p)) {
			return true
		}
	}
	return false
}

// baseFile is the BASE file a path printed in output names: itself, or the
// one file at BASE ending in it.
func baseFile(t *Tree, p string) (string, bool) {
	p = strings.TrimPrefix(p, "./")
	if t.IsFile(p) {
		return p, true
	}
	var hit string
	for _, f := range t.WithWord(strings.TrimSuffix(path.Base(p), path.Ext(p))) {
		if strings.HasSuffix(f, "/"+p) {
			if hit != "" {
				return "", false
			}
			hit = f
		}
	}
	return hit, hit != ""
}

func isTest(f string) bool {
	return strings.Contains(path.Base(f), "_test.") || strings.HasPrefix(path.Base(f), "test_")
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}

func dedupe(fs []Finding) []Finding {
	var out []Finding
	seen := map[string]bool{}
	for _, f := range fs {
		if !seen[f.What] {
			seen[f.What] = true
			out = append(out, f)
		}
	}
	return out
}
