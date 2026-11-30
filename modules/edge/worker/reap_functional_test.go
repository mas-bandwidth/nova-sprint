package worker

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
