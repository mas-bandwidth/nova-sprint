package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// Trial users (nova-tools #6530, nova-fleet trial-users, "The worker's
// contract"): on a Linux bench the play gives each nova-reserve slot K a
// user of its own, trialK, owning nothing but its directories, and lets the
// login run root's nova-sandbox as it, only with --system-roots minimal
// --net-deny first. A trial's agent, its gates and its candidate's build
// and launches run as trialK: a wall run as the login can change the mode
// and times of the login's files, signal its processes and read their
// /proc files; one run as trialK cannot. For each such wall the worker:
//
//  1. takes a free slot K (a lock file of the bench, so the login's workers
//     never share one), and runs `sudo -n <bin>/nova-trial-reset trialK`;
//  2. makes <root>/in/slotK afresh, <login>:trialK 0750, and writes the
//     wall's inputs there (files 0640 or 0750, group trialK, none writable
//     by the group or others) and its environment as a file, `env` (sudo
//     resets the environment: no --env reaches the wall);
//  3. runs `sudo -n -u trialK <bin>/nova-sandbox --system-roots minimal
//     --net-deny [--net-allow <the trial proxy>] --read <root>/in/slotK
//     --write <root>/slotK --write <root>/out/slotK [--read <toolchain>]...
//     -- /bin/sh -c <trialWrap> ...`: the wrapper copies the inputs into
//     the slot, runs the command there, and copies its named outputs to
//     <root>/out/slotK (the reaper, inside the nova-reserve slot, bounds it
//     and on its bound or a stop runs nova-trial-reset);
//  4. reads the outputs only from <root>/out/slotK: each file opened with
//     O_NOFOLLOW and taken only when lstat shows a regular file owned by
//     trialK, copied out before use (copyTrialOut_internal);
//  5. runs nova-trial-reset trialK again.

// TrialUsers is a bench's trial users as the probe found them (nil: none;
// a trial wall is refused).
type TrialUsers struct {
	// Root holds in/slotK, slotK and out/slotK (/var/lib/nova-trial); Bin
	// root's nova-sandbox and nova-trial-reset (/opt/nova/trial/bin);
	// LockDir the login's slot locks, shared by its workers on the bench;
	// Home the login's home, which no trial user can read.
	Root, Bin, LockDir, Home string
	// Slots is N: trial1..trialN.
	Slots int
	// LookupUser and LookupGroup are trialK's uid and gid (os/user in the
	// binary; a unit test's own).
	LookupUser, LookupGroup func(name string) (int, error)
	// FreeBytes is the space free on a path's file system
	// (freeBytes_internal; a unit test's own).
	FreeBytes func(path string) (uint64, error)
	// HarnessBin is where a trial's harness is run from ("": Bin, the
	// bench's pinned copy; a functional test's own)
	HarnessBin string
	// DiskEvery is how often an attempt's disk use is measured (0:
	// trialDiskEvery); DiskCap its cap (0: trialDiskCap)
	DiskEvery time.Duration
	DiskCap   int64
	// Sleep waits for a slot's next poll (nil: a timer; a test's fake)
	Sleep func(ctx context.Context, d time.Duration) error
	// CopyOut reads a wall's outputs (nil: copyTrialOutTree_internal, by
	// openat2, Linux's); a unit test's own off Linux.
	CopyOut func(out, dst string, uid int, names []string, keep map[string][]string) error
	// Gate holds the wall at its reaper, its slot held, until its start is
	// marked (nil: a FIFO, fifoGate_internal; a unit test's own)
	Gate SlotGate
}

// trialDiskCap is what one trial attempt may hold on disk, its slot's
// scratch and its outputs together: past it the wall is killed, the
// attempt's own fail (diskWatch_internal).
const trialDiskCap = 4 << 30

// trialDiskEvery is how often a trial's disk use is measured.
const trialDiskEvery = 15 * time.Second

// trialMinFreeBytes is the free space a trial's staging needs on the
// worker's root and the trial users' root (no quota holds a trial).
const trialMinFreeBytes = 5 << 30

// TrialUsersRoot and TrialUsersBin are the play's defaults
// (trial_users_root, trial_users_bin).
const (
	TrialUsersRoot = "/var/lib/nova-trial"
	TrialUsersBin  = "/opt/nova/trial/bin"
)

// trialWrap_internal is the trial-user wall's command: $1 the env file, $2
// the working directory under the slot, then the outputs up to "--", then
// the command. Its exit is the command's. Its own tools are named by
// path: the wall's PATH holds only the trial's toolchains.
const trialWrap_internal = `set -e
. "$1"; shift
cwd=$1; shift
outs=
while [ "$1" != "--" ]; do outs="$outs $1"; shift; done; shift
/bin/mkdir -p "$HOME" "$TMPDIR" "$XDG_DATA_HOME" "$XDG_CACHE_HOME"
/bin/cp -R "$NOVA_TRIAL_IN"/. "$NOVA_TRIAL_SLOT"/
cd "$NOVA_TRIAL_SLOT/$cwd"
set +e
"$@"
rc=$?
set -e
for o in $outs; do if [ -e "$NOVA_TRIAL_SLOT/$o" ]; then /bin/cp -R "$NOVA_TRIAL_SLOT/$o" "$NOVA_TRIAL_OUT"/; fi; done
/bin/chmod -R u+rwX,g+rX "$NOVA_TRIAL_OUT" 2>/dev/null || true
exit $rc`

// slotPoll is how often a wait for a trial user's slot tries again.
const slotPoll = 250 * time.Millisecond

// acquire_internal takes a free trial user's slot (a lock file each, held
// for the run), waiting for one up to wait, polling: a slot the bench's
// other trials hold is waited for, never a failure at once. It is the
// slot and its release, and how long it waited (the step's own budget's);
// none free in wait is ErrNoSlot.
func (tu *TrialUsers) acquire_internal(ctx context.Context, wait time.Duration) (int, func(), time.Duration, error) {
	if err := os.MkdirAll(tu.LockDir, 0o700); err != nil {
		return 0, nil, 0, err
	}
	sleep := tu.Sleep
	if sleep == nil {
		sleep = func(c context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-c.Done():
				return c.Err()
			case <-t.C:
				return nil
			}
		}
	}
	var waited time.Duration
	for {
		for k := 1; k <= tu.Slots; k++ {
			f, err := os.OpenFile(filepath.Join(tu.LockDir, "slot"+strconv.Itoa(k)+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
			if err != nil {
				return 0, nil, waited, err
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				_ = f.Close() // taken: the next slot
				continue
			}
			return k, func() { _ = f.Close() }, waited, nil // closing the file drops the lock
		}
		if waited >= wait {
			return 0, nil, waited, fmt.Errorf("%w: every trial user's slot (1..%d) stayed in use for %s", ErrNoSlot, tu.Slots, wait)
		}
		if err := sleep(ctx, slotPoll); err != nil {
			return 0, nil, waited, err
		}
		waited += slotPoll
	}
}

// trialUserRun_internal is a trial wall run as a trial user (above).
func (w *OSReserveWall) trialUserRun_internal(ctx context.Context, j Job, cfg WallConfig, cmdArgv, env []string, timeout time.Duration) (WallRunResult, error) {
	tu := w.TrialUsers
	k, release, waited, err := tu.acquire_internal(ctx, cmp.Or(cfg.ReserveWait, 5*time.Second))
	if err != nil {
		return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
	}
	defer release()
	// the wait for a slot is never the step's: its bound runs from the exec
	// (the reaper's --bound); a long wait is said in the worker's log
	if waited > 0 {
		reportTo(nil, "waiting for a trial user's slot", fmt.Errorf("%s waited %s for a slot", j.Consumer, waited))
	}
	user := "trial" + strconv.Itoa(k)
	in, slot, out := filepath.Join(tu.Root, "in", "slot"+strconv.Itoa(k)), filepath.Join(tu.Root, "slot"+strconv.Itoa(k)), filepath.Join(tu.Root, "out", "slot"+strconv.Itoa(k))
	ex := cmp.Or[edge.Exec](w.Exec, edge.NewOSExec())
	reset := func(c context.Context) error {
		res, err := ex.Run(c, edge.Cmd{Argv: []string{"sudo", "-n", filepath.Join(tu.Bin, "nova-trial-reset"), user}, Timeout: time.Minute})
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("nova-trial-reset %s: exit %d: %s", user, res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return err
	}
	if err := reset(ctx); err != nil {
		return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
	}
	defer func() { reportTo(nil, "resetting "+user+" after its wall", reset(context.WithoutCancel(ctx))) }()
	uid, err := tu.LookupUser(user)
	if err != nil {
		return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
	}
	gid, err := tu.LookupGroup(user)
	if err != nil {
		return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
	}
	if home := tu.Home; home != "" {
		for _, r := range cfg.ReadPaths {
			if pathUnder_internal(resolvePath_internal(r), resolvePath_internal(home)) {
				return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, &TrialConfigError{Why: "trial refused: the wall would read " + r + ", under the login's home, which a trial user cannot read: install it outside the home (the SDK's /opt/nova/sdk, a harness under /opt/nova)"})
			}
		}
	}
	rewrite := func(b []byte) []byte { return []byte(strings.ReplaceAll(string(b), j.JobDir, slot)) }
	if err := prepareTrialIn_internal(in, gid, j.TrialInputs, trialEnvFile_internal(env, j.JobDir, in, slot, out), rewrite); err != nil {
		return WallRunResult{}, fmt.Errorf("%w: the inputs of %s: %w", ErrBeforeStart, user, err)
	}
	flags := []string{"--system-roots", "minimal", "--net-deny"}
	if j.Needs.Proxy && j.ProxyAddr != "" {
		flags = append(flags, "--net-allow", j.ProxyAddr)
	}
	flags = append(flags, "--read", in, "--write", slot, "--write", out)
	for _, r := range cfg.ReadPaths {
		if r != "" && !slices.Contains(flags, r) {
			flags = append(flags, "--read", r)
		}
	}
	args := make([]string, len(cmdArgv)) // the command's own paths of the job's directory are the slot's
	for i, a := range cmdArgv {
		args[i] = strings.ReplaceAll(a, j.JobDir, slot)
	}
	wrapped := append([]string{"/bin/sh", "-c", trialWrap_internal, "trial", filepath.Join(in, "env"), cmp.Or(j.TrialCwd, ".")}, append(slices.Clone(j.TrialOutputs), "--")...)
	wall := append(append(append([]string{"sudo", "-n", "-u", user, filepath.Join(tu.Bin, "nova-sandbox")}, flags...), "--"), append(wrapped, args...)...)
	var argv []string
	argv = append(argv, "nice", "-n", "15", cmp.Or(cfg.ReserveBin, "nova-reserve"), "run")
	if cfg.ReserveDir != "" {
		argv = append(argv, "--dir", cfg.ReserveDir)
	}
	wait := cmp.Or(cfg.ReserveWait, 5*time.Second)
	argv = append(argv, "--wait", wait.String(), "--why", cmp.Or(j.Consumer, "trial"), "--")
	// the start is marked at the reaper's gate, once nova-reserve holds the
	// slot and before the command starts (SlotGate); with no reaper (off
	// Linux, where no bench has trial users) just before the run
	// the gate's name is this attempt's alone: an orphaned reaper of an
	// earlier holder of the slot (its worker killed) never opens it
	gateName, err := gateName_internal(k)
	if err != nil {
		return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
	}
	gate, gatePath := cmp.Or[SlotGate](tu.Gate, fifoGate_internal{}), filepath.Join(tu.LockDir, gateName) // the login's own directory
	gated := j.OnLaunch != nil && len(w.Reaper) >= 2
	if len(w.Reaper) >= 2 {
		argv = append(argv, w.Reaper[0], w.Reaper[1], "--bound", timeout.String(), "--reset", filepath.Join(tu.Bin, "nova-trial-reset"), user)
		if gated {
			argv = append(argv, "--gate", gatePath, "--gate-wait", reapGateWait.String())
		}
		argv = append(argv, "--")
	}
	argv = append(argv, wall...)
	if gated {
		// gates left by a worker killed mid-wall (its deferred remove never
		// ran): this slot's, swept while its lock is held
		if old, err := filepath.Glob(filepath.Join(tu.LockDir, "slot"+strconv.Itoa(k)+".*.gate")); err == nil {
			for _, o := range old {
				reportTo(nil, "removing an old gate of slot "+strconv.Itoa(k), os.Remove(o))
			}
		}
		if err := gate.Make(gatePath); err != nil {
			return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
		}
		defer func() { _ = os.Remove(gatePath) }()
	} else if j.OnLaunch != nil {
		// the start, at the last instant: every check above passed
		if err := j.OnLaunch(); err != nil {
			return WallRunResult{}, fmt.Errorf("%w: %w", ErrBeforeStart, err)
		}
	}
	// the attempt's disk use, measured as it runs: past its cap the wall
	// is killed, and that is the attempt's own fail
	stopWatch := make(chan struct{})
	overDisk := make(chan int64, 1)
	// past the cap the wall itself is ended too: its sudo, stopped when the
	// kill stops its command (sudo suspends itself with its command), would
	// hold it to its bound; the reaper, the login's, ends it
	// the wall is ended by the worker's stop only while no mark is in
	// flight at its gate: a stop during the mark waits for its word, so a
	// start is never marked for a wall the stop killed (gateStop)
	wallCtx, endWall := context.WithCancel(context.WithoutCancel(ctx))
	defer endWall()
	var gs gateStop_internal
	stopped := context.AfterFunc(ctx, func() { gs.stop(endWall) })
	defer stopped()
	var watched sync.WaitGroup
	if j.TrialOutDir != "" {
		watched.Go(func() { w.diskWatch_internal(ctx, ex, user, slot, out, stopWatch, overDisk, endWall) })
	}
	// the gate: the start marked once the reaper is at it, its slot held;
	// either mark failing ends the reaper there, its command never run
	wallDone := make(chan struct{})
	var launched bool
	var launchErr error
	var gating sync.WaitGroup
	if gated {
		gating.Go(func() {
			open, held := gate.Await(gatePath, wallDone)
			if !held {
				return
			}
			select {
			case <-wallDone: // the wall ended as its reaper reached the gate: no start
				reportTo(nil, "letting "+user+"'s wall go at its gate", open(false))
				return
			default:
			}
			if !gs.marking() { // the worker stopped first: no start
				reportTo(nil, "letting "+user+"'s wall go at its gate", open(false))
				return
			}
			launchErr = j.OnLaunch()
			if oerr := open(launchErr == nil); oerr != nil && launchErr == nil {
				// marked, but the reaper gone before its go: a started
				// attempt whose wall did not run (said below), the attempt's fail
				reportTo(nil, "letting "+user+"'s wall go at its gate", oerr)
			}
			launched = launchErr == nil
			gs.decided(endWall)
		})
	}
	res, err := ex.Run(wallCtx, edge.Cmd{Argv: argv, Dir: in, CleanEnv: true, Env: []string{"PATH=" + cmp.Or(os.Getenv("PATH"), "/usr/bin:/bin")}, Timeout: wait + timeout + reapBoundGrace, MaxBytes: cfg.OutputMax})
	close(wallDone)
	gating.Wait()
	// whatever of the trial user outlived its wall (a backgrounded process:
	// nova-sandbox's death signal reaches its child alone) is killed before
	// any output is read, so nothing swaps a path as it is read
	killOnly := func() error {
		kr, kerr := ex.Run(context.WithoutCancel(ctx), edge.Cmd{Argv: []string{"sudo", "-n", filepath.Join(tu.Bin, "nova-trial-reset"), "--kill", user}, Timeout: time.Minute})
		if kerr == nil && kr.ExitCode != 0 {
			kerr = fmt.Errorf("nova-trial-reset --kill %s: exit %d: %s", user, kr.ExitCode, strings.TrimSpace(kr.Stderr))
		}
		return kerr
	}
	close(stopWatch)
	watched.Wait()
	killErr := killOnly()
	var diskErr error
	select {
	case n := <-overDisk:
		diskErr = fmt.Errorf("%w: the attempt held %d bytes on disk, past its %d-byte cap: its wall was killed", errTrialOutCap, n, w.diskCap_internal())
	default:
	}
	result := WallRunResult{ExitCode: res.ExitCode, Stdout: []byte(res.Stdout), Stderr: []byte(res.Stderr), Output: []byte(strings.TrimPrefix(res.Stdout+"\n"+res.Stderr, "\n")), Argv: argv, PID: res.PID, Elapsed: res.Duration, Truncated: res.Truncated}
	// outputs not read whole are noted so (markTrialIncomplete_internal):
	// the collect then commits nothing of them, never a missing file as a
	// deletion
	if j.TrialOutDir != "" {
		cerr := fmt.Errorf("killing what %s left before its outputs are read (none read): %w", user, killErr)
		if killErr == nil {
			cerr = w.roomToCopy_internal(filepath.Dir(j.TrialOutDir))
		}
		if killErr == nil && cerr == nil {
			cerr = diskErr // over its disk cap: the attempt's own, its outputs not taken
		}
		if killErr == nil && cerr == nil {
			cerr = w.copyOut_internal(out, j.TrialOutDir, uid, j.TrialOutputs, j.TrialKeep)
		}
		if cerr != nil {
			reportTo(nil, "taking the outputs of "+user, cerr)
			if merr := markTrialIncomplete_internal(j.TrialOutDir, cerr); merr != nil {
				return WallRunResult{}, fmt.Errorf("the outputs of %s are incomplete (%v) and that could not be noted: %w", user, cerr, merr)
			}
		}
	} else if killErr != nil {
		reportTo(nil, "killing what "+user+" left before its outputs are read (none read)", killErr)
	}
	switch {
	case gated && !launched && launchErr != nil:
		return result, fmt.Errorf("%w: %w", ErrBeforeStart, launchErr)
	case gated && !launched && noSlot_internal(res):
		return result, fmt.Errorf("%w: %w: waited %s", ErrBeforeStart, ErrNoSlot, wait)
	case gated && !launched:
		// the wall ended before its reaper reached the gate: nova-reserve's
		// own error, a stop; nothing of the attempt ran
		return result, fmt.Errorf("%w: the wall ended before its slot's gate (exit %d: %s): %v", ErrBeforeStart, res.ExitCode, strings.TrimSpace(res.Stderr), err)
	case noSlot_internal(res):
		return result, fmt.Errorf("%w: waited %s", ErrNoSlot, wait)
	case gated && launched && res.ExitCode == reapGateExit && strings.Contains(res.Stderr, reapGateMarker):
		// marked, and the reaper ended at its gate all the same: never a
		// run read as the attempt's own
		return result, fmt.Errorf("the wall's reaper ended at its gate after the start was marked: its command never ran: %s", strings.TrimSpace(res.Stderr))
	case diskErr != nil:
		// killed past its disk cap (its wall ended with it, so the run reads
		// as stopped): the attempt's own end, its outputs noted untaken
		return result, nil
	case err == nil && res.ExitCode == reapBoundExit && strings.Contains(res.Stderr, reapBoundMarker):
		return result, &WallTimeoutError{Err: fmt.Errorf("killed at its bound of %s: %s", timeout, reapBoundMarker)}
	case err != nil:
		var xe *edge.ExecError
		if errors.As(err, &xe) && xe.Kind == edge.ErrTimeout {
			return result, &WallTimeoutError{Err: err}
		}
		return result, err
	}
	return result, nil
}

// roomToCopy_internal: dir's file system has trialMinFreeBytes free for
// the outputs' copy, else why not (the worker's: the copy is not made, and
// noted incomplete).
func (w *OSReserveWall) roomToCopy_internal(dir string) error {
	free := freeBytes_internal
	if w.TrialUsers.FreeBytes != nil {
		free = w.TrialUsers.FreeBytes
	}
	if n, err := free(dir); err != nil || n < trialMinFreeBytes {
		return fmt.Errorf("%d bytes free on %s's file system (%v), under the %d the outputs' copy needs", n, dir, err, trialMinFreeBytes)
	}
	return nil
}

// copyOut_internal reads a trial user's outputs: openat2 beneath the
// output directory on Linux (copyTrialOutTree_internal); a unit test's
// copier when set.
func (w *OSReserveWall) copyOut_internal(out, dst string, uid int, names []string, keep map[string][]string) error {
	if w.TrialUsers.CopyOut != nil {
		return w.TrialUsers.CopyOut(out, dst, uid, names, keep)
	}
	return copyTrialOutTree_internal(out, dst, uid, names, keep)
}

// trialEnvFile_internal is env as the trial wall's env file: each name
// exported, single-quoted; a value naming jobDir names the slot instead, and
// the wall's own names (NOVA_TRIAL_IN, _SLOT, _OUT) and its home and caches
// under the slot are set last.
func trialEnvFile_internal(env []string, jobDir, in, slot, out string) []byte {
	var b strings.Builder
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }
	for _, kv := range env {
		name, val, ok := strings.Cut(kv, "=")
		if !ok || name == "" || strings.ContainsAny(name, " =;'\"$`\\\n") {
			continue
		}
		if jobDir != "" && (val == jobDir || strings.HasPrefix(val, jobDir+string(filepath.Separator))) {
			val = slot + strings.TrimPrefix(val, jobDir)
		}
		fmt.Fprintf(&b, "export %s=%s\n", name, quote(val))
	}
	for _, kv := range [][2]string{{"NOVA_TRIAL_IN", in}, {"NOVA_TRIAL_SLOT", slot}, {"NOVA_TRIAL_OUT", out},
		{"HOME", filepath.Join(slot, "home")}, {"TMPDIR", filepath.Join(slot, "tmp")}, {"XDG_DATA_HOME", filepath.Join(slot, "data")},
		{"XDG_CACHE_HOME", filepath.Join(slot, TrialCacheDir)}, {"GOCACHE", filepath.Join(slot, TrialCacheDir, "go-build")},
		{"ZIG_GLOBAL_CACHE_DIR", filepath.Join(slot, TrialCacheDir, "zig")}} {
		fmt.Fprintf(&b, "export %s=%s\n", kv[0], quote(kv[1]))
	}
	return []byte(b.String())
}

// prepareTrialIn_internal makes in afresh, the login's with group gid,
// 0750, and copies each input there (name to its source, a file or a
// directory; links are not followed), every directory 0750 and file 0640
// (0750 when executable), group gid, and the env file.
func prepareTrialIn_internal(in string, gid int, inputs map[string]string, envFile []byte, rewrite func([]byte) []byte) error {
	if err := removeTree_internal(in); err != nil {
		return err
	}
	if err := os.MkdirAll(in, 0o750); err != nil {
		return err
	}
	if err := os.Chmod(in, 0o750); err != nil {
		return err
	}
	if err := os.Chown(in, -1, gid); err != nil {
		return err
	}
	for _, name := range slices.Sorted(mapsKeys_internal(inputs)) {
		if !filepath.IsLocal(name) {
			return fmt.Errorf("input %q is not a name under the slot", name)
		}
		if err := copyTrialIn_internal(inputs[name], filepath.Join(in, name), gid, rewrite); err != nil {
			return err
		}
	}
	env := filepath.Join(in, "env")
	if err := os.WriteFile(env, envFile, 0o640); err != nil {
		return err
	}
	if err := os.Chmod(env, 0o640); err != nil { // the login's umask must not narrow it past trialK's group
		return err
	}
	return os.Chown(env, -1, gid)
}

func mapsKeys_internal(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// copyTrialIn_internal copies src to dst for a trial user's inputs (links
// skipped: none followed).
func copyTrialIn_internal(src, dst string, gid int, rewrite func([]byte) []byte) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.MkdirAll(to, 0o750); err != nil {
				return err
			}
			if err := os.Chmod(to, 0o750); err != nil {
				return err
			}
			return os.Chown(to, -1, gid)
		case info.Mode().IsRegular():
			mode := os.FileMode(0o640)
			if info.Mode()&0o111 != 0 {
				mode = 0o750
			}
			if err := copyFile_internal(p, to, mode, -1); err != nil {
				return err
			}
			if filepath.Base(p) == JobMDName && rewrite != nil {
				if b, err := os.ReadFile(to); err == nil {
					if err := os.WriteFile(to, rewrite(b), mode); err != nil {
						return err
					}
				}
			}
			if err := os.Chmod(to, mode); err != nil {
				return err
			}
			return os.Chown(to, -1, gid)
		}
		return nil // a link or a special file is not an input
	})
}

// ownedBy_internal: fi's owner is uid.
func ownedBy_internal(fi os.FileInfo, uid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}

// copyFile_internal copies src (opened with O_NOFOLLOW; with owner >= 0,
// only a regular file of that owner once open) to a new dst of mode.
func copyFile_internal(src, dst string, mode os.FileMode, owner int) error {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // read only
	fi, err := in.Stat()
	if err != nil || !fi.Mode().IsRegular() || (owner >= 0 && !ownedBy_internal(fi, owner)) {
		return fmt.Errorf("%s is not a regular file of the trial's (%v)", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// probeTrialUsers_internal checks the bench's trial users and the play's
// sudo rule (its receipt): root's nova-sandbox and nova-trial-reset in
// Bin, the directories under Root, and the login's sudo allowing both for
// trial1 with no password.
func (w *OSReserveWall) probeTrialUsers_internal(ctx context.Context) error {
	tu := w.TrialUsers
	if tu == nil || tu.Slots < 1 {
		return errors.New("this bench has no trial users (nova-fleet trial-users; nova-tools #6530)")
	}
	for _, p := range []string{filepath.Join(tu.Bin, "nova-sandbox"), filepath.Join(tu.Bin, "nova-trial-reset"), filepath.Join(tu.Root, "in"), filepath.Join(tu.Root, "out")} {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("the trial users' %s is missing (nova-fleet trial-users): %w", p, err)
		}
	}
	ex := cmp.Or[edge.Exec](w.Exec, edge.NewOSExec())
	for _, argv := range [][]string{
		{"sudo", "-n", "-l", "-u", "trial1", filepath.Join(tu.Bin, "nova-sandbox"), "--system-roots", "minimal", "--net-deny", "--", "/bin/true"},
		{"sudo", "-n", "-l", filepath.Join(tu.Bin, "nova-trial-reset"), "trial1"},
	} {
		res, err := ex.Run(ctx, edge.Cmd{Argv: argv, Timeout: 30 * time.Second})
		if err != nil || res.ExitCode != 0 {
			return fmt.Errorf("sudo does not let this login run %s (nova-fleet trial-users' rule): exit %d %v", strings.Join(argv[2:], " "), res.ExitCode, err)
		}
	}
	return nil
}

// TrialPromptName is the file in a trial's job directory (copied into its
// slot) that holds what the harness's command line would have carried at
// length: the brief, which ps would show every user of the bench.
const TrialPromptName = "PROMPT.md"

// trialPromptMax is the longest argument a trial's harness command keeps:
// a longer one (the prompt) is moved into TrialPromptName.
const trialPromptMax = 256

// trialPromptFile_internal moves argv's long arguments (the prompt) into
// j's TrialPromptName, a copied-in input, and puts in their place one line
// that names the file; argv is otherwise unchanged.
func trialPromptFile_internal(j *Job, argv []string) ([]string, error) {
	var long []string
	out := slices.Clone(argv)
	p := filepath.Join(j.JobDir, TrialPromptName)
	for i, a := range out {
		if i > 0 && len(a) > trialPromptMax {
			long = append(long, a)
			out[i] = "Read " + p + ": it is your task, in full."
		}
	}
	if len(long) == 0 {
		return argv, nil
	}
	if err := os.MkdirAll(j.JobDir, 0o700); err != nil {
		return argv, fmt.Errorf("the trial's prompt file: %w", err)
	}
	if err := os.WriteFile(p, []byte(strings.Join(long, "\n\n")+"\n"), 0o600); err != nil {
		return argv, fmt.Errorf("the trial's prompt file: %w", err)
	}
	if j.TrialInputs != nil {
		inputs := maps.Clone(j.TrialInputs)
		inputs[TrialPromptName] = p
		j.TrialInputs = inputs
	}
	return out, nil
}

// diskCap_internal is an attempt's disk cap.
func (w *OSReserveWall) diskCap_internal() int64 {
	if w.TrialUsers.DiskCap > 0 {
		return w.TrialUsers.DiskCap
	}
	return trialDiskCap
}

// diskWatch_internal measures user's slot scratch and outputs every
// DiskEvery while the attempt runs (du as the trial user itself, in a wall
// of its own, the one command its sudo rule allows: nova-sandbox), and
// when they pass the attempt's cap sends the size on over and kills the
// user's processes (nova-trial-reset --kill) and ends the wall (endWall).
// It returns when stop closes.
func (w *OSReserveWall) diskWatch_internal(ctx context.Context, ex edge.Exec, user, slot, out string, stop <-chan struct{}, over chan<- int64, endWall func()) {
	tu := w.TrialUsers
	every := cmp.Or(tu.DiskEvery, trialDiskEvery)
	sleep := tu.Sleep
	if sleep == nil {
		sleep = func(c context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-c.Done():
				return c.Err()
			case <-t.C:
				return nil
			}
		}
	}
	wctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	go func() {
		select {
		case <-stop:
		case <-ctx.Done():
		}
		cancel()
	}()
	for {
		if sleep(wctx, every) != nil {
			return
		}
		res, err := ex.Run(wctx, edge.Cmd{Argv: []string{"sudo", "-n", "-u", user, filepath.Join(tu.Bin, "nova-sandbox"), "--system-roots", "minimal", "--net-deny",
			"--read", slot, "--read", out, "--", "/usr/bin/du", "-sxb", slot, out}, Dir: out, Timeout: time.Minute}) // a wall's cwd is in it: the outputs' (the login's group reads it)
		if err != nil || wctx.Err() != nil {
			continue // a measure that did not run: the next one
		}
		var total int64
		for _, line := range strings.Split(res.Stdout, "\n") {
			if f := strings.Fields(line); len(f) > 0 {
				if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
					total += n
				}
			}
		}
		if total > w.diskCap_internal() {
			over <- total
			_, kerr := ex.Run(context.WithoutCancel(ctx), edge.Cmd{Argv: []string{"sudo", "-n", filepath.Join(tu.Bin, "nova-trial-reset"), "--kill", user}, Timeout: time.Minute})
			reportTo(nil, "killing "+user+" past its disk cap", kerr)
			endWall()
			return
		}
	}
}
