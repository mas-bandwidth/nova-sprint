package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ReapArg is the hidden argument of nova-sprint that runs ReapMain: the
// worker puts `<nova-sprint> --internal-reap -- ` before every trial wall
// command on Linux (OSReserveWall.Reaper), so what the wall leaves running
// is ended with it, wherever it went (setsid, a cleared environment, cwd /).
const ReapArg = "--internal-reap"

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
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "nova-sprint "+ReapArg+": "+err.Error())
		return 127
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// the worker's timeout or stop (SIGTERM to the group, the
			// reaper's own caught by its context): every descendant is
			// killed now, adopted or not, ignoring SIGTERM or not, before
			// the group's SIGKILL could end the reaper first
			killDescendants_internal(cmd.Process)
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	reapOrphans_internal()
	var xe *exec.ExitError
	switch {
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
