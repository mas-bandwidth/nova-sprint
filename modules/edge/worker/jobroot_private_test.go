package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A job's directory holds what its harness wrote: logs, a home, `env`
// output, any of which can carry the job's proxy key and so the worker's
// key-proxy token (ProxyKey). Every directory of the worker's root that
// holds a job's files is 0700, so no other login on the host can read them
// (follow-up (b) of #879's cold read).

// privateModes_internal fails t for each of paths that another login could
// enter or list (any group or other bit). It first checks that this
// process's umask leaves a MkdirAll(0o755) open to others, so a check that
// passes is the code's 0700, not the umask's.
func privateModes_internal(t *testing.T, what string, paths ...string) {
	t.Helper()
	control := filepath.Join(t.TempDir(), "control")
	if err := os.MkdirAll(control, 0o755); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(control); err != nil || st.Mode().Perm()&0o055 == 0 {
		t.Fatalf("the umask makes every directory private (control %v, %v): this test cannot tell the code's 0700 from it; run it under umask 022", st, err)
	}
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			t.Errorf("%s: %s: %v", what, p, err)
			continue
		}
		if perm := st.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s: %s is %#o, want 0700 (no group or other access)", what, p, perm)
		}
	}
}

// A card just taken gets a job directory, its subdirectories and the
// worker's kept record, each private to the worker's login, and so is the
// job root <root>/jobs that holds them.
func TestTakenJobsDirectoriesArePrivate(t *testing.T) {
	t.Parallel()
	r, err := NewRunner(Runner{Host: "b1", RootDir: t.TempDir(), Now: testClock_internal(), Sleep: noSleep_internal})
	if err != nil {
		t.Fatal(err)
	}
	jobDir := filepath.Join(r.RootDir, "jobs", "p1.w1")
	if _, _, err := r.initJob_internal(NextResponse{Row: "b1", Epoch: 1}, TakeInfo{Consumer: "p1.w1", Producer: "p1", Kind: "work", Gen: 1}, jobDir); err != nil {
		t.Fatal(err)
	}
	privateModes_internal(t, "a taken job",
		filepath.Join(r.RootDir, "jobs"), jobDir,
		filepath.Join(jobDir, "home"), filepath.Join(jobDir, "tmp"), filepath.Join(jobDir, "data"),
		filepath.Join(r.RootDir, RecordsDir), filepath.Join(r.RootDir, RecordsDir, "p1.w1"))
}

// A probe runs a harness with a proxy key too, and keeps its logs in its
// directory: <root>/probes and everything the probe and the model listing
// make under it are private.
func TestProbeDirectoriesArePrivate(t *testing.T) {
	t.Parallel()
	sp := &probeSprint{cr2Sprint: cr2Sprint{next: NextResponse{TierModels: map[string][]string{"flash": {"deepseek/deepseek-flash"}}}}}
	r := probeRunner_internal(t, sp, &fakeWall{}, listingExec_internal("deepseek/deepseek-flash"), threeProviders_internal(t, allKeys_internal))
	if _, err := r.listModels_internal(context.Background(), "b1", &OpenCodeHarness{}, []string{"deepseek/deepseek-flash"}); err != nil {
		t.Fatal(err)
	}
	// The fake wall's run has no result, so the probe may refuse it: only
	// the directories it made matter here.
	if err := r.probeModel_internal(context.Background(), "b1", &OpenCodeHarness{}, "deepseek/deepseek-flash"); err != nil {
		t.Logf("the probe's verdict (not under test): %v", err)
	}
	probes, listing, probe := filepath.Join(r.RootDir, "probes"), filepath.Join(r.RootDir, "probes", "b1"), filepath.Join(r.RootDir, "probes", "b1", "deepseek_deepseek-flash")
	privateModes_internal(t, "a probe", probes, listing,
		filepath.Join(listing, "home"), filepath.Join(listing, "tmp"), filepath.Join(listing, "data"),
		probe, filepath.Join(probe, "repo"), filepath.Join(probe, "home"), filepath.Join(probe, "tmp"), filepath.Join(probe, "data"))
}

// A worker started over a root an older worker left (its job root and
// probes 0755, with live job directories in them) makes those directories
// private before it does anything else: a job directory left 0755 inside a
// 0700 job root cannot be reached by another login.
func TestServeRowMakesAnOlderWorkersJobRootPrivate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dirs := []string{"jobs", "probes", "quarantine", RecordsDir, RetiredDir, RemotesDir, KeptLogsDir, SealedDir}
	for _, d := range dirs {
		p := filepath.Join(root, d, "old")
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewRunner(Runner{Host: "b1", RootDir: root, Now: testClock_internal(), Sleep: noSleep_internal})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.ServeRow(context.Background(), "b1", ""); err == nil {
		t.Fatal("ServeRow with no bus hook should refuse")
	}
	var paths []string
	for _, d := range dirs {
		paths = append(paths, filepath.Join(root, d))
	}
	// a live job's directory and a row's probes, left 0755 inside them
	paths = append(paths, filepath.Join(root, "jobs", "old"), filepath.Join(root, "probes", "old"))
	privateModes_internal(t, "an older worker's root", paths...)
}

// A file or a link where a private directory should be is refused by name
// (a link is never followed, so nothing it points at is changed): the
// worker never runs a job it cannot keep private.
func TestServeRowRefusesAJobRootThatIsNotADirectory(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"file", "link"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			serveOverAJobsThatIsNotADirectory_internal(t, kind)
		})
	}
}

func serveOverAJobsThatIsNotADirectory_internal(t *testing.T, kind string) {
	t.Helper()
	root, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Chmod(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	if kind == "file" {
		err = os.WriteFile(filepath.Join(root, "jobs"), []byte("x"), 0o600)
	} else {
		err = os.Symlink(elsewhere, filepath.Join(root, "jobs"))
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(Runner{Host: "b1", RootDir: root, Now: testClock_internal(), Sleep: noSleep_internal,
		BusHook: func(context.Context, string) (WakeHook, error) {
			t.Error("the bus hook started over a root it cannot keep private")
			return nil, os.ErrInvalid
		}})
	if err != nil {
		t.Fatal(err)
	}
	err = r.ServeRow(context.Background(), "b1", "")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "jobs")+" is not a directory") {
		t.Fatalf("ServeRow over a jobs %s: %v, want a refusal naming %s as not a directory", kind, err, filepath.Join(root, "jobs"))
	}
	if st, err := os.Stat(elsewhere); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("the directory a jobs link points at was changed: %v, %v", st, err)
	}
}
