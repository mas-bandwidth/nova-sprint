//go:build linux

package worker

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A trial's outputs are read beneath its out directory and on their own
// descriptors: a regular file of the trial user's is copied; a link (to a
// file or a directory, the login's secret), a FIFO (which would block the
// read) and another owner's file are not; an oversized file is refused.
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
	if err := copyTrialOutTree_internal(out, dst, uid, []string{"repo", "data", "../escape"}); err != nil {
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
	if err := copyTrialOutTree_internal(out, dst2, uid+1, []string{"repo"}); err != nil {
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
	if err := copyTrialOutTree_internal(out, filepath.Join(t.TempDir(), "got"), uid, []string{"repo"}); err == nil {
		t.Fatal("an oversized output was taken")
	}
}
