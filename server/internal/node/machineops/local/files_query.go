package local

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
	"github.com/nwverse/persona/server/internal/node/machineops/local/filescan"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// PathStat is whether a mentioned path exists on this machine and what kind it is.
type PathStat struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Size int64  `json:"size,omitempty"`

	MissingConfirmed bool `json:"missing_confirmed,omitempty"`

	Mode       *int       `json:"mode,omitempty"`
	Owner      string     `json:"owner,omitempty"`
	Group      string     `json:"group,omitempty"`
	ModTime    *time.Time `json:"mtime,omitempty"`
	ChangeTime *time.Time `json:"ctime,omitempty"`
	BirthTime  *time.Time `json:"birthtime,omitempty"`

	Items      *int   `json:"items,omitempty"`
	ItemsMore  bool   `json:"items_more,omitempty"`
	Symlink    bool   `json:"symlink,omitempty"`
	LinkTarget string `json:"link_target,omitempty"`
	LinkReal   string `json:"link_real,omitempty"`
	LinkBroken bool   `json:"link_broken,omitempty"`
	Mime       string `json:"mime,omitempty"`
}

// AbsLocal makes a path absolute against the node's own working directory (a relative path asked with no cwd), with
// Windows short names spelled out (LongPath). The file tools resolve every client path through here, so the guard and
// the operations see the names the entries have.
func AbsLocal(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return localpath.LongPath(a)
	}
	return p
}

// ReadFile serves file.read through the shared page reader.
func (f *Files) ReadFile(path, cwd string, offset int64, stream bool, deps *FileReadDeps) (*FileContent, error) {
	return ReadFile(f, deps, path, cwd, offset, stream)
}

// ResolvePath implements FileReadHost. Reads and stats reject an empty path
// (ResolveExactPath); directory listing's empty-means-cwd uses resolveDir.
func (f *Files) ResolvePath(path, cwd string) string {
	return ResolveExactPath(path, f.paths.Home(), cwd)
}

// StatSafe implements FileReadHost.
func (f *Files) StatSafe(path string) (string, os.FileInfo, error) {
	return f.paths.StatSafe(path)
}

// ExplainDenied implements FileReadHost.
func (f *Files) ExplainDenied(path string, err error) error {
	return f.paths.ExplainDenied(path, err)
}

// FileChangedError implements FileReadHost.
func (f *Files) FileChangedError() error { return f.paths.FileChangedError() }

// StatPaths answers fs.stat for the Info sheet.
func (f *Files) StatPaths(paths []string, cwd string, detail bool) []PathStat {
	stat := f.statPath
	if detail {
		stat = f.statDetail
	}
	return StatPathsBounded(paths, DefaultStatTimeout,
		func(asked string) PathStat { return PathStat{Path: asked, Kind: "missing"} },
		func(asked string) PathStat { return stat(asked, cwd) },
	)
}

func (f *Files) statPath(asked, cwd string) PathStat {
	s := PathStat{Path: asked, Kind: "missing"}
	p := f.ResolvePath(asked, cwd)
	if p == "" {
		return s
	}
	_, st, err := f.paths.StatSafe(p)
	switch {
	case err == nil:
		s.Kind = f.meta.PathKind(st)
		if s.Kind == "file" {
			s.Size = st.Size()
		}
	case errors.Is(err, fs.ErrPermission):
		s.Kind = "denied"
	case errors.Is(err, fs.ErrNotExist):
		s.MissingConfirmed = true
	}
	return s
}

// ListDir serves fs.list.
func (f *Files) ListDir(path, cwd string) (map[string]any, error) {
	shown, real, err := f.paths.ResolveDir(path, cwd)
	if err != nil {
		return nil, err
	}
	return f.dirEntries(shown, real, "")
}

// ListTaskDir serves fs.task.list, confined to the selected directory.
func (f *Files) ListTaskDir(path, cwd string) (map[string]any, error) {
	if !filepath.IsAbs(cwd) {
		return nil, os.ErrPermission
	}
	_, root, err := f.paths.ResolveDir("", cwd)
	if err != nil {
		return nil, err
	}
	shown, real, err := f.paths.ResolveDir(path, cwd)
	if err != nil {
		return nil, err
	}
	if !machinefile.WithinTaskDirectory(root, real) {
		return nil, os.ErrPermission
	}
	return f.dirEntries(shown, real, root)
}

func (f *Files) dirEntries(path, real, taskRoot string) (map[string]any, error) {
	ents, err := os.ReadDir(real)
	if err != nil {
		return nil, f.paths.ExplainDenied(path, err)
	}
	if taskRoot != "" {
		ents = slices.DeleteFunc(ents, func(e os.DirEntry) bool {
			entry := filepath.Join(real, e.Name())
			if e.Type()&os.ModeSymlink != 0 {
				resolved, err := f.paths.RealPath(entry)
				return err != nil || !machinefile.WithinTaskDirectory(taskRoot, resolved)
			}
			return f.paths.OffLimitsResolved(entry) != nil || (!e.IsDir() && !e.Type().IsRegular())
		})
	}
	list, truncated := BuildDirListing(real, ents, f.paths.StatSafe, func(err error) bool {
		return f.listing.IsLinkLoop(err)
	}, f.listing.MarkIgnored)
	return map[string]any{"path": path, "entries": list, "truncated": truncated}, nil
}

type treeEntry struct{ e os.DirEntry }

func (f *Files) treeOrder(real string, ents []os.DirEntry) []treeEntry {
	ordered := OrderDirEntries(real, ents, f.paths.StatSafe, func(err error) bool {
		return f.listing.IsLinkLoop(err)
	})
	out := make([]treeEntry, len(ordered))
	for i, item := range ordered {
		out[i] = treeEntry{e: item.Entry()}
	}
	return out
}

// FindResult is the fs.find wire result.
type FindResult struct {
	Cwd       string   `json:"cwd"`
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated"`
	Source    string   `json:"source"`
}

var fileFindCache = NewFindCache()

// FindFiles serves fs.find with the bounded scan and single-flight cache.
func (f *Files) FindFiles(ctx context.Context, dir string, limit int) (*FindResult, error) {
	if limit <= 0 || limit > filescan.MaxFiles {
		limit = filescan.MaxFiles
	}
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("empty path")
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(f.paths.Home(), strings.TrimPrefix(dir, "~"))
	}
	asked := filepath.Clean(dir)
	real, err := f.paths.RealPath(AbsLocal(asked))
	if err != nil {
		return nil, f.paths.ReadMissing(f.paths.ExplainDenied(asked, err))
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, f.paths.ReadMissing(f.paths.ExplainDenied(asked, err))
	}
	if !st.IsDir() {
		return nil, errors.New("not a directory: " + asked)
	}
	key := FindKey(real, limit)
	e, owner := fileFindCache.Get(key, time.Now())
	if owner {
		go func() {
			lctx, cancel := context.WithTimeout(context.Background(), filescan.GitBudget+filescan.WalkBudget)
			defer cancel()
			scanner := filescan.NewScanner(f.paths.Home(), f.paths.OffLimitsResolved)
			r := scanner.List(lctx, real, limit)
			res := &FindResult{Files: r.Files(), Truncated: r.Truncated(), Source: r.Source()}
			fileFindCache.Finish(key, e, res, nil, time.Now())
		}()
	}
	if err := e.Wait(ctx); err != nil {
		return nil, err
	}
	if e.Err != nil {
		return nil, e.Err
	}
	cached := e.Res.(*FindResult)
	out := *cached
	out.Cwd = asked
	out.Files = slices.Clone(cached.Files)
	return &out, nil
}

// OpenRegular opens a regular client path through the guard.
func (f *Files) OpenRegular(asked, cwd string) (string, *os.File, os.FileInfo, error) {
	path := f.ResolvePath(asked, cwd)
	if path == "" {
		return "", nil, nil, errors.New("path cannot be resolved")
	}
	resolved, err := f.paths.RealPath(AbsLocal(path))
	if err != nil {
		return "", nil, nil, f.paths.ReadMissing(f.paths.ExplainDenied(path, err))
	}
	before, err := os.Stat(resolved)
	if err != nil {
		return "", nil, nil, f.paths.ReadMissing(f.paths.ExplainDenied(path, err))
	}
	if !before.Mode().IsRegular() {
		return "", nil, nil, errors.New("only regular files can be downloaded")
	}
	file, err := os.Open(resolved)
	if err != nil {
		return "", nil, nil, f.paths.ReadMissing(f.paths.ExplainDenied(path, err))
	}
	st, err := file.Stat()
	if err != nil {
		file.Close()
		return "", nil, nil, err
	}
	if !st.Mode().IsRegular() {
		file.Close()
		return "", nil, nil, errors.New("only regular files can be downloaded")
	}
	return path, file, st, nil
}

// ReadChunk serves file.chunk with revision pinning and the visibility bound.
func (f *Files) ReadChunk(p proto.FileChunkRequest) (*proto.FileChunk, error) {
	if p.Offset < 0 || p.Length < 0 || p.Length > proto.FileDownloadChunkBytes {
		return nil, errors.New("invalid file chunk range")
	}
	path, file, st, err := f.OpenRegular(p.Path, p.Cwd)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if !f.paths.InsideVisible(AbsLocal(path), p.Within) {
		return nil, f.paths.ReadMissing(os.ErrNotExist)
	}
	revision := f.meta.FileRevision(st)
	if p.Revision != "" && p.Revision != revision {
		return nil, f.paths.FileChangedError()
	}
	if p.Offset > st.Size() {
		return nil, errors.New("offset is outside the file")
	}
	out := &proto.FileChunk{Path: path, Name: filepath.Base(path), Size: st.Size(),
		Modified: st.ModTime(), Revision: revision, Offset: p.Offset, Within: p.Within}
	if p.Length == 0 {
		out.Mime = f.meta.FileMime(path, f.meta.ReadHead(file))
		return out, nil
	}
	out.Data = make([]byte, min(int64(p.Length), st.Size()-p.Offset))
	nr, err := file.ReadAt(out.Data, p.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if nr != len(out.Data) {
		return nil, io.ErrUnexpectedEOF
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return nil, f.paths.FileChangedError()
	}
	return out, nil
}

func (f *Files) statDetail(asked, cwd string) PathStat {
	s := PathStat{Path: asked, Kind: "missing"}
	p := f.ResolvePath(asked, cwd)
	if p == "" {
		return s
	}
	p = AbsLocal(p)
	dir, err := f.paths.RealPath(filepath.Dir(p))
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.Kind = "denied"
		}
		return s
	}
	self := filepath.Join(dir, filepath.Base(p))
	if err := f.paths.OffLimitsResolved(self); err != nil {
		return s
	}
	lst, err := os.Lstat(self)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.Kind = "denied"
		}
		return s
	}
	info, at := lst, self
	if lst.Mode()&fs.ModeSymlink != 0 {
		s.Symlink = true
		if target, err := os.Readlink(self); err == nil {
			s.LinkTarget = target
		}
		real, st, err := f.paths.StatSafe(p)
		switch {
		case err == nil:
			s.LinkReal, info, at = real, st, real
		case errors.Is(err, fs.ErrNotExist) || f.listing.IsLinkLoop(err):
			s.LinkBroken = true
		case errors.Is(err, fs.ErrPermission):
			s.Kind = "denied"
			return s
		default:
			return s
		}
	}
	switch {
	case s.LinkBroken:
		s.Kind = "link"
	case info.IsDir():
		s.Kind = "dir"
		s.Items, s.ItemsMore = fileinfo.CountItems(at)
	default:
		s.Kind = f.meta.PathKind(info)
		if s.Kind == "file" {
			s.Size = info.Size()
			if info.Mode().IsRegular() {
				s.Mime = f.meta.MimeAt(p, at)
			}
		}
	}
	mode := fileinfo.UnixMode(info.Mode())
	s.Mode = &mode
	mt := info.ModTime()
	s.ModTime = &mt
	if o := fileinfo.Sys(info, at); o.OK() {
		s.Owner, s.Group = fileinfo.UserName(o.UID()), fileinfo.GroupName(o.GID())
		if ctime := o.ChangeTime(); !ctime.IsZero() {
			s.ChangeTime = &ctime
		}
		if birth := o.Birth(); o.BirthKnown() && !birth.IsZero() {
			s.BirthTime = &birth
		}
	} else if birth := o.Birth(); o.BirthKnown() && !birth.IsZero() {
		s.BirthTime = &birth
	}
	return s
}
