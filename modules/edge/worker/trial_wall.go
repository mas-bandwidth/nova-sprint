package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// sandboxSystemRoots are the paths nova-sandbox lets every wall read and run
// (nova-tools v2.0.76 cmd/nova-sandbox spec.go systemRoots, README "System
// roots"), by OS. A trial cannot close what lies under one: a referee
// directory, a serialize tree or an SDK root there is readable by every
// attempt (on Linux /opt/nova/sdk is under /opt), and the worker refuses
// the trial (trialClosedRefusal_internal).
var sandboxSystemRoots = map[string][]string{
	"linux":  {"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/opt", "/dev", "/proc", "/run/systemd/resolve"},
	"darwin": {"/System", "/usr", "/bin", "/sbin", "/opt/homebrew", "/opt/local", "/Library", "/private/etc", "/private/var/select", "/private/var/db/timezone", "/dev"},
}

// minimalRootOf is the root of roots (the bench's nova-sandbox minimal
// roots, as it reports them) that p lies under, "" for none,
// case-insensitively on macOS.
func minimalRootOf(goos string, roots []string, p string) string {
	for _, root := range roots {
		if samePathUnder_internal(goos, filepath.Clean(p), root) {
			return root
		}
	}
	return ""
}

// trialMinimalRoots are the roots every trial wall reads on Linux, the
// only OS trials run on: nova-sandbox --system-roots minimal (nova-tools
// #6527), which drops /opt (the SDK root, the trial users' bin), so what
// lies there is read only by a grant.
var trialMinimalRoots = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", "/dev", "/proc", "/run/systemd/resolve"}

// TrialRootOf is the root of a trial wall's (Linux's minimal roots) that p
// lies under, "" for none.
func TrialRootOf(p string) string {
	return minimalRootOf("linux", trialMinimalRoots, p)
}

// SystemRootOf is the nova-sandbox system root of goos that p lies under
// ("" for none): what is there every wall reads.
func SystemRootOf(goos, p string) string {
	for _, root := range sandboxSystemRoots[goos] {
		if samePathUnder_internal(goos, filepath.Clean(p), root) {
			return root
		}
	}
	return ""
}

// samePathUnder_internal is pathUnder_internal, case-insensitive on macOS
// (its file systems are, by default).
func samePathUnder_internal(goos, p, dir string) bool {
	if goos == "darwin" {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	return pathUnder_internal(p, dir)
}

// overlapsOn_internal: a is b, under it or holds it, as given and through
// their links (EvalSymlinks; a path that does not exist is compared as
// given), case-insensitively on macOS.
func overlapsOn_internal(goos, a, b string) bool {
	for _, x := range []string{filepath.Clean(a), resolvePath_internal(a)} {
		for _, y := range []string{filepath.Clean(b), resolvePath_internal(b)} {
			if samePathUnder_internal(goos, x, y) || samePathUnder_internal(goos, y, x) {
				return true
			}
		}
	}
	return false
}

// overlaps_internal is overlapsOn_internal on this OS.
func overlaps_internal(a, b string) bool { return overlapsOn_internal(runtime.GOOS, a, b) }

// RefereeDirs are the candidate directories a ':'-separated list of bench
// paths names here (a referee's directory, a trial read list): each entry
// absolute or ~/ (this worker's home), cleaned, in order.
func RefereeDirs(spec string) []string {
	var out []string
	home, _ := os.UserHomeDir() // "": a ~/ entry is no candidate
	for _, d := range strings.Split(spec, ":") {
		if rest, ok := strings.CutPrefix(d, "~/"); ok {
			if home == "" {
				continue
			}
			d = filepath.Join(home, rest)
		}
		if filepath.IsAbs(d) {
			out = append(out, filepath.Clean(d))
		}
	}
	return out
}

// trialClosed_internal are the directories no trial wall may reach (beside
// the referee's, which only the referee driver's stage reads): the SDK
// roots' serialize* trees, the referee directories, the work clones, the
// mirror, the siblings' trees and the worker's own root (other jobs, the
// kept referees and records, the referee logs, the worker's clones).
func trialClosed_internal(cfg WallConfig, j Job) []string {
	var closed []string
	for _, root := range cfg.SDKRoots {
		r := resolvePath_internal(root)
		entries, _ := os.ReadDir(r) // an SDK root that cannot be read holds nothing to close
		for _, e := range entries {
			if strings.HasPrefix(strings.ToLower(e.Name()), "serialize") {
				closed = append(closed, filepath.Join(r, e.Name()))
			}
		}
	}
	closed = append(closed, RefereeDirs(j.RefereeDir)...)
	for _, d := range []string{cfg.WorkRoot, cfg.MirrorRoot, cfg.SiblingsRoot, cfg.WorkerRoot} {
		if d != "" {
			closed = append(closed, d)
		}
	}
	return closed
}

// trialClosedRefusal_internal refuses a trial on a bench where a closed
// directory, or an SDK root, lies under a system root a trial wall keeps
// (`--system-roots minimal`): every wall reads it there whatever the
// trial's read list says.
func trialClosedRefusal_internal(goos string, cfg WallConfig, j Job) error {
	if len(cfg.MinimalRoots) == 0 {
		return errors.New("trial refused: the bench's nova-sandbox did not say its minimal system roots (nova-sandbox roots --system-roots minimal)")
	}
	for _, d := range slices.Concat(trialClosed_internal(cfg, j), cfg.SDKRoots) {
		for _, p := range []string{d, resolvePath_internal(d)} {
			if root := minimalRootOf(goos, cfg.MinimalRoots, p); root != "" {
				return fmt.Errorf("trial refused: %s lies under %s, a system root every wall reads, so a trial attempt would read it: move it out of %s (the referee to ~/schema-referee)", p, root, root)
			}
		}
	}
	return nil
}

// trialContentWalks caches, per resolved directory, what
// trialContentRefusal_internal found in it ("" for clean): a toolchain does
// not change between jobs, and its walk is long. At trialContentWalksMax
// entries it is emptied.
var (
	trialContentWalksMu sync.Mutex
	trialContentWalks   = map[string]string{}
)

const trialContentWalksMax = 256

// trialContentRefusal_internal is why dir (a trial read, a harness binary's
// directory) may not be read by a trial: it holds a directory named
// serialize* or mas-bandwidth, or a go.mod whose module is one of
// mas-bandwidth's (schema's, serialize's): a reference of the work.
func trialContentRefusal_internal(dir string) error {
	r := resolvePath_internal(dir)
	trialContentWalksMu.Lock()
	v, ok := trialContentWalks[r]
	trialContentWalksMu.Unlock()
	if ok {
		if v == "" {
			return nil
		}
		return errors.New(v)
	}
	why := ""
	walkErr := filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // what the worker cannot read, the wall cannot either
		}
		name := strings.ToLower(d.Name())
		switch {
		case d.IsDir() && d.Name() == trialAssetsMarker && filepath.Dir(p) == r:
			// the trial-assets play's own marker (a module cache's
			// .nova-schema/go.mod names the schema module it was filled
			// for), at the read's top by its exact name
			return fs.SkipDir
		case d.IsDir() && p != r && (strings.HasPrefix(name, "serialize") || name == "mas-bandwidth"):
			why = fmt.Sprintf("trial refused: %s holds %s, a reference of the work a trial attempt must not read", dir, p)
		case !d.IsDir() && name == "go.mod":
			if b, err := os.ReadFile(p); err == nil && strings.Contains(strings.SplitN(string(b), "\n", 2)[0], "mas-bandwidth/") {
				why = fmt.Sprintf("trial refused: %s holds %s, a module of mas-bandwidth's a trial attempt must not read", dir, p)
			}
		}
		if why != "" {
			return fs.SkipAll
		}
		return nil
	})
	if walkErr != nil && why == "" {
		why = fmt.Sprintf("trial refused: %s could not be walked: %v", dir, walkErr)
	}
	trialContentWalksMu.Lock()
	if len(trialContentWalks) >= trialContentWalksMax {
		clear(trialContentWalks)
	}
	trialContentWalks[r] = why
	trialContentWalksMu.Unlock()
	if why == "" {
		return nil
	}
	return errors.New(why)
}

// TrialToolMissing is a trial read (a toolchain's directory) this bench
// lacks: found before the attempt (ProbeTrial), a route fault, so the card
// waits for the coordinator rather than run without its toolchain.
type TrialToolMissing struct {
	Dir string
	Err error
}

func (e *TrialToolMissing) Error() string {
	return fmt.Sprintf("trial refused: the toolchain directory %s is not on this bench (%v): install it, or take it out of --trial-read", e.Dir, e.Err)
}

// trialReads_internal are the directories j's walls read for its
// toolchains, from the stream's allow-list (j.TrialRead, entries absolute or
// ~/), each resolved through its links (EvalSymlinks); an entry absent on
// this bench is TrialToolMissing. Refused: an entry CheckWallReads refuses (the home
// or what holds it, a dot-directory of the home, the worker's own
// directories); one that is an SDK root or holds one; one that is, holds or
// lies in a closed directory (trialClosed_internal); one holding a
// serialize* or mas-bandwidth directory or a mas-bandwidth go.mod; and one
// holding a link that leads into a closed directory (a link elsewhere
// outside the list leads where the wall cannot read).
func trialReads_internal(cfg WallConfig, j Job) ([]string, error) {
	goos := cmp.Or(cfg.GOOS, runtime.GOOS)
	if err := trialClosedRefusal_internal(goos, cfg, j); err != nil {
		return nil, err
	}
	if j.TrialRead == "" {
		return nil, nil
	}
	closed := trialClosed_internal(cfg, j)
	home, _ := os.UserHomeDir()
	var out []string
	for _, d := range RefereeDirs(j.TrialRead) {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			return nil, &TrialToolMissing{Dir: d, Err: err}
		}
		if _, err := CheckWallReads([]string{d}, home, cfg.Own); err != nil {
			return nil, fmt.Errorf("trial refused: --trial-read %s: %w", d, err)
		}
		r := resolvePath_internal(d)
		for _, root := range cfg.SDKRoots {
			if samePathUnder_internal(goos, resolvePath_internal(root), r) || samePathUnder_internal(goos, filepath.Clean(root), d) {
				return nil, fmt.Errorf("trial refused: --trial-read %s is the SDK root %s or holds it, and the root holds trees that are no toolchain (serialize-*): name each toolchain's own directory", d, root)
			}
		}
		for _, c := range closed {
			if overlapsOn_internal(goos, d, c) || overlapsOn_internal(goos, r, c) {
				return nil, fmt.Errorf("trial refused: --trial-read %s reaches %s, which a trial attempt never reads", d, c)
			}
		}
		if err := trialContentRefusal_internal(r); err != nil {
			return nil, err
		}
		if err := trialLinksRefusal_internal(goos, d, r, closed); err != nil {
			return nil, err
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// trialLinksRefusal_internal refuses a link in r (the trial read d) that
// leads into a closed directory.
func trialLinksRefusal_internal(goos, d, r string, closed []string) error {
	entries, err := os.ReadDir(r)
	if err != nil {
		return fmt.Errorf("trial refused: --trial-read %s cannot be read: %w", d, err)
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		target := resolvePath_internal(filepath.Join(r, e.Name()))
		for _, c := range closed {
			if overlapsOn_internal(goos, target, c) {
				return fmt.Errorf("trial refused: %s in --trial-read %s links into %s, which a trial attempt never reads", e.Name(), d, c)
			}
		}
	}
	return nil
}

// trialHarnessDirsRefusal_internal holds the harness binary's directories
// (HarnessDirs) to the trial read list's checks: none may reach a closed
// directory or hold a reference of the work.
func trialHarnessDirsRefusal_internal(cfg WallConfig, j Job, dirs []string) error {
	goos := cmp.Or(cfg.GOOS, runtime.GOOS)
	closed := trialClosed_internal(cfg, j)
	for _, d := range dirs {
		for _, c := range closed {
			if overlapsOn_internal(goos, d, c) {
				return fmt.Errorf("trial refused: the harness binary's directory %s reaches %s, which a trial attempt never reads", d, c)
			}
		}
		for _, root := range cfg.SDKRoots {
			if samePathUnder_internal(goos, resolvePath_internal(root), resolvePath_internal(d)) {
				return fmt.Errorf("trial refused: the harness binary's directory %s holds the SDK root %s", d, root)
			}
		}
		if err := trialContentRefusal_internal(d); err != nil {
			return err
		}
		if err := trialLinksRefusal_internal(goos, d, resolvePath_internal(d), closed); err != nil {
			return err
		}
	}
	return nil
}

// trialWallRefusal_internal is why j, a trial attempt, may not run in a
// wall of cfg: a harness that reaches its provider with its own login, or
// not through the key proxy; a write outside the job directory (a shared
// config directory holds other sessions); a read or write that reaches the
// referee's directory, or the referee's directory inside the job's. nil:
// none.
func trialWallRefusal_internal(cfg WallConfig, j Job) error {
	switch {
	case j.Needs.NetOpen:
		return &TrialConfigError{Why: fmt.Sprintf("trial refused: harness %s reaches its provider with its own login and an open network; a trial attempt reaches only the key proxy: run opencode, or claude through the proxy", cmp.Or(j.HarnessName, "?"))}
	case !j.Needs.Proxy || j.ProxyAddr == "":
		return &TrialConfigError{Why: "trial refused: the harness does not reach its model through the worker's key proxy, the one address a trial attempt's wall opens"}
	}
	jobDir := resolvePath_internal(j.JobDir)
	for _, w := range slices.Concat(cfg.WritePaths, j.Needs.Writes) {
		if w != "" && !pathUnder_internal(resolvePath_internal(w), jobDir) {
			return fmt.Errorf("trial refused: the wall would write %s, outside the job directory (another session's state could be read there)", w)
		}
	}
	for _, ref := range RefereeDirs(j.RefereeDir) {
		if overlaps_internal(ref, j.JobDir) {
			return fmt.Errorf("trial refused: the referee's directory %s overlaps the job directory", ref)
		}
		for _, p := range slices.Concat(cfg.ReadPaths, cfg.WritePaths, j.Needs.Writes) {
			if p != "" && overlaps_internal(p, ref) {
				return fmt.Errorf("trial refused: the wall's grant %s reaches the referee's directory %s: move the referee out of every --wall-read", p, ref)
			}
		}
	}
	return nil
}

// TrialCacheDir is, under a trial wall's job directory, where its tools'
// caches go (trialToolEnv_internal): nothing of a trial writes outside it.
const TrialCacheDir = "cache"

// trialToolEnv_internal is env for a trial wall whose reads are reads: the
// tools' caches inside its job directory (Go's build cache, zig's, every
// XDG cache), Go offline (GOPROXY=off, GOFLAGS=-mod=mod, GOTOOLCHAIN=local,
// no checksum database) with its module cache the listed pre-fetched one
// when the trial's read list names a gomodcache* directory (read-only),
// else an empty one in the job; GOROOT only when a read grants it (else go
// finds its own root from its binary). A COURSIER_CACHE under a listed
// coursier* directory is used the same way, offline.
func trialToolEnv_internal(env []string, jobDir, worktree string, reads []string, lang string) ([]string, error) {
	cache := filepath.Join(jobDir, TrialCacheDir)
	modcache := filepath.Join(cache, "gomod")
	coursier := ""
	for _, r := range reads {
		switch base := filepath.Base(r); {
		case strings.HasPrefix(base, "gomodcache"):
			modcache = r
		case strings.HasPrefix(base, "coursier"):
			coursier = r
		}
	}
	for _, d := range []string{filepath.Join(cache, "go-build"), filepath.Join(cache, "zig"), filepath.Join(cache, "gomod")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return env, fmt.Errorf("worker: the trial's cache directory: %w", err)
		}
	}
	set := map[string]string{
		"GOCACHE": filepath.Join(cache, "go-build"), "GOMODCACHE": modcache, "GOPROXY": "off", "GOFLAGS": goModFlag_internal(worktree), "GOWORK": "off",
		"GOTOOLCHAIN": "local", "GOSUMDB": "off", "GONOSUMDB": "", "XDG_CACHE_HOME": cache, "ZIG_GLOBAL_CACHE_DIR": filepath.Join(cache, "zig"),
	}
	if coursier != "" {
		set["COURSIER_CACHE"], set["COURSIER_MODE"] = coursier, "offline"
	}
	path, err := trialPath_internal(env, reads, lang)
	if err != nil {
		return env, err
	}
	set["PATH"] = path
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		name, val, _ := strings.Cut(kv, "=")
		if _, ours := set[strings.ToUpper(name)]; ours {
			continue
		}
		if name == "GOROOT" && !slices.ContainsFunc(reads, func(r string) bool { return pathUnder_internal(resolvePath_internal(val), r) }) {
			continue
		}
		out = append(out, kv)
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if set[name] != "" {
			out = append(out, name+"="+set[name])
		}
	}
	return out, nil
}

// ErrNoMinimalRoots refuses a trial wall on a bench whose nova-sandbox
// cannot say its minimal roots with /dev/shm closed: with its default roots
// every wall reads Linux's /opt (the SDK, serialize in it), and the host's
// /dev/shm carries bytes between walls.
var ErrNoMinimalRoots = errors.New("trial refused: this bench's nova-sandbox does not report `roots --system-roots minimal` with shm=none, so a trial wall would read every system root (Linux's /opt holds the SDK, serialize in it) or share the host's /dev/shm: install the nova-sandbox with --system-roots minimal")

// sandboxProbeRetry is how long a failed probe of nova-sandbox stands
// before the next trial wall asks again.
const sandboxProbeRetry = 10 * time.Minute

// parseSandboxRoots_internal reads `nova-sandbox roots --system-roots
// minimal` (nova-tools #6527): one line per grant in the order applied,
// `<absolute path> ro` or `<absolute path> rw`, one space between, then
// last exactly `shm=none` (the output's one final newline allowed). It is
// refused, whole, for any line that does not parse; a last line other than
// shm=none (shm=host: the host's /dev/shm, shared by every wall); /opt or
// anything under it (Linux's SDK, serialize in it), /dev itself, or
// /dev/shm or anything under it among the grants; an rw grant that is not
// a device file under /dev; or no grant at all. The grants' paths are the
// roots.
func parseSandboxRoots_internal(out string, isDevice func(string) bool) ([]string, error) {
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) < 2 || lines[len(lines)-1] != "shm=none" {
		return nil, fmt.Errorf("the last line is %q, not shm=none, or no grant precedes it", lines[len(lines)-1])
	}
	var roots []string
	for i, line := range lines[:len(lines)-1] {
		f := strings.Split(line, " ")
		if len(f) != 2 || !filepath.IsAbs(f[0]) || filepath.Clean(f[0]) != f[0] || (f[1] != "ro" && f[1] != "rw") {
			return nil, fmt.Errorf("line %d %q is not <absolute path> ro|rw", i+1, line)
		}
		p := f[0]
		switch {
		case pathUnder_internal(p, "/opt"):
			return nil, fmt.Errorf("line %d grants %s, under /opt (the SDK and serialize on Linux)", i+1, p)
		case p == "/dev" || pathUnder_internal(p, "/dev/shm"):
			return nil, fmt.Errorf("line %d grants %s: /dev itself or /dev/shm is shared storage", i+1, p)
		case f[1] == "rw" && (!pathUnder_internal(p, "/dev") || !isDevice(p)):
			return nil, fmt.Errorf("line %d grants %s rw, not a device file under /dev", i+1, p)
		}
		roots = append(roots, p)
	}
	return roots, nil
}

// trialSandbox_internal is the bench's nova-sandbox minimal system roots,
// asked (`nova-sandbox roots --system-roots minimal`, read by
// parseSandboxRoots_internal: /dev/shm closed, SysV IPC and mqueue refused
// by seccomp, shm=none) and kept. A failed answer is ErrNoMinimalRoots,
// kept sandboxProbeRetry, then asked again.
func (w *OSReserveWall) trialSandbox_internal(ctx context.Context) ([]string, error) {
	w.probeMu.Lock()
	defer w.probeMu.Unlock()
	now := time.Now()
	if w.ProbeNow != nil {
		now = w.ProbeNow()
	}
	if !w.probedAt.IsZero() && now.Sub(w.probedAt) < sandboxProbeRetry {
		return w.minimalRoots, w.minimalErr
	}
	goos := cmp.Or(w.Config.GOOS, runtime.GOOS)
	if goos != "linux" {
		w.minimalRoots, w.minimalErr, w.probedAt = nil, fmt.Errorf("%w: trials run on Linux benches only (a subreaper, Landlock's signal scoping, a closed /dev/shm), not %s", ErrNoMinimalRoots, goos), now
		return nil, w.minimalErr
	}
	abiOf, scopeOf, isDev := w.LandlockABI, w.PtraceScope, w.IsDevice
	if abiOf == nil {
		abiOf = landlockABI_internal
	}
	if scopeOf == nil {
		scopeOf = ptraceScope_internal
	}
	if isDev == nil {
		isDev = isDevice_internal
	}
	if abi, err := abiOf(); err != nil || abi < 6 {
		w.minimalRoots, w.minimalErr, w.probedAt = nil, fmt.Errorf("%w: Landlock ABI %d (%v), and a trial needs 6 or later, whose scoping keeps one wall's signals and abstract sockets from another's", ErrNoMinimalRoots, abi, err), now
		return nil, w.minimalErr
	}
	if err := w.probeTrialUsers_internal(ctx); err != nil {
		w.minimalRoots, w.minimalErr, w.probedAt = nil, fmt.Errorf("%w: %w", ErrNoMinimalRoots, err), now
		return nil, w.minimalErr
	}
	if scope, err := scopeOf(); err != nil || scope < 1 {
		w.minimalRoots, w.minimalErr, w.probedAt = nil, fmt.Errorf("%w: kernel.yama.ptrace_scope is %d (%v), and a trial needs 1 or more, so no wall can trace another's processes", ErrNoMinimalRoots, scope, err), now
		return nil, w.minimalErr
	}
	bin := resolveToolBin_internal(cmp.Or(w.Config.SandboxBin, "nova-sandbox"))
	if w.TrialUsers != nil { // a trial user's walls run root's nova-sandbox: its roots are the ones that hold
		bin = filepath.Join(w.TrialUsers.Bin, "nova-sandbox")
	}
	res, err := cmp.Or[edge.Exec](w.Exec, edge.NewOSExec()).Run(ctx, edge.Cmd{Argv: []string{bin, "roots", "--system-roots", "minimal"}, Env: []string{"PATH=" + os.Getenv("PATH")}, CleanEnv: true, Timeout: 30 * time.Second})
	roots, perr := parseSandboxRoots_internal(res.Stdout, isDev)
	w.minimalRoots, w.minimalErr = roots, nil
	switch {
	case err != nil || res.ExitCode != 0:
		w.minimalRoots, w.minimalErr = nil, fmt.Errorf("%w (%s roots --system-roots minimal: exit %d: %s %v)", ErrNoMinimalRoots, bin, res.ExitCode, strings.TrimSpace(res.Stderr), err)
	case perr != nil:
		w.minimalRoots, w.minimalErr = nil, fmt.Errorf("%w (%s roots --system-roots minimal: %w)", ErrNoMinimalRoots, bin, perr)
	}
	if ctx.Err() == nil { // a stop mid-probe is no answer
		w.probedAt = now
	}
	return w.minimalRoots, w.minimalErr
}

// isDevice_internal: p is a device file (no link followed).
func isDevice_internal(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeDevice != 0
}

// ptraceScope_internal is kernel.yama.ptrace_scope.
func ptraceScope_internal() (int, error) {
	b, err := os.ReadFile("/proc/sys/kernel/yama/ptrace_scope")
	if err != nil {
		return -1, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}

// TrialProber checks, before a trial attempt starts, what it will run on
// (OSReserveWall has it; a wall without it faults a trial): the sandbox's
// minimal roots and kernel, and every toolchain of the read list present
// and allowed.
type TrialProber interface {
	ProbeTrial(ctx context.Context, j Job) error
}

// ProbeTrial: see TrialProber. A toolchain the bench lacks is
// TrialToolMissing; a tool the wall's PATH would find outside the grants
// refuses.
func (w *OSReserveWall) ProbeTrial(ctx context.Context, j Job) error {
	tc, err := w.trialConfig_internal(ctx)
	if err != nil {
		return err
	}
	reads, err := trialReads_internal(tc, j)
	if err != nil {
		return err
	}
	if _, err := trialPath_internal(SanitizeWallEnv(w.environ_internal(), j.JobDir), reads, j.TrialLang); err != nil {
		return err
	}
	// no quota holds a trial: the space it may fill is checked before it starts
	return w.TrialRoom(j.JobDir, 1)
}

// TrialSlots is how many trials this bench runs at once: its trial users
// (0: none, so no trial runs).
func (w *OSReserveWall) TrialSlots() int {
	if w.TrialUsers == nil {
		return 0
	}
	return w.TrialUsers.Slots
}

// TrialRoom: the file systems a trial is staged on (dir's, the trial
// users' root) have room for attempts trials at their disk cap each
// (trialDiskCap) beside trialMinFreeBytes kept in reserve, else why not.
// The worker asks it before it takes a trial card, counting every trial it
// holds (pass.go), and again at staging, so no attempt's copy-out fails
// for another's use.
func (w *OSReserveWall) TrialRoom(dir string, attempts int) error {
	free := freeBytes_internal
	if w.TrialUsers != nil && w.TrialUsers.FreeBytes != nil {
		free = w.TrialUsers.FreeBytes
	}
	paths := []string{dir}
	if w.TrialUsers != nil {
		paths = append(paths, w.TrialUsers.Root)
	}
	need := uint64(trialMinFreeBytes) + uint64(max(attempts, 1))*uint64(trialDiskCap)
	for _, p := range paths {
		if n, err := free(p); err != nil || n < need {
			return fmt.Errorf("trial refused: %d bytes free on %s's file system (%v), under the %d %d trials at their %d-byte cap and the reserve need", n, p, err, need, max(attempts, 1), int64(trialDiskCap))
		}
	}
	return nil
}

// goModFlag_internal is a trial's GOFLAGS: -mod=vendor when the tree
// vendors its modules, else -mod=mod (with GOPROXY=off: the listed module
// cache or nothing).
func goModFlag_internal(worktree string) string {
	if fi, err := os.Stat(filepath.Join(worktree, "vendor")); worktree != "" && err == nil && fi.IsDir() {
		return "-mod=vendor"
	}
	return "-mod=mod"
}

// trialTools are the programs a trial's gates and referee run by name: each
// that the trial wall's PATH finds must resolve (through its links) into a
// directory the wall grants, never a distro's (/usr/bin/go) the grants do
// not name.
var trialTools = []string{"go", "gofmt", "zig", "odin", "java", "javac", "kotlin", "kotlinc", "scala-cli", "godot", "haxe", "haxelib"}

// trialAssetsMarker is the directory nova-fleet's trial-assets play writes
// at the top of a cache it fills (gomodcache-schema/.nova-schema), which
// the content check passes by this exact name.
const trialAssetsMarker = ".nova-schema"

// trialLangTools are each trial language's tools (TAGS lang=), checked on
// a trial wall's PATH beside every tool a grant provides.
var trialLangTools = map[string][]string{
	"go": {"go", "gofmt"}, "zig": {"zig"}, "odin": {"odin"}, "java": {"java", "javac"},
	"kotlin": {"kotlin", "kotlinc", "java"}, "scala": {"scala-cli", "java"}, "godot": {"godot"}, "gdscript": {"godot"},
	"haxe": {"haxe", "haxelib"},
}

// trialSystemBins are the system program directories a trial wall reads
// (nova-sandbox's minimal roots), kept on its PATH.
var trialSystemBins = []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}

// trialPath_internal is a trial wall's PATH: the granted directories'
// program directories first (each read itself, its bin, a macOS JDK's
// Contents/Home/bin and Godot.app's Contents/MacOS, those that exist), then
// those of env's PATH the wall can read (the system's program directories
// and what lies in a grant; a bench SDK's bin under /opt or the login's
// ~/.local/bin is dropped, not checked). It is refused when a tool of the
// trial's (one a grant provides, or its language's, lang) is found first
// outside every read: a closed toolchain falling through to a system one.
// A tool neither provides (a distro's java on a zig trial's bench) is no
// toolchain of the trial's.
func trialPath_internal(env, reads []string, lang string) (string, error) {
	return trialPathIn_internal(env, reads, lang, trialSystemBins)
}

// trialPathIn_internal is trialPath_internal with system as the system's
// program directories.
func trialPathIn_internal(env, reads []string, lang string, system []string) (string, error) {
	var dirs []string
	for _, r := range reads {
		for _, d := range []string{r, filepath.Join(r, "bin"), filepath.Join(r, "Contents", "Home", "bin"), filepath.Join(r, "Godot.app", "Contents", "MacOS")} {
			if fi, err := os.Stat(d); err == nil && fi.IsDir() && !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	granted := len(dirs)
	inRead := func(d string) bool {
		rd := resolvePath_internal(d)
		return slices.Contains(system, rd) || slices.ContainsFunc(reads, func(r string) bool { return pathUnder_internal(rd, resolvePath_internal(r)) })
	}
	for _, kv := range env {
		if name, val, _ := strings.Cut(kv, "="); strings.ToUpper(name) == "PATH" {
			for _, d := range filepath.SplitList(val) {
				if d != "" && !slices.Contains(dirs, d) && inRead(d) {
					dirs = append(dirs, d)
				}
			}
		}
	}
	provides := func(tool string) bool {
		return slices.ContainsFunc(dirs[:granted], func(d string) bool {
			fi, err := os.Stat(filepath.Join(d, tool))
			return err == nil && !fi.IsDir()
		})
	}
	for _, tool := range trialTools {
		if !provides(tool) && !slices.Contains(trialLangTools[lang], tool) {
			continue
		}
		for _, d := range dirs {
			p := filepath.Join(d, tool)
			fi, err := os.Stat(p)
			if err != nil || fi.IsDir() || fi.Mode().Perm()&0o111 == 0 {
				continue
			}
			real := resolvePath_internal(p)
			if !slices.ContainsFunc(reads, func(r string) bool { return pathUnder_internal(real, resolvePath_internal(r)) }) {
				return "", &TrialConfigError{Why: fmt.Sprintf("trial refused: %s on the trial wall's PATH is %s, outside the trial's toolchains: add its toolchain's own directory to --trial-read (a closed toolchain must not fall through to another)", tool, real)}
			}
			break
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator)), nil
}

// trialSDKEnv_internal is a trial wall's environment after the bench's
// SDK env.sh (sdk) laid its exports over before: an export it added or
// changed stays only when every absolute path it names lies in one of the
// trial's reads (PATH is the trial's own, trialPath_internal); one that
// names the SDK's other toolchains, or anything outside the grants, is
// dropped, its earlier value (if any) kept.
func trialSDKEnv_internal(before, sdk, reads []string) []string {
	was := map[string]string{}
	for _, kv := range before {
		if k, v, ok := strings.Cut(kv, "="); ok {
			was[k] = v
		}
	}
	granted := func(v string) bool {
		for _, part := range filepath.SplitList(v) {
			if !filepath.IsAbs(part) {
				continue
			}
			rp := resolvePath_internal(part)
			if !slices.ContainsFunc(reads, func(r string) bool { return pathUnder_internal(rp, resolvePath_internal(r)) }) {
				return false
			}
		}
		return true
	}
	var out []string
	for _, kv := range sdk {
		k, v, ok := strings.Cut(kv, "=")
		if old, had := was[k]; !ok || strings.EqualFold(k, "PATH") || (had && old == v) || granted(v) {
			out = append(out, kv)
		} else if had {
			out = append(out, k+"="+old)
		}
	}
	return out
}
