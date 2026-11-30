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
			killPid_internal(pid)
		}
		for {
			pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
			if pid <= 0 || err != nil {
				break
			}
		}
	}
}

const (
	sysPidfdOpen_internal       = 434 // pidfd_open, every Linux architecture
	sysPidfdSendSignal_internal = 424 // pidfd_send_signal
)

// killPid_internal SIGKILLs pid through a pidfd where the kernel has them
// (the pid cannot be recycled between finding and killing it), else by
// kill(2).
func killPid_internal(pid int) {
	if fd, _, e := syscall.Syscall(sysPidfdOpen_internal, uintptr(pid), 0, 0); e == 0 {
		_, _, e = syscall.Syscall6(sysPidfdSendSignal_internal, fd, uintptr(syscall.SIGKILL), 0, 0, 0, 0)
		_ = syscall.Close(int(fd))        // the worker's own descriptor
		if e == 0 || e == syscall.ESRCH { // sent, or gone already
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL) // gone already is as good
}

// killDescendants_internal SIGKILLs every descendant of the reaper, again
// until none is left (a fork racing the kill), reaping what it adopted,
// backing off between rounds.
func killDescendants_internal(_ *os.Process) {
	wait := time.Millisecond
	for range 200 {
		pids := procDescendants_internal("/proc", os.Getpid())
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids {
			killPid_internal(pid)
		}
		for {
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		time.Sleep(wait)
		wait = min(2*wait, 64*time.Millisecond)
	}
}
