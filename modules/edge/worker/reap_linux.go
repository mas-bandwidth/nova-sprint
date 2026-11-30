//go:build linux

package worker

import (
	"os"
	"syscall"
	"time"
)

const prSetChildSubreaper_internal = 36 // PR_SET_CHILD_SUBREAPER, linux/prctl.h

func becomeSubreaper_internal() error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper_internal, 1, 0); e != 0 {
		return e
	}
	return nil
}

// reapOrphans_internal kills and reaps every child the reaper has, until
// it has none: each a descendant of argv re-parented here.
func reapOrphans_internal() {
	for range 1000 {
		kids := procChildren_internal("/proc", os.Getpid())
		if len(kids) == 0 {
			return
		}
		for _, pid := range kids {
			_ = syscall.Kill(pid, syscall.SIGKILL) // gone already is as good
		}
		for {
			pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
			if pid <= 0 || err != nil {
				break
			}
		}
	}
}

// killDescendants_internal SIGKILLs every descendant of the reaper, again
// until none is left (a fork racing the kill), reaping what it adopted.
func killDescendants_internal(_ *os.Process) {
	for range 200 {
		pids := procDescendants_internal("/proc", os.Getpid())
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL) // gone already is as good
		}
		for {
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
}
