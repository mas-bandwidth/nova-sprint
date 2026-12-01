package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// ReapArg is the hidden argument of nova-sprint that runs ReapMain: the
// worker puts `<nova-sprint> --internal-reap -- ` before every trial wall
// command on Linux (OSReserveWall.Reaper), so what the wall leaves running
// is ended with it, wherever it went (setsid, a cleared environment, cwd /).
const ReapArg = "--internal-reap"

// The reaper's bound (--bound D): its command is killed, with every
// descendant, D after it starts; the reaper then says so on stderr and
// exits reapBoundExit.
const (
	reapBoundMarker = "nova-sprint reaper: the command's bound ran out"
	reapBoundExit   = 124
	// reapBoundGrace is how far past a reaped command's bound the worker's
	// own edge bound waits for the reaper (its slot wait apart).
	reapBoundGrace = 30 * time.Second
)

// The reaper's gate (--gate F, a trial's): inside its nova-reserve slot,
// before its command starts and before its bound runs, the reaper opens
// the FIFO F for reading, which the worker holds open for writing
// (SlotGate), and reads one byte: 'g' starts the command (the worker has
// marked the start), anything else or none ends the reaper, its command
// never run, saying so on stderr with reapGateExit. So a trial's start is
// marked only once its slot is held: a no-slot after the mark is no more
// (TrialIsolation.tla MarkStart: the slot is a check before it).
const (
	reapGateMarker = "nova-sprint reaper: not started at the gate"
	reapGateExit   = 125
	// reapGateWait is how long a reaper waits at its gate (--gate-wait):
	// a worker marks a start in moments, so a reaper still waiting is an
	// orphan (its worker killed) and ends, its slot freed, its command
	// never run.
	reapGateWait = 2 * time.Minute
)

// passGate_internal is the reaper's side of the gate at path: true only
// on the worker's 'g'. wait bounds only the open, the worker's arrival
// (an orphan's gate is never opened): once the worker has it open, the
// reaper waits for its word with no clock, since a mark in flight must
// never be cut short (a worker that dies closes its end: EOF, no run).
// ctx ending (a SIGTERM) before the open ends it too.
func passGate_internal(ctx context.Context, path string, wait time.Duration) bool {
	opened := make(chan *os.File, 1)
	go func() { // a blocked open of an orphan's gate is ended with the reaper
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "nova-sprint %s: the gate %s: %v\n", ReapArg, path, err)
		}
		opened <- f
	}()
	t := time.NewTimer(wait)
	defer t.Stop()
	var f *os.File
	select {
	case f = <-opened:
	case <-t.C:
		fmt.Fprintf(os.Stderr, "nova-sprint %s: no word at the gate %s within %s\n", ReapArg, path, wait)
		return false
	case <-ctx.Done():
		return false
	}
	if f == nil {
		return false
	}
	defer func() { _ = f.Close() }() // read only
	b := make([]byte, 1)
	n, _ := io.ReadFull(f, b)
	return n == 1 && b[0] == 'g'
}

// ReapMain runs argv (after a leading "--") as a child and returns its
// exit (128 + the signal for one a signal ended). On Linux the reaper is a
// child subreaper (prctl PR_SET_CHILD_SUBREAPER): every descendant that
// outlives its parent is re-parented to it, not to init, and once argv has
// ended the reaper kills and reaps every child it has left, until none is
// left. Elsewhere it runs argv and returns its exit: macOS has no
// subreaper, and a trial there relies on the process group, the job sweep
// (jobtree.go) and the move of the attempt's tree out of its wall's reach
// (moveTrialTree_internal). ctx ending (the worker's stop) signals argv.
func ReapMain(ctx context.Context, args []string) int {
	var bound time.Duration
	if len(args) >= 2 && args[0] == "--bound" {
		d, err := time.ParseDuration(args[1])
		if err != nil || d <= 0 {
			fmt.Fprintf(os.Stderr, "nova-sprint %s: --bound takes a positive duration, not %s (%v)\n", ReapArg, args[1], err)
			return 2
		}
		bound, args = d, args[2:]
	}
	var reset []string // a trial user's wall: its processes are not the login's to kill, so the reset kills them
	if len(args) >= 3 && args[0] == "--reset" {
		reset, args = []string{"sudo", "-n", args[1], args[2]}, args[3:]
	}
	gate, gateWait := "", reapGateWait // a trial's: its command waits there, its slot held, until its start is marked
	if len(args) >= 2 && args[0] == "--gate" {
		gate, args = args[1], args[2:]
	}
	if len(args) >= 2 && args[0] == "--gate-wait" {
		d, err := time.ParseDuration(args[1])
		if err != nil || d <= 0 {
			fmt.Fprintf(os.Stderr, "nova-sprint %s: --gate-wait takes a positive duration, not %s (%v)\n", ReapArg, args[1], err)
			return 2
		}
		gateWait, args = d, args[2:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "nova-sprint "+ReapArg+": no command after --; it is run only by nova-sprint worker")
		return 2
	}
	if err := becomeSubreaper_internal(); err != nil {
		fmt.Fprintln(os.Stderr, "nova-sprint "+ReapArg+": "+err.Error())
		return 125
	}
	if gate != "" && !passGate_internal(ctx, gate, gateWait) {
		fmt.Fprintln(os.Stderr, reapGateMarker)
		return reapGateExit
	}
	cmd := exec.Command(args[0], args[1:]...)
	end := func() {
		if len(reset) > 0 {
			if err := exec.Command(reset[0], reset[1:]...).Run(); err != nil {
				fmt.Fprintf(os.Stderr, "nova-sprint %s: %s: %v\n", ReapArg, strings.Join(reset[2:], " "), err)
			}
		}
		killDescendants_internal(cmd.Process)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "nova-sprint "+ReapArg+": "+err.Error())
		return 127
	}
	done := make(chan struct{})
	var expire <-chan time.Time
	if bound > 0 {
		t := time.NewTimer(bound)
		defer t.Stop()
		expire = t.C
	}
	var boundRan atomic.Bool
	go func() {
		select {
		case <-expire:
			boundRan.Store(true)
			end()
		case <-ctx.Done():
			// the worker's timeout or stop (SIGTERM to the group, the
			// reaper's own caught by its context): every descendant is
			// killed now, adopted or not, ignoring SIGTERM or not, before
			// the group's SIGKILL could end the reaper first
			end()
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	reapOrphans_internal()

	var xe *exec.ExitError
	switch {
	case boundRan.Load():
		fmt.Fprintf(os.Stderr, "%s (%s)\n", reapBoundMarker, bound)
		return reapBoundExit
	case ctx.Err() != nil:
		return 128 + int(syscall.SIGTERM)
	case err == nil:
		return 0
	case errors.As(err, &xe):
		if ws, ok := xe.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return xe.ExitCode()
	}
	return 1
}

// procChildren_internal are the pids, of the /proc at root, whose parent
// is self (the 4th field of /proc/<pid>/stat, after the command's
// parenthesised name).
func procChildren_internal(root string, self int) []int {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if ppid, ok := procParent_internal(root, e.Name()); ok && ppid == self {
			out = append(out, pid)
		}
	}
	return out
}

// procDescendants_internal are every pid, of the /proc at root, below
// self in the parent tree.
func procDescendants_internal(root string, self int) []int {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	kids := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if ppid, ok := procParent_internal(root, e.Name()); ok {
			kids[ppid] = append(kids[ppid], pid)
		}
	}
	var out []int
	for queue := []int{self}; len(queue) > 0; queue = queue[1:] {
		for _, k := range kids[queue[0]] {
			out = append(out, k)
			queue = append(queue, k)
		}
	}
	return out
}

// procParent_internal is the parent of /proc/<name> at root: the 4th
// field of its stat, after the command's parenthesised name.
func procParent_internal(root, name string) (int, bool) {
	b, err := os.ReadFile(filepath.Join(root, name, "stat"))
	if err != nil {
		return 0, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(f[1])
	return ppid, err == nil
}
