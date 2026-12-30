// toolpath: manages the node's PATH composition: prepending default tool directories without duplication,
// appending version-manager shims, and normalizing hub-configured extra_path entries.
package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// VersionManagerShims returns the existing shims directories of mise and asdf, where their data-directory
// environment variables or defaults place them.
func VersionManagerShims(home string, getenv func(string) string) []string {
	mise := getenv("MISE_DATA_DIR")
	if mise == "" {
		if xdg := getenv("XDG_DATA_HOME"); xdg != "" {
			mise = filepath.Join(xdg, "mise")
		} else {
			mise = filepath.Join(home, ".local", "share", "mise")
		}
	}
	asdf := getenv("ASDF_DATA_DIR")
	if asdf == "" {
		asdf = filepath.Join(home, ".asdf")
	}
	var out []string
	for _, d := range []string{filepath.Join(mise, "shims"), filepath.Join(asdf, "shims")} {
		if st, err := os.Stat(d); err == nil && st.IsDir() && filepath.IsAbs(d) && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// WithDirsBefore returns PATH with dirs placed in front of path and duplicate entries removed while keeping each
// directory's earliest position. Empty segments are dropped so an empty PATH does not pick up the working directory.
func WithDirsBefore(path string, dirs []string) string {
	seen := make(map[string]struct{}, len(dirs)+8)
	var out []string
	add := func(raw string) {
		if raw == "" {
			return
		}
		clean := filepath.Clean(raw)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, raw)
	}
	for _, d := range dirs {
		add(d)
	}
	for _, p := range filepath.SplitList(path) {
		add(p)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// WithDirsAfter returns PATH with those of dirs it lacks added at its end, dropping empty segments
// and deduplicating entries by cleaned path while keeping each directory's earliest position.
func WithDirsAfter(path string, dirs []string) string {
	seen := make(map[string]struct{}, len(dirs)+8)
	var out []string
	add := func(raw string) {
		if raw == "" {
			return
		}
		clean := filepath.Clean(raw)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, raw)
	}
	for _, p := range filepath.SplitList(path) {
		add(p)
	}
	for _, d := range dirs {
		add(d)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// NormalizeExtraDirs expands "~/" against home, drops relative or variable-bearing entries, cleans and deduplicates.
func NormalizeExtraDirs(home string, dirs []string) []string {
	var keep []string
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if rest, ok := strings.CutPrefix(d, "~/"); ok && home != "" {
			d = filepath.Join(home, rest)
		} else if d == "~" && home != "" {
			d = home
		}
		if !filepath.IsAbs(d) || strings.ContainsAny(d, "$`"+string(os.PathListSeparator)) {
			continue
		}
		if d = filepath.Clean(d); !slices.Contains(keep, d) {
			keep = append(keep, d)
		}
	}
	return keep
}

// ToolPath is the PATH of the node process: the one New made, and the hub's machines[].extra_path directories in front.
type ToolPath struct {
	mu   sync.Mutex
	base *string
	dirs []string
}

// NodePath is the one of this process, as PATH is. It outlives a hub connection.
var NodePath = &ToolPath{}

// Reset makes path the node's PATH without configured directories.
func (p *ToolPath) Reset(path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.base, p.dirs = &path, nil
}

// WithoutExtra strips the configured directories while path still is what Reset or SetExtra produced.
func (p *ToolPath) WithoutExtra(path string) (base string, resident bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.base == nil || path != p.joined() {
		return path, false
	}
	return *p.base, true
}

// SetExtra puts dirs at the front of PATH in place of the ones configured before; false when they are the same.
func (p *ToolPath) SetExtra(home string, dirs []string) bool {
	keep := NormalizeExtraDirs(home, dirs)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.base == nil {
		base := os.Getenv("PATH")
		p.base = &base
	}
	if slices.Equal(keep, p.dirs) {
		return false
	}
	p.dirs = keep
	os.Setenv("PATH", p.joined())
	return true
}

func (p *ToolPath) joined() string {
	list := slices.Clone(p.dirs)
	if *p.base != "" { // an empty one would add "", the working directory
		list = append(list, *p.base)
	}
	return strings.Join(list, string(os.PathListSeparator))
}

// ToolDirs are the configured directories followed by the version managers' shims (the herdr server's environment).
func (p *ToolPath) ToolDirs(home string) []string {
	p.mu.Lock()
	dirs := slices.Clone(p.dirs)
	p.mu.Unlock()
	for _, d := range VersionManagerShims(home, os.Getenv) {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}
