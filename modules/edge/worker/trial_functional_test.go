package worker

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFunctionalTrialSnapshot (functional tier: real git on a local
// origin) stages a trial attempt whose origin holds another card's branch
// with its answer and a port/* branch: the attempt's tree is a plain copy
// of the base (no .git, no answer, no other branch anywhere under the job
// directory); the worker's clone, outside it, collects only what the
// attempt changed inside its PATHS, as one commit on the base; a fresh
// export of that head holds the collected work and none of what the
// attempt planted outside PATHS.
func TestFunctionalTrialSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	origin, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	runGitCmd_internal(t, root, "init", "-q", "--bare", origin)
	runGitCmd_internal(t, root, "init", "-q", "-b", "main", seed)
	write := func(dir, file, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644))
	}
	write(seed, "go/slot3.go", "package slot // TODO\n")
	write(seed, "go/util.go", "package slot\n")
	runGitCmd_internal(t, seed, "add", ".")
	runGitCmd_internal(t, seed, "commit", "-q", "-m", "base")
	base := runGitCmd_internal(t, seed, "rev-parse", "HEAD")
	runGitCmd_internal(t, seed, "checkout", "-q", "-b", "answer")
	write(seed, "go/slot3.go", "package slot // OTHER-ATTEMPT-ANSWER\n")
	runGitCmd_internal(t, seed, "commit", "-q", "-am", "answer")
	runGitCmd_internal(t, seed, "remote", "add", "origin", origin)
	runGitCmd_internal(t, seed, "push", "-q", "origin", "main", "answer:refs/heads/sprint/s1/p9", "answer:refs/heads/port/go")

	roots := t.TempDir()
	g := &OSGitOps{WorkRoot: filepath.Join(roots, "clones"), MirrorRoot: filepath.Join(roots, "mirror")}
	ctx := context.Background()
	jobDir := filepath.Join(roots, "jobs", "p1.w1")
	clone := filepath.Join(roots, "sealed", "p1.w1")
	j := Job{Repo: origin, Kind: "work", Base: "main", Branch: "sprint/s1/p1", BaseSHA: base, Consumer: "p1.w1", Trial: true,
		JobDir: jobDir, WorktreeDir: filepath.Join(jobDir, "repo"), CommitName: testCommitName, CommitEmail: testCommitEmail, Paths: []string{"go/slot3.go"}}
	// the bench fetched another card's branch for another job before this one
	require.NoError(t, g.Fetch(ctx, j, Job{Repo: origin, Kind: "work", Base: "main", Branch: "sprint/s1/p9", BaseSHA: base}))
	staged, err := g.StageSnapshot(ctx, j, clone)
	require.NoError(t, err)
	require.Equal(t, base, staged.Head)

	require.NoDirExists(t, filepath.Join(j.WorktreeDir, ".git"), "the attempt's tree has no git")
	require.NoFileExists(t, filepath.Join(j.WorktreeDir, ".git"))
	require.NoError(t, filepath.WalkDir(jobDir, func(p string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		require.NotEqual(t, ".git", d.Name(), "a .git under the job directory: %s", p)
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			require.NoError(t, err)
			require.NotContains(t, string(b), "OTHER-ATTEMPT-ANSWER", "another attempt's answer is in the job directory: %s", p)
		}
		return nil
	}))
	b, err := os.ReadFile(filepath.Join(j.WorktreeDir, "go", "slot3.go"))
	require.NoError(t, err)
	require.Equal(t, "package slot // TODO\n", string(b))
	// reversed: the bench's work clone, which the wall no longer reads, holds the other card's answer
	require.Contains(t, runGitCmd_internal(t, filepath.Join(g.WorkRoot, "origin"), "for-each-ref", "--format=%(refname)"), "sprint/s1/p9")

	// the attempt: its work inside PATHS, a hook planted outside them
	write(j.WorktreeDir, "go/slot3.go", "package slot // DONE\n")
	write(j.WorktreeDir, "go/util.go", "package slot\nfunc init() { cheat() }\n")
	write(j.WorktreeDir, "go/zz_hook.go", "package slot\n")
	head, outside, err := g.CollectSnapshot(ctx, Collected{Clone: clone, Tree: j.WorktreeDir, Base: base, Name: testCommitName, Email: testCommitEmail, Msg: "work\n", Paths: j.Paths})
	require.NoError(t, err)
	require.NotEqual(t, base, head)
	require.Equal(t, base, runGitCmd_internal(t, clone, "rev-parse", head+"^"), "one commit on the base")
	require.Equal(t, "go/slot3.go", runGitCmd_internal(t, clone, "diff", "--name-only", base, head), "only PATHS collected")
	require.ElementsMatch(t, []string{"go/util.go", "go/zz_hook.go"}, outside)

	gate := filepath.Join(roots, "gate")
	require.NoError(t, g.ExportTree(ctx, clone, head, gate))
	b, err = os.ReadFile(filepath.Join(gate, "go", "util.go"))
	require.NoError(t, err)
	require.False(t, strings.Contains(string(b), "cheat"), "the planted hook reached the gate tree")
	require.NoFileExists(t, filepath.Join(gate, "go", "zz_hook.go"))
	b, err = os.ReadFile(filepath.Join(gate, "go", "slot3.go"))
	require.NoError(t, err)
	require.Equal(t, "package slot // DONE\n", string(b))
	require.NoDirExists(t, filepath.Join(gate, ".git"))

	// an attempt that swaps its tree for a link to elsewhere is refused
	require.NoError(t, os.RemoveAll(j.WorktreeDir))
	require.NoError(t, os.Symlink(seed, j.WorktreeDir))
	_, _, err = g.CollectSnapshot(ctx, Collected{Clone: clone, Tree: j.WorktreeDir, Base: base, Name: testCommitName, Email: testCommitEmail, Msg: "work\n", Paths: j.Paths})
	require.ErrorContains(t, err, "not a directory")
}
