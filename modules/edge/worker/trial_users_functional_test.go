//go:build linux

package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// trialUsersBench_internal is this bench's trial users and a wall that
// runs as them, or a skip when the bench has none (nova-fleet trial-users
// has not run here) or the login may not use them.
func trialUsersBench_internal(t *testing.T) *OSReserveWall {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home")
	}
	tu := trialUsers_internal(home)
	if tu == nil {
		t.Skip("no trial users on this bench: nova-fleet trial-users")
	}
	if err := exec.Command("sudo", "-n", "-l", filepath.Join(tu.Bin, "nova-trial-reset"), "trial1").Run(); err != nil {
		t.Skipf("this login may not reset the trial users: %v", err)
	}
	reserve, err := exec.LookPath("nova-reserve")
	if err != nil {
		t.Skip("no nova-reserve on PATH")
	}
	// the login's own slot locks (tu.LockDir, shared with every worker of
	// this login on the bench): a slot a live trial holds is never touched
	return &OSReserveWall{Env: noPathEnv_internal, Reaper: []string{reaperBinary_internal(t), ReapArg, "--"}, TrialUsers: tu,
		Config: WallConfig{ReserveBin: reserve, SandboxBin: filepath.Join(tu.Bin, "nova-sandbox"), ReserveWait: time.Minute}}
}

// TestFunctionalTrialUserWall (functional tier, Linux, a bench with the
// trial users: the real sudo, nova-trial-reset, nova-sandbox --system-roots
// minimal and nova-reserve): an attempt runs as a slot's own user, in its
// slot, on its copied-in tree; it cannot read the login's home; what it
// leaves running is killed before its outputs are read; only its PATHS
// come back, owned by the login; two attempts at once run as two users.
func TestFunctionalTrialUserWall(t *testing.T) {
	t.Parallel()
	w := trialUsersBench_internal(t)
	home, _ := os.UserHomeDir()
	// the harness: a shell in a directory of its own (a harness's directory
	// is granted; /bin would grant the distro's go beside it, which the
	// trial refuses), readable by the trial users
	hdir, err := os.MkdirTemp("", "trial-harness-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(hdir) }) // the test's own scratch
	if err := os.Chmod(hdir, 0o755); err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hdir, "sh"), sh, 0o755); err != nil {
		t.Fatal(err)
	}
	for d := filepath.Dir(hdir); d != "/"; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && fi.Mode().Perm()&0o001 == 0 {
			t.Skipf("%s is not searchable by the trial users", d)
		}
	}
	w.TrialUsers.HarnessBin = hdir // the bench's pinned opencode is not this test's harness
	run := func(t *testing.T, name string) (WallRunResult, string, error) {
		jobDir := t.TempDir()
		repo := filepath.Join(jobDir, "repo")
		if err := os.MkdirAll(filepath.Join(repo, "go"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "go", "slot3.go"), []byte("package slot\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(t.TempDir(), "out")
		j := Job{Consumer: name, Row: "amd-1.ds", JobDir: jobDir, WorktreeDir: repo, Trial: true, TrialUser: true, TrialCwd: "repo", Needs: Needs{Proxy: true}, ProxyAddr: "127.0.0.1:1",
			TrialOutputs: []string{"repo"}, TrialOutDir: outDir, TrialKeep: map[string][]string{"repo": {"go"}}, TrialInputs: map[string]string{"repo": repo}}
		// absolute paths: the wall's PATH holds only the trial's toolchains
		script := `/usr/bin/id -un > go/who.go; (umask 077; echo private > go/private.go); /usr/bin/mkdir -p node_modules; echo y > node_modules/z.js; ` +
			`/usr/bin/ls ` + home + ` >/dev/null 2>&1 && echo LEAKHOME; /usr/bin/cat /etc/shadow >/dev/null 2>&1 && echo LEAKSHADOW; ` +
			`(/usr/bin/setsid /usr/bin/sleep 300 > /dev/null 2>&1 &); /usr/bin/sleep 2; echo done`
		res, err := w.RunHarness(context.Background(), j, []string{filepath.Join(hdir, "sh"), "-c", script}, []string{"PATH=/nonexistent"}, 2*time.Minute)
		return res, outDir, err
	}
	res, outDir, err := run(t, "p1.w1")
	if err != nil || res.ExitCode != 0 || !strings.Contains(string(res.Output), "done") {
		t.Fatalf("the wall: exit %d %v\n%s", res.ExitCode, err, res.Output)
	}
	if strings.Contains(string(res.Output), "LEAK") {
		t.Fatalf("the trial user read what it must not:\n%s", res.Output)
	}
	who, err := os.ReadFile(filepath.Join(outDir, "repo", "go", "who.go"))
	user := strings.TrimSpace(string(who))
	if err != nil || !strings.HasPrefix(user, "trial") {
		t.Fatalf("the attempt ran as %q (%v), want a trial user", user, err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "repo", "node_modules")); err == nil {
		t.Fatal("node_modules, outside PATHS, was copied out")
	}
	if fi, err := os.Stat(filepath.Join(outDir, "repo", "go", "slot3.go")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the PATHS file: %v", err)
	}
	// a file the attempt made 0600 (a temp file, an editor's rename) is
	// taken: the wrapper opens its outputs to the login's group
	if b, err := os.ReadFile(filepath.Join(outDir, "repo", "go", "private.go")); err != nil || strings.TrimSpace(string(b)) != "private" {
		t.Fatalf("a 0600 output: %q %v, want it taken", b, err)
	}
	if out, err := exec.Command("pgrep", "-u", user).Output(); err == nil {
		t.Fatalf("%s still runs %s after its wall", user, out)
	}
	// the disk cap, measured for real (du as the trial user in a wall of
	// its own) and enforced: a 1-byte cap kills the wall, the attempt's own
	// fail, its outputs untaken
	w.TrialUsers.DiskEvery, w.TrialUsers.DiskCap = 200*time.Millisecond, 1
	_, capped, err := run(t, "p4.w1")
	w.TrialUsers.DiskEvery, w.TrialUsers.DiskCap = 0, 0
	if n, ok := readTrialIncomplete_internal(capped); err != nil || !ok || !n.Cap || !strings.Contains(n.Why, "past its") {
		t.Fatalf("a 1-byte disk cap: %v, note %+v %v: want the wall killed and its outputs untaken", err, n, ok)
	}
	// two at once: two trial users
	var mu sync.Mutex
	users := map[string]bool{}
	var wg sync.WaitGroup
	for _, name := range []string{"p2.w1", "p3.w1"} {
		wg.Go(func() {
			_, outDir, err := run(t, name)
			b, rerr := os.ReadFile(filepath.Join(outDir, "repo", "go", "who.go"))
			mu.Lock()
			defer mu.Unlock()
			if err != nil || rerr != nil {
				t.Errorf("%s: %v %v", name, err, rerr)
				return
			}
			users[strings.TrimSpace(string(b))] = true
		})
	}
	wg.Wait()
	if len(users) != 2 {
		t.Fatalf("two attempts at once ran as %v, want two trial users", users)
	}
}
