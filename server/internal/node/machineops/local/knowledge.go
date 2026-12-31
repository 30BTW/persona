package local

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/devicewire"
	"golang.org/x/text/unicode/norm"
)

const (
	knowledgeFileBytes    = 64 * 1024
	knowledgeMaxEntries   = 10000
	knowledgeMaxReadBytes = 16 * 1024 * 1024
)

// PathGuard is the root path/permission boundary for file operations.
type PathGuard interface {
	Home() string
	RealPath(string) (string, error)
	OffLimitsResolved(string) error
	StatSafe(string) (string, os.FileInfo, error)
	ExplainDenied(string, error) error
	IsOffLimits(error) bool
	FileChangedError() error
	ReadMissing(error) error
	InsideVisible(string, []string) bool
	ResolveDir(path, cwd string) (shown, real string, err error)
}

// FileMetaHost supplies file type and revision metadata.
type FileMetaHost interface {
	FileRevision(os.FileInfo) string
	FileMime(string, []byte) string
	MimeAt(string, string) string
	ReadHead(*os.File) []byte
	PathKind(os.FileInfo) string
}

// ListingHost supplies directory-listing helpers.
type ListingHost interface {
	MarkIgnored(string, []DirEntry)
	IsLinkLoop(error) bool
	OpenNoBlockInRoot(*os.Root, string) (*os.File, error)
}

// Files owns the machine file operations for one connection.
type Files struct {
	paths   PathGuard
	meta    FileMetaHost
	listing ListingHost
	watch   *Watcher
}

// NewFiles builds the owner over the root guard, metadata, listing and watch hosts.
func NewFiles(paths PathGuard, meta FileMetaHost, listing ListingHost, watch WatchHost) *Files {
	f := &Files{paths: paths, meta: meta, listing: listing}
	f.watch = NewWatcher(watch, f)
	return f
}

// WatchSet replaces the watched folder/Git set.
func (f *Files) WatchSet(raw []byte) error {
	var p fsWatchParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	f.watch.Set(p)
	return nil
}

// WatchStart binds the connection context and event sink.
func (f *Files) WatchStart(ctx context.Context, emit func(any)) {
	f.watch.Start(ctx, func(ev changedEvent) { emit(ev) })
}

// WatchClose ends the watcher run.
func (f *Files) WatchClose() { f.watch.Close() }

func (f *Files) knowledgeRoot(folder devicewire.KnowledgeFolder) (*os.Root, error) {
	for _, excluded := range folder.ExcludeDirs {
		name := strings.TrimSuffix(excluded, "/")
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, `\`) {
			return nil, errors.New("knowledge folder exclusions must be relative directories")
		}
	}
	for _, excluded := range folder.ExcludeExtensions {
		ext := strings.TrimPrefix(excluded, ".")
		if ext == "" || strings.ContainsAny(ext, `/\`) {
			return nil, errors.New("knowledge extension exclusions must be filename suffixes")
		}
	}
	dir := folder.Path
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(f.paths.Home(), strings.TrimPrefix(dir, "~"))
	}
	real, err := f.paths.RealPath(dir)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		// Expand Windows short names before checking the root against secret paths.
		real, err = filepath.EvalSymlinks(real)
		if err != nil {
			return nil, err
		}
		if err := f.paths.OffLimitsResolved(real); err != nil {
			return nil, err
		}
	}
	st, err := os.Lstat(real)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, err
	}
	if opened, err := root.Stat("."); err != nil || !st.IsDir() || !os.SameFile(st, opened) {
		root.Close()
		return nil, fs.ErrPermission
	}
	if resolved, err := f.paths.RealPath(real); err != nil || resolved != real {
		root.Close()
		return nil, fs.ErrPermission
	}
	return root, nil
}

func knowledgeExcluded(folder devicewire.KnowledgeFolder, name string, directory bool) bool {
	name = norm.NFC.String(strings.ToLower(name))
	for _, dir := range folder.ExcludeDirs {
		dir = norm.NFC.String(strings.ToLower(strings.TrimSuffix(dir, "/")))
		if name == dir || strings.HasPrefix(name, dir+"/") {
			return true
		}
	}
	return !directory && slices.ContainsFunc(folder.ExcludeExtensions, func(ext string) bool {
		ext = norm.NFC.String(strings.TrimPrefix(strings.ToLower(ext), "."))
		return ext != "" && strings.HasSuffix(name, "."+ext)
	})
}

// A candidate must be a regular file below the configured root. Check every
// component for exclusions and the node's ordinary remote-file restrictions.
func (f *Files) knowledgeFile(root *os.Root, folder devicewire.KnowledgeFolder, name string) (devicewire.KnowledgeReadResult, int, error) {
	out := devicewire.KnowledgeReadResult{}
	if name == "." || !fs.ValidPath(name) || strings.Contains(name, `\`) || knowledgeExcluded(folder, name, false) {
		return out, 0, fs.ErrPermission
	}
	local, err := filepath.Localize(name)
	if err != nil {
		return out, 0, fs.ErrPermission
	}
	parts := strings.Split(filepath.ToSlash(local), "/")
	dir := root
	defer func() {
		if dir != root {
			dir.Close()
		}
	}()
	for _, part := range parts[:len(parts)-1] {
		next, err := f.openKnowledgeDir(dir, part)
		if err != nil {
			return out, 0, err
		}
		if dir != root {
			dir.Close()
		}
		dir = next
	}
	base := parts[len(parts)-1]
	if err := f.checkKnowledgePath(dir, base); err != nil {
		return out, 0, err
	}
	st, err := dir.Lstat(base)
	if err != nil {
		return out, 0, err
	}
	if !st.Mode().IsRegular() {
		return out, 0, fs.ErrPermission
	}
	file, err := f.listing.OpenNoBlockInRoot(dir, base)
	if err != nil {
		return out, 0, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, st) {
		return out, 0, fs.ErrPermission
	}
	b, err := io.ReadAll(io.LimitReader(file, knowledgeFileBytes+1))
	if err != nil {
		return out, len(b), err
	}
	out.Truncated = len(b) > knowledgeFileBytes
	text := string(b[:min(len(b), knowledgeFileBytes)])
	if out.Truncated {
		// A byte limit can split a character at the boundary.
		for range utf8.UTFMax - 1 {
			if utf8.ValidString(text) || len(text) == 0 {
				break
			}
			text = text[:len(text)-1]
		}
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return out, len(b), errKnowledgeBinary
	}
	out.Text = text
	return out, len(b), nil
}

func (f *Files) checkKnowledgePath(parent *os.Root, name string) error {
	full := filepath.Join(parent.Name(), name)
	if err := f.paths.OffLimitsResolved(full); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// An alternate DOS name can otherwise bypass a directory or suffix exclusion.
		canonical, err := filepath.EvalSymlinks(full)
		if err != nil {
			return err
		}
		if !strings.EqualFold(canonical, full) {
			return fs.ErrPermission
		}
	}
	return nil
}

func (f *Files) openKnowledgeDir(parent *os.Root, name string) (*os.Root, error) {
	if err := f.checkKnowledgePath(parent, name); err != nil {
		return nil, err
	}
	st, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fs.ErrPermission
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(st, opened) {
		dir.Close()
		return nil, fs.ErrPermission
	}
	return dir, nil
}

// ReadKnowledge serves knowledge.read.
func (f *Files) ReadKnowledge(p devicewire.KnowledgeReadRequest) (devicewire.KnowledgeReadResult, error) {
	root, err := f.knowledgeRoot(p.KnowledgeFolder)
	if err != nil {
		return devicewire.KnowledgeReadResult{}, err
	}
	defer root.Close()
	out, _, err := f.knowledgeFile(root, p.KnowledgeFolder, p.Path)
	return out, err
}

var errKnowledgeIncomplete = errors.New("knowledge folder search incomplete, please retry")
var errKnowledgeBinary = errors.New("knowledge file is not UTF-8 text")

// SearchKnowledge serves knowledge.search.
func (f *Files) SearchKnowledge(ctx context.Context, p devicewire.KnowledgeSearchRequest) (devicewire.KnowledgeSearchResult, error) {
	return f.searchKnowledge(ctx, p, knowledgeMaxEntries, knowledgeMaxReadBytes)
}

func (f *Files) searchKnowledge(ctx context.Context, p devicewire.KnowledgeSearchRequest, maxEntries, maxBytes int) (devicewire.KnowledgeSearchResult, error) {
	var empty devicewire.KnowledgeSearchResult
	out := devicewire.KnowledgeSearchResult{Paths: []string{}}
	if ctx.Err() != nil {
		return empty, errKnowledgeIncomplete
	}
	root, err := f.knowledgeRoot(p.KnowledgeFolder)
	if err != nil {
		return out, err
	}
	defer root.Close()
	query := strings.ToLower(strings.TrimSpace(p.Query))
	if query == "" {
		return out, errors.New("knowledge search needs a query")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entries, totalBytes := 0, 0
	limit := min(max(p.Limit, 1), 200)
	var walk func(*os.Root, string, int) error
	walk = func(dir *os.Root, prefix string, depth int) error {
		file, err := dir.Open(".")
		if err != nil {
			return err
		}
		defer file.Close()
		for {
			batch, err := file.ReadDir(64)
			for _, entry := range batch {
				entries++
				if entries > maxEntries || ctx.Err() != nil {
					return errKnowledgeIncomplete
				}
				relative := path.Join(prefix, entry.Name())
				if knowledgeExcluded(p.KnowledgeFolder, relative, entry.IsDir()) {
					continue
				}
				if entry.IsDir() {
					if depth == 64 {
						return errKnowledgeIncomplete
					}
					child, err := f.openKnowledgeDir(dir, entry.Name())
					if err != nil {
						if !f.paths.IsOffLimits(err) {
							return errKnowledgeIncomplete
						}
						continue
					}
					err = walk(child, relative, depth+1)
					child.Close()
					if err != nil {
						return err
					}
					continue
				}
				if !entry.Type().IsRegular() {
					continue
				}
				textFile, size, err := f.knowledgeFile(dir, devicewire.KnowledgeFolder{}, entry.Name())
				totalBytes += size
				if totalBytes > maxBytes || ctx.Err() != nil {
					return errKnowledgeIncomplete
				}
				if err != nil && (errors.Is(err, errKnowledgeBinary) || f.paths.IsOffLimits(err)) {
					continue
				}
				if err != nil || textFile.Truncated {
					return errKnowledgeIncomplete
				}
				if strings.Contains(strings.ToLower(relative), query) || strings.Contains(strings.ToLower(textFile.Text), query) {
					out.Paths = append(out.Paths, relative)
					if len(out.Paths) == limit {
						return fs.SkipAll
					}
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	err = walk(root, "", 0)
	// SkipAll is reserved for a full output page. Older peers use
	// truncated for ambiguous interruptions, so never set it on success.
	if ctx.Err() != nil || err != nil && !errors.Is(err, fs.SkipAll) {
		return empty, errKnowledgeIncomplete
	}
	slices.Sort(out.Paths)
	return out, nil
}
