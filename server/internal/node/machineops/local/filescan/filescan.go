// Package filescan lists files beneath a directory for the local command palette and other
// callers. In a git repository it lists what git tracks plus untracked, non-ignored files; elsewhere
// it performs a bounded breadth-first walk. It never follows directory symlinks and applies a caller
// supplied off-limits predicate, so the node keeps its path guard and home directory while the
// listing engine is standalone and testable.
//
//persona:layer application
package filescan

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

const (
	// MaxFiles caps one listing; a bigger tree comes back truncated (the walk keeps shallow files).
	MaxFiles = 50000
	// WalkBudget bounds the walk of a directory that is not a repository.
	WalkBudget = 5 * time.Second
	// GitBudget bounds git ls-files.
	GitBudget = 10 * time.Second
)

// skipDirs are the directories a walk does not enter: version control and build caches.
var skipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true, "__pycache__": true, ".cache": true,
	".gradle": true, ".tox": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true,
	".next": true, ".nuxt": true, ".turbo": true, ".parcel-cache": true, ".venv": true, "DerivedData": true,
	".Trash": true,
}

// Result is one file listing. Fields are unexported so the application package adds no exported
// record; the node projects them onto its JSON wire shape.
type Result struct {
	files     []string
	truncated bool
	source    string // "git" or "walk"
}

// Files are the relative paths.
func (r *Result) Files() []string { return r.files }

// Truncated reports whether the cap or budget cut the listing short.
func (r *Result) Truncated() bool { return r.truncated }

// Source is "git" or "walk".
func (r *Result) Source() string { return r.source }

// OffLimits reports whether a canonical path must not be listed. A nil predicate allows everything.
type OffLimits func(canonical string) error

// Scanner lists files under one canonical directory.
type Scanner struct {
	home  string
	guard OffLimits
}

// NewScanner builds a scanner for the user's home and the node's off-limits predicate.
func NewScanner(home string, guard OffLimits) *Scanner {
	return &Scanner{home: home, guard: guard}
}

func (s *Scanner) guarded(p string) bool {
	return s != nil && s.guard != nil && s.guard(p) != nil
}

// List returns the git listing when the directory is inside a work tree and git succeeds, otherwise
// the bounded breadth-first walk.
func (s *Scanner) List(ctx context.Context, real string, limit int) *Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if res := s.gitFiles(ctx, real, limit); res != nil {
		return res
	}
	return s.walkFiles(ctx, real, limit)
}

// gitFiles is git ls-files for a directory inside a work tree, or nil when it is not one (or git is
// unavailable).
func (s *Scanner) gitFiles(ctx context.Context, real string, limit int) *Result {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, GitBudget)
	defer cancel()
	cmd := local.GitCmd(ctx, real, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	if err := cmd.Start(); err != nil {
		return nil
	}
	res := &Result{source: "git", files: []string{}}
	seen := map[string]bool{}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	for sc.Scan() {
		rel := sc.Text()
		if rel == "" || seen[rel] { // a file in a merge conflict is listed once per stage
			continue
		}
		seen[rel] = true
		full := filepath.Join(real, filepath.FromSlash(rel))
		if s.guarded(full) {
			continue
		}
		// Not what git lists but is gone, nor a submodule's folder.
		if st, err := os.Lstat(full); err != nil || st.IsDir() {
			continue
		}
		if len(res.files) >= limit {
			res.truncated = true
			break
		}
		res.files = append(res.files, rel)
	}
	if sc.Err() != nil {
		res.truncated = true
		cancel() // stop git; the rest is not wanted
	} else if res.truncated {
		cancel() // stop git; the rest is not wanted
	}
	if err := cmd.Wait(); err != nil && !res.truncated {
		return nil // not a repository (exit 128), or git failed
	}
	return res
}

// walkFiles lists real breadth first, so a tree too big for the caps keeps its shallow files.
func (s *Scanner) walkFiles(ctx context.Context, real string, limit int) *Result {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, WalkBudget)
	defer cancel()
	skipHomeLibrary := s != nil && s.home != "" && filepath.Clean(real) == filepath.Clean(s.home)
	res := &Result{source: "walk", files: []string{}}
	queue := []string{""}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		if ctx.Err() != nil {
			res.truncated = true
			break
		}
		ents, err := os.ReadDir(filepath.Join(real, filepath.FromSlash(rel))) // sorted by name
		if err != nil {
			continue
		}
		var dirs []string
		for _, e := range ents {
			name := e.Name()
			child := name
			if rel != "" {
				child = rel + "/" + name
			}
			full := filepath.Join(real, filepath.FromSlash(child))
			if s.guarded(full) {
				continue
			}
			if e.IsDir() { // a link to a directory is not IsDir: listed as a file and not entered
				if !skipDirs[name] && !(rel == "" && skipHomeLibrary && name == "Library") {
					dirs = append(dirs, child)
				}
				continue
			}
			if len(res.files) >= limit {
				res.truncated = true
				return res
			}
			res.files = append(res.files, child)
		}
		queue = append(queue, dirs...)
	}
	return res
}
