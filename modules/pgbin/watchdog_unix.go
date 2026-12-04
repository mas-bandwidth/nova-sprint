//go:build unix

package pgbin

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// watchdogScript stops the server ($3 = pg_ctl, -m immediate) once the test process ($1) is gone while its data
// directory ($2) is still there; it exits on its own once the data directory is (the test ended and t.TempDir removed
// it). pg_ctl daemonizes the postmaster, so a test binary killed before its cleanup (a timeout, SIGKILL, a killed
// process group) left every server it had started running, each holding its data directory on a tmpfs /tmp: 150 of them
// on amd-2 and on amd-3 on 2026-12-03, 7 GB each host, all of it in swap by the next day.
const watchdogScript = `while kill -0 "$1" 2>/dev/null && [ -d "$2" ]; do sleep 1; done
[ -d "$2" ] && "$3" -D "$2" -m immediate stop >/dev/null 2>&1
exit 0`

// watch starts the watchdog for the server in data, in a process group of its own so that killing the test's group
// leaves it to clean up. Nothing waits for it: it is released, and an orphan is reaped by init.
func watch(pgCtl, data string, env []string) error {
	cmd := exec.Command("/bin/sh", "-c", watchdogScript, "pgbin-watchdog", strconv.Itoa(os.Getpid()), data, pgCtl)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
