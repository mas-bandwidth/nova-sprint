package main

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mas-bandwidth/nova-sprint/modules/cardkit"
	"github.com/mas-bandwidth/nova-sprint/modules/edge"
)

// cardBase is the card verbs' BASE: dir as it is, or, when dir is a git
// clone and sha is named, commit sha's tree exported once (git archive)
// into a cache directory under the system temp directory.
func cardBase(ex edge.Exec, cache string) func(context.Context, string, string) (*cardkit.Tree, error) {
	return func(ctx context.Context, dir, sha string) (*cardkit.Tree, error) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil || sha == "" {
			return cardkit.DirTree(dir)
		}
		out := filepath.Join(cache, sha)
		if _, err := os.Stat(filepath.Join(out, ".complete")); err == nil {
			return cardkit.DirTree(out)
		}
		res, err := ex.Run(ctx, edge.Cmd{Argv: []string{"git", "-C", dir, "archive", "--format=tar", sha}, Timeout: 5 * time.Minute, MaxBytes: 1 << 30})
		if err != nil {
			return nil, err
		}
		if !res.OK() || res.Truncated {
			return nil, fmt.Errorf("git archive %s in %s: exit %d: %s", sha, dir, res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		if err := untar(strings.NewReader(res.Stdout), out); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(out, ".complete"), nil, 0o644); err != nil {
			return nil, err
		}
		return cardkit.DirTree(out)
	}
}

// untar writes a git archive's regular files under dir.
func untar(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if h.Typeflag != tar.TypeReg || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			continue
		}
		dst := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}
