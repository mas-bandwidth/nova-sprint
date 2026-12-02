// Package cardkit writes and checks a card's brief against the BASE tree the
// card names (docs/CARD-KIT.md): render pulls the facts a brief states from
// that tree (its PATHS by glob, declarations and spec sections quoted
// verbatim with file:line, cited files pinned by sha256), lint checks every
// path, section, identifier and verdict a brief names against the tree, and
// Judge reads a gate's red at the base. It is pure: it reads a Tree and the
// text it is given, and runs nothing.
package cardkit

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Tree is a BASE tree: its files by repository path, their text, and which
// files hold a word.
type Tree struct {
	files []string        // sorted file paths
	kind  map[string]bool // path -> true for a file, false for a directory
	read  func(string) ([]byte, error)
	once  sync.Once
	index map[string][]string // word -> files holding it, sorted
}

// maxIndexed is the largest file the word index reads; larger files (and
// files holding a NUL byte) are data, not text.
const maxIndexed = 1 << 20

// MemTree is a tree of the given files (path -> content).
func MemTree(files map[string]string) *Tree {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	return newTree(names, func(p string) ([]byte, error) {
		text, ok := files[p]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(text), nil
	})
}

// DirTree is the tree under root, an exported BASE (a .git directory and
// AppleDouble ._ files are skipped).
func DirTree(root string) (*Tree, error) {
	var names []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() && !strings.HasPrefix(d.Name(), "._") {
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			names = append(names, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return newTree(names, func(p string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	}), nil
}

func newTree(names []string, read func(string) ([]byte, error)) *Tree {
	sort.Strings(names)
	t := &Tree{files: names, kind: map[string]bool{}, read: read}
	for _, n := range names {
		t.kind[n] = true
		for d := path.Dir(n); d != "." && d != "/"; d = path.Dir(d) {
			if _, ok := t.kind[d]; ok {
				break
			}
			t.kind[d] = false
		}
	}
	return t
}

// Has is whether p is a file or a directory of the tree.
func (t *Tree) Has(p string) bool { _, ok := t.kind[strings.TrimSuffix(p, "/")]; return ok }

// IsFile is whether p is a file of the tree.
func (t *Tree) IsFile(p string) bool { return t.kind[p] }

// IsDir is whether p is a directory of the tree.
func (t *Tree) IsDir(p string) bool {
	f, ok := t.kind[strings.TrimSuffix(p, "/")]
	return ok && !f
}

// Files is every file path, sorted.
func (t *Tree) Files() []string { return t.files }

// Read is p's content.
func (t *Tree) Read(p string) (string, error) {
	b, err := t.read(p)
	return string(b), err
}

// Lines is p's lines (without their newlines); nil when p cannot be read.
func (t *Tree) Lines(p string) []string {
	text, err := t.Read(p)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// WithWord is every text file holding word as a whole identifier, or as a
// segment of a file's own path.
func (t *Tree) WithWord(word string) []string {
	t.once.Do(t.buildIndex)
	return t.index[word]
}

func (t *Tree) buildIndex() {
	sets := map[string]map[string]bool{}
	add := func(w, f string) {
		if sets[w] == nil {
			sets[w] = map[string]bool{}
		}
		sets[w][f] = true
	}
	for _, f := range t.files {
		for _, w := range Words(strings.NewReplacer("/", " ", ".", " ", "-", " ").Replace(f)) {
			add(w, f)
		}
		b, err := t.read(f)
		if err != nil || len(b) > maxIndexed || strings.IndexByte(string(b), 0) >= 0 {
			continue
		}
		for _, w := range Words(string(b)) {
			add(w, f)
		}
	}
	t.index = make(map[string][]string, len(sets))
	for w, set := range sets {
		list := make([]string, 0, len(set))
		for f := range set {
			list = append(list, f)
		}
		sort.Strings(list)
		t.index[w] = list
	}
}

// Words is every identifier in s: a run of letters, digits and underscores
// that does not start with a digit.
func Words(s string) []string {
	var out []string
	start := -1
	for i := 0; i <= len(s); i++ {
		in := i < len(s) && isWordByte(s[i])
		switch {
		case in && start < 0:
			start = i
		case !in && start >= 0:
			if w := s[start:i]; w[0] < '0' || w[0] > '9' {
				out = append(out, w)
			}
			start = -1
		}
	}
	return out
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
