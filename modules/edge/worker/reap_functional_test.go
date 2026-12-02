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

// TestFunctionalReaperGate (functional tier, Linux: a built nova-sprint
// and a real FIFO): the reaper's command waits at its gate for the
// worker's word (fifoGate_internal), runs on a go and never on a refusal
// (reapGateExit, said on stderr); and a wall that ends without reaching
// the gate (nova-reserve's no-slot) leaves the worker's Await false, not
// blocked.
func TestFunctionalReaperGate(t *testing.T) {
	t.Parallel()
	bin := reaperBinary_internal(t)
	g := fifoGate_internal{}
	for _, start := range []bool{true, false} {
		dir := t.TempDir()
		gate, ran := filepath.Join(dir, "slot1.gate"), filepath.Join(dir, "ran")
		if err := g.Make(gate); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, ReapArg, "--bound", "1m", "--gate", gate, "--", "touch", ran)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		open, held := g.Await(gate, done)
		if !held {
			t.Fatal("the reaper never reached its gate")
		}
		if err := open(start); err != nil {
			t.Fatal(err)
		}
		werr := cmd.Wait()
		close(done)
		_, serr := os.Stat(ran)
		if start && (werr != nil || serr != nil) {
			t.Fatalf("let go at the gate: %v, ran %v: want its command run", werr, serr)
		}
		if !start && (cmd.ProcessState.ExitCode() != reapGateExit || serr == nil || !strings.Contains(stderr.String(), reapGateMarker)) {
			t.Fatalf("refused at the gate: exit %d, ran %v, stderr %q: want %d, never run", cmd.ProcessState.ExitCode(), serr == nil, stderr.String(), reapGateExit)
		}
	}
	// an orphan's reaper (no worker ever opens its gate) ends at its
	// --gate-wait, its command never run
	dir := t.TempDir()
	gate, ran := filepath.Join(dir, "slot1.orphan.gate"), filepath.Join(dir, "ran")
	if err := g.Make(gate); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	orphan := exec.CommandContext(ctx, bin, ReapArg, "--bound", "1m", "--gate", gate, "--gate-wait", "1s", "--", "touch", ran)
	out, err := orphan.CombinedOutput()
	if _, serr := os.Stat(ran); orphan.ProcessState == nil || orphan.ProcessState.ExitCode() != reapGateExit || serr == nil || !strings.Contains(string(out), "no word at the gate") {
		t.Fatalf("an orphan at its gate: %v, ran %v, output %q: want exit %d at its --gate-wait, never run", err, serr == nil, out, reapGateExit)
	}
	// the wall over before the gate: Await returns, unheld
	gate = filepath.Join(t.TempDir(), "slot1.gate")
	if err := g.Make(gate); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	if _, held := g.Await(gate, done); held {
		t.Fatal("a gate no reaper reached was held")
	}
}
