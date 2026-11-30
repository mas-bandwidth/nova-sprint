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

// TestFunctionalReaperEndsWhatEscapes (functional tier, Linux: a real
// process tree): a command that leaves a grandchild behind in a session of
// its own, with its environment cleared and its working directory /, ends;
// ReapMain, the subreaper, kills the grandchild before it returns. This test
// process becomes a subreaper for its life.
func TestFunctionalReaperEndsWhatEscapes(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the subreaper is Linux's")
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	code := ReapMain(context.Background(), []string{"--", "sh", "-c", `cd / && env -i setsid sh -c 'echo $$ > "$0"; exec sleep 300' "$1" & sleep 0.2`, "sh", pidFile})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(b))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("/proc/" + pid); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the escaped grandchild %s outlived the reaper", pid)
}

// TestFunctionalReaperOnTimeout (functional tier, Linux: a real process
// tree and a built nova-sprint): the worker's exec times a reaped command
// out (SIGTERM to its group, SIGKILL after the grace); a grandchild that
// left in a session of its own, with a cleared environment, cwd / and
// SIGTERM ignored, is killed by the reaper before the group's SIGKILL could
// end it, and nothing survives.
func TestFunctionalReaperOnTimeout(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the subreaper is Linux's")
	}
	dir := t.TempDir()
	bin, pidFile := filepath.Join(dir, "nova-sprint"), filepath.Join(dir, "pid")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/mas-bandwidth/nova-sprint/cmd/nova-sprint").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	script := fmt.Sprintf(`cd / && env -i setsid sh -c 'trap "" TERM; echo $$ > %s; exec sleep 300' & sleep 300`, pidFile)
	_, err := edge.NewOSExec().Run(context.Background(), edge.Cmd{Argv: []string{bin, ReapArg, "--", "sh", "-c", script}, Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("the command was not timed out")
	}
	b, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatal(rerr)
	}
	pid := strings.TrimSpace(string(b))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("/proc/" + pid); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the escaped grandchild %s, ignoring SIGTERM, outlived the timeout", pid)
}
