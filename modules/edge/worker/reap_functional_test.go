package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// reaperBinary_internal builds nova-sprint, whose --internal-reap is
// ReapMain, into a temporary directory: the reaper runs as a process of
// its own, never in the test's (a subreaper kills its every descendant, a
// concurrent test's among them).
func reaperBinary_internal(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the subreaper is Linux's")
	}
	bin := filepath.Join(t.TempDir(), "nova-sprint")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/mas-bandwidth/nova-sprint/cmd/nova-sprint").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// gone_internal waits up to five seconds for the process in pidFile to be
// gone.
func gone_internal(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(b))
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat("/proc/" + pid); os.IsNotExist(err) {
			return
		}
	}
	t.Fatalf("the escaped grandchild %s outlived the reaper", pid)
}

// escape_internal is a shell script that leaves a grandchild in a session
// of its own, with a cleared environment, cwd / and SIGTERM ignored,
// writing its pid to pidFile, then waits (wait) or ends.
func escape_internal(pidFile string, wait bool) string {
	tail := "sleep 0.3"
	if wait {
		tail = "sleep 300"
	}
	return fmt.Sprintf(`cd / && env -i setsid sh -c 'trap "" TERM; echo $$ > %s; exec sleep 300' & %s`, pidFile, tail)
}

// TestFunctionalReaperEndsWhatEscapes (functional tier, Linux: a real
// process tree and a built nova-sprint): a command that leaves an escaped
// grandchild behind ends; the reaper kills the grandchild before it exits.
func TestFunctionalReaperEndsWhatEscapes(t *testing.T) {
	t.Parallel()
	bin := reaperBinary_internal(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	if out, err := exec.Command(bin, ReapArg, "--", "sh", "-c", escape_internal(pidFile, false)).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	gone_internal(t, pidFile)
}

// TestFunctionalReaperOnTimeout (functional tier, Linux): the worker's exec
// times a reaped command out (SIGTERM to its group, SIGKILL after the
// grace); the escaped grandchild, ignoring SIGTERM, is killed by the reaper
// before the group's SIGKILL could end it, and nothing survives.
func TestFunctionalReaperOnTimeout(t *testing.T) {
	t.Parallel()
	bin := reaperBinary_internal(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	_, err := edge.NewOSExec().Run(context.Background(), edge.Cmd{Argv: []string{bin, ReapArg, "--", "sh", "-c", escape_internal(pidFile, true)}, Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("the command was not timed out")
	}
	gone_internal(t, pidFile)
}

// TestFunctionalReaperBound (functional tier, Linux): a reaped command's
// bound runs from its own start: with --bound 2s a command that would run
// 300 s, and its escaped grandchild, are killed at 2 s, the reaper says so
// and exits reapBoundExit, well before edge's backstop.
func TestFunctionalReaperBound(t *testing.T) {
	t.Parallel()
	bin := reaperBinary_internal(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	start := time.Now()
	res, err := edge.NewOSExec().Run(context.Background(), edge.Cmd{Argv: []string{bin, ReapArg, "--bound", "2s", "--", "sh", "-c", escape_internal(pidFile, true)}, Timeout: time.Minute})
	took := time.Since(start)
	if err != nil || res.ExitCode != reapBoundExit || !strings.Contains(res.Stderr, reapBoundMarker) {
		t.Fatalf("exit %d, %v, stderr %q: want the reaper's bound exit and its line", res.ExitCode, err, res.Stderr)
	}
	if took < 2*time.Second || took > 10*time.Second {
		t.Fatalf("killed after %s, want at its 2 s bound", took)
	}
	gone_internal(t, pidFile)
}
