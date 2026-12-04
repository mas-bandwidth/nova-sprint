//go:build unix

package pgbin

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A test binary killed with SIGKILL runs no cleanup; its server is stopped anyway, by the watchdog, and nothing is left
// holding the data directory (2026-12-03: 150 orphaned servers each on amd-2 and amd-3, filling /tmp and the swap).
// The killed test is this one, run again as a subprocess with PGBIN_WATCHDOG_HELPER=1: it starts a server, names its
// data directory on stdout and waits to be killed.
func TestFunctionalWatchdogStopsAnOrphan(t *testing.T) {
	if os.Getenv("PGBIN_WATCHDOG_HELPER") == "1" {
		fmt.Println(Start(t, Options{}).Data)
		select {}
	}
	t.Parallel()
	bin := Dir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFunctionalWatchdogStopsAnOrphan$", "-test.count=1")
	cmd.Env = append(os.Environ(), "PGBIN_WATCHDOG_HELPER=1")
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	line, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(t, err, "the helper names its data directory")
	data := line[:len(line)-1]
	pidFile := filepath.Join(data, "postmaster.pid")
	t.Cleanup(func() {
		_ = exec.Command(filepath.Join(bin, "pg_ctl"), "-D", data, "-m", "immediate", "stop").Run() // ignored: only if the watchdog failed
		_ = os.RemoveAll(filepath.Dir(data))                                                        // ignored: the helper's TempDir
	})
	_, err = os.Stat(pidFile)
	require.NoError(t, err, "the server runs")
	require.NoError(t, cmd.Process.Kill())
	_ = cmd.Wait() // ignored: killed
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(pidFile); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server of a killed test still runs 20 s later (%s)", pidFile)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
