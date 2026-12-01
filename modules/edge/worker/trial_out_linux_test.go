//go:build linux

package worker

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A trial's outputs are read beneath its out directory and on their own
// descriptors: a regular file of the trial user's is copied; a link to a
// file or a directory (the login's secret) outside PATHS, a FIFO (which
// would block the read) and another owner's file are not; an oversized
// file is refused as over its cap.
func TestCopyTrialOutTree(t *testing.T) {
	t.Parallel()
	out, dst, secret := t.TempDir(), filepath.Join(t.TempDir(), "got"), t.TempDir()
	uid := os.Getuid()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(secret, "key"), "the login's secret")
	write(filepath.Join(out, "repo", "go", "slot3.go"), "package slot\n")
	for link, to := range map[string]string{"repo/key": filepath.Join(secret, "key"), "repo/home": secret, "repo/up": "../../.."} {
		if err := os.Symlink(to, filepath.Join(out, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(out, "repo", "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(out, "data")); err != nil { // a named output that is itself a link
		t.Fatal(err)
	}
	if err := copyTrialOutTree_internal(out, dst, uid, []string{"repo", "data", "../escape"}, nil); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "repo", "go", "slot3.go")); err != nil || string(b) != "package slot\n" {
		t.Fatalf("the regular file: %q %v", b, err)
	}
	err := filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&(os.ModeSymlink|os.ModeNamedPipe) != 0 {
			t.Errorf("%s copied as %v", p, d.Type())
		}
		if !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "secret") {
				t.Errorf("%s holds the login's secret", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"repo/key", "repo/home", "repo/up", "repo/fifo", "data"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	// reversed: another owner's tree is not taken, and an oversized file is refused
	dst2 := filepath.Join(t.TempDir(), "got")
	if err := copyTrialOutTree_internal(out, dst2, uid+1, []string{"repo"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst2, "repo", "go", "slot3.go")); err == nil {
		t.Fatal("another owner's file was taken")
	}
	big := filepath.Join(out, "repo", "big")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(trialOutMaxFile + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close() // a sparse test file
	if err := copyTrialOutTree_internal(out, filepath.Join(t.TempDir(), "got"), uid, []string{"repo"}, nil); !errors.Is(err, errTrialOutCap) {
		t.Fatalf("an oversized output: %v, want over its cap", err)
	}
}

// Fourth review, finding 2: only PATHS are read from the attempt's repo (a
// node_modules or target/ beside them is never opened, so it cannot reach
// a cap); a link inside PATHS is recorded as a link, its target as text,
// never followed; the entry cap is counted as a directory is read.
// Reversed: without PATHS the same tree is over the cap.
func TestCopyTrialOutPathsAndLinks(t *testing.T) {
	t.Parallel()
	out, secret := t.TempDir(), t.TempDir()
	uid := os.Getuid()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(secret, "key"), "the login's secret")
	write(filepath.Join(out, "repo", "go", "slot3.go"), "package slot\n")
	write(filepath.Join(out, "repo", "go", "other.go"), "package other\n")
	for i := range 50 {
		write(filepath.Join(out, "repo", "node_modules", "m"+strconv.Itoa(i), "index.js"), "x")
	}
	if err := os.Symlink("../shared/slot.go", filepath.Join(out, "repo", "go", "link.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secret, "key"), filepath.Join(out, "repo", "go", "secret.go")); err != nil {
		t.Fatal(err)
	}
	keep := map[string][]string{"repo": {"go/slot3.go", "go/link.go", "go/secret.go"}}
	dst := filepath.Join(t.TempDir(), "got")
	if err := copyTrialOutCapped_internal(out, dst, uid, []string{"repo"}, keep, 10, 1<<20); err != nil {
		t.Fatalf("PATHS within the cap: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "repo", "go", "slot3.go")); err != nil || string(b) != "package slot\n" {
		t.Fatalf("the file in PATHS: %q %v", b, err)
	}
	for _, gone := range []string{"go/other.go", "node_modules"} {
		if _, err := os.Lstat(filepath.Join(dst, "repo", gone)); err == nil {
			t.Errorf("%s, outside PATHS, was read", gone)
		}
	}
	for link, want := range map[string]string{"go/link.go": "../shared/slot.go", "go/secret.go": filepath.Join(secret, "key")} {
		fi, err := os.Lstat(filepath.Join(dst, "repo", link))
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: %v %v, want a link", link, fi, err)
		}
		if got, _ := os.Readlink(filepath.Join(dst, "repo", link)); got != want {
			t.Errorf("%s -> %q, want %q", link, got, want)
		}
	}
	if err := copyTrialOutCapped_internal(out, filepath.Join(t.TempDir(), "got"), uid, []string{"repo"}, nil, 10, 1<<20); !errors.Is(err, errTrialOutCap) {
		t.Fatalf("reversed, no PATHS: %v, want over the cap", err)
	}
}

// Fifth review, 9b: the outputs' bytes in all are capped too, the copy
// over it the tree's (errTrialOutCap). Reversed: within it, copied.
func TestCopyTrialOutTotalCap(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	for _, n := range []string{"a.go", "b.go", "c.go"} {
		if err := os.MkdirAll(filepath.Join(out, "repo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "repo", n), make([]byte, 1000), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyTrialOutCapped_internal(out, filepath.Join(t.TempDir(), "got"), os.Getuid(), []string{"repo"}, nil, 100, 2500); !errors.Is(err, errTrialOutCap) {
		t.Fatalf("3000 bytes under a 2500 cap: %v, want over its cap", err)
	}
	if err := copyTrialOutCapped_internal(out, filepath.Join(t.TempDir(), "got"), os.Getuid(), []string{"repo"}, nil, 100, 3000); err != nil {
		t.Fatalf("3000 bytes within a 3000 cap: %v", err)
	}
}

// Seventh review, finding 4: an output entry that cannot be read is never
// skipped (the collect would then take it as deleted): the copy is
// incomplete, over a cap for one the attempt made unreadable (EACCES, a
// file or a directory). Reversed: readable, both are copied, and a
// vanished name (ENOENT) is simply not taken.
func TestCopyTrialOutUnreadableIsIncomplete(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	for _, unreadable := range []string{"repo/go/slot3.go", "repo/go"} {
		out := t.TempDir()
		if err := os.MkdirAll(filepath.Join(out, "repo", "go"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "repo", "go", "slot3.go"), []byte("package slot\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := copyTrialOutTree_internal(out, filepath.Join(t.TempDir(), "got"), os.Getuid(), []string{"repo", "absent"}, nil); err != nil {
			t.Fatalf("reversed, readable: %v", err)
		}
		if err := os.Chmod(filepath.Join(out, unreadable), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(out, unreadable), 0o755) })
		if err := copyTrialOutTree_internal(out, filepath.Join(t.TempDir(), "got"), os.Getuid(), []string{"repo"}, nil); !errors.Is(err, errTrialOutCap) || !strings.Contains(err.Error(), "could not be read") {
			t.Fatalf("%s made unreadable: %v, want the copy incomplete, over a cap", unreadable, err)
		}
	}
}
