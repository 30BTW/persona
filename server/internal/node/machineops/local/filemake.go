package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// MakeHost is the node composition root's guard and environment surface for
// the file create/write/zip/copy/chmod owner.
type MakeGuardHost interface {
	Home() string
	ResolvePath(path, cwd string) string
	RealPath(path string) (string, error)
	OffLimitsResolved(path string) error
	ExplainDenied(path string, err error) error
	Writable(real string) error
	WritableTree(real string) error
	WritableDir(path, cwd string) (shown, real string, err error)
	IsHome(string) bool
	StatSafe(path string) (string, os.FileInfo, error)
}

// MakeEnvHost supplies the process environment and revision helpers.
type MakeEnvHost interface {
	Logger() *log.Logger
	BeforeTree() func()
	ZipTempBase() string
	FileRevision(os.FileInfo) string
	SameFileRead(os.FileInfo, os.FileInfo) bool
}

// Maker owns folder creation, text writes, zips, copies, permission changes
// and their long-operation records.
type Maker struct {
	guard MakeGuardHost
	env   MakeEnvHost
	ops   *operations
	copy  *CopyEngine
	zip   *ZipEngine
}

// NewMaker builds the file write owner and its copy/zip engines.
func NewMaker(guard MakeGuardHost, env MakeEnvHost, trash trashMover) *Maker {
	m := &Maker{guard: guard, env: env, ops: newOperations()}
	m.copy = NewCopyEngine(m, trash)
	m.zip = NewZipEngine(m)
	return m
}

// CopyEngine exposes the shared copy engine (construction identity tests).
func (m *Maker) CopyEngine() *CopyEngine { return m.copy }

// ZipEngine exposes the shared zip engine (construction identity tests).
func (m *Maker) ZipEngine() *ZipEngine { return m.zip }

// Logger implements CopyHost.
func (m *Maker) Logger() *log.Logger { return m.env.Logger() }

// BeforeTree implements CopyHost.
func (m *Maker) BeforeTree() func() { return m.env.BeforeTree() }

// ZipTempBase implements CopyHost.
func (m *Maker) ZipTempBase() string { return m.env.ZipTempBase() }

// WritableDir implements CopyHost.
func (m *Maker) WritableDir(path, cwd string) (string, string, error) {
	return m.guard.WritableDir(path, cwd)
}

// WritableTree implements CopyHost.
func (m *Maker) WritableTree(real string) error { return m.guard.WritableTree(real) }

// OffLimitsResolved implements CopyHost.
func (m *Maker) OffLimitsResolved(real string) error { return m.guard.OffLimitsResolved(real) }

// ReadEntry implements CopyHost and resolves one source path as itself.
func (m *Maker) ReadEntry(path, cwd string) (string, error) { return m.readEntry(path, cwd) }

// MaxWriteBytes caps file.write text size.
const MaxWriteBytes = 4 << 20

type fileMakeParams struct {
	Path        string   `json:"path"`
	Paths       []string `json:"paths"`
	Cwd         string   `json:"cwd"`
	Dir         string   `json:"dir"`
	Name        string   `json:"name"`
	Text        *string  `json:"text"`
	Create      bool     `json:"create"`
	Revision    string   `json:"revision"`
	SHA256      string   `json:"sha256"`
	Force       bool     `json:"force"`
	Conflict    string   `json:"conflict"`
	OperationID string   `json:"operation_id"`
	Mode        *int     `json:"mode"`
}

// Call decodes and dispatches the six file make/change methods.
func (m *Maker) Call(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p fileMakeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	switch method {
	case "file.mkdir":
		path, err := m.makeDir(p.Dir, p.Cwd, p.Name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": path}, nil
	case "file.write":
		return m.writeText(p)
	case "file.zip":
		if p.OperationID == "" {
			return m.zipPaths(ctx, p.Paths, p.Cwd, p.Dir, p.Name, nil)
		}
		return m.ops.Run(p.OperationID, "zip", func(report *OperationReporter) (any, error) {
			return m.zipPaths(ctx, p.Paths, p.Cwd, p.Dir, p.Name, report)
		})
	case "file.copy":
		if p.OperationID == "" {
			return m.copyFiles(ctx, p.Paths, p.Cwd, p.Dir, p.Conflict, nil)
		}
		return m.ops.Run(p.OperationID, "copy", func(report *OperationReporter) (any, error) {
			return m.copyFiles(ctx, p.Paths, p.Cwd, p.Dir, p.Conflict, report)
		})
	case "file.operation":
		op, ok := m.ops.Get(p.OperationID)
		if !ok {
			return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "file operation not found"}
		}
		return op, nil
	case "file.chmod":
		return m.changeMode(p.Path, p.Cwd, p.Mode)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}

func (m *Maker) makeDir(dir, cwd, name string) (string, error) {
	if err := machinefile.CheckEntryName(name); err != nil {
		return "", err
	}
	shown, real, err := m.guard.WritableDir(dir, cwd)
	if err != nil {
		return "", err
	}
	target := filepath.Join(real, name)
	if err := m.guard.Writable(target); err != nil {
		return "", err
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", errExists(name)
		}
		return "", err
	}
	return machinefile.InFolder(shown, name), nil
}

type fileWritten struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Revision string    `json:"revision"`
	ModTime  time.Time `json:"mtime"`
}

func errChanged(st os.FileInfo, revision string) error {
	data, _ := json.Marshal(map[string]any{"revision": revision, "mtime": st.ModTime()})
	return &rpc.Error{Code: proto.CodeFileChanged, Message: "the file changed on the computer since it was opened", Data: data}
}

func (m *Maker) writeText(p fileMakeParams) (*fileWritten, error) {
	if p.Text == nil {
		return nil, errors.New("text is required")
	}
	data := []byte(*p.Text)
	if len(data) > MaxWriteBytes {
		return nil, &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("too large to save from here (over %d MB)", MaxWriteBytes>>20)}
	}
	if p.Create {
		dir, name := SplitExactPath(p.Path)
		if err := machinefile.CheckEntryName(name); err != nil {
			return nil, err
		}
		if dir == "" {
			dir = p.Cwd
		}
		shown, real, err := m.guard.WritableDir(dir, p.Cwd)
		if err != nil {
			return nil, err
		}
		if err := m.guard.Writable(filepath.Join(real, name)); err != nil {
			return nil, err
		}
		path, err := ReserveNumbered(real, name, false)
		if err != nil {
			return nil, err
		}
		if err := os.Chmod(path, 0o644); err != nil {
			_ = os.Remove(path)
			return nil, err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			_ = os.Remove(path)
			return nil, err
		}
		return written(machinefile.InFolder(shown, name), path, m.env)
	}
	shown := p.Path
	asked := m.guard.ResolvePath(shown, p.Cwd)
	if asked == "" {
		return nil, errors.New("empty path")
	}
	real, st, err := m.guard.StatSafe(asked)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, browserNotFoundError(shown)
	}
	if err != nil {
		return nil, m.guard.ExplainDenied(asked, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", shown)
	}
	if err := m.guard.Writable(real); err != nil {
		return nil, err
	}
	revision := m.env.FileRevision(st)
	if !machinefile.EditCASAllowed(machinefile.EditCASInput{
		Force:           p.Force,
		OpenedRevision:  p.Revision,
		CurrentRevision: revision,
	}) {
		if p.SHA256 == "" || !machinefile.FileMatchesSHA256(real, p.SHA256, MaxWriteBytes) {
			return nil, errChanged(st, revision)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(real), ".persona-write-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Chmod(st.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if now, err := os.Stat(real); err == nil && !p.Force && !m.env.SameFileRead(st, now) {
		return nil, errChanged(now, m.env.FileRevision(now))
	}
	if err := os.Rename(tmp.Name(), real); err != nil {
		return nil, err
	}
	PastRevision(real, st)
	return written(shown, real, m.env)
}

func written(shown, real string, host MakeEnvHost) (*fileWritten, error) {
	st, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	return &fileWritten{Path: shown, Size: st.Size(), Revision: host.FileRevision(st), ModTime: st.ModTime()}, nil
}

type fileZipped struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Files int    `json:"files"`
}

func (m *Maker) readEntry(path, cwd string) (string, error) {
	shown, ok := ExactPathTrimSlash(path)
	if !ok {
		return "", errors.New("empty path")
	}
	abs := ExpandExactPath(shown, m.guard.Home(), cwd)
	if abs == "" {
		return "", errors.New("empty path")
	}
	abs = AbsLocal(abs)
	parent, err := m.guard.RealPath(filepath.Dir(abs))
	if err != nil {
		return "", m.guard.ExplainDenied(shown, err)
	}
	real := filepath.Join(parent, filepath.Base(abs))
	if err := m.guard.OffLimitsResolved(real); err != nil {
		return "", err
	}
	if _, err := os.Lstat(real); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", browserNotFoundError(shown)
		}
		return "", m.guard.ExplainDenied(shown, err)
	}
	return real, nil
}

func (m *Maker) changeMode(path, cwd string, mode *int) (map[string]any, error) {
	if runtime.GOOS == "windows" {
		return nil, &rpc.Error{Code: "unsupported", Message: "this computer has no Unix permissions to change"}
	}
	if mode == nil || *mode < 0 || *mode > 0o777 {
		return nil, errors.New("mode must be from 0 to 0777")
	}
	shown := path
	asked := m.guard.ResolvePath(shown, cwd)
	if asked == "" {
		return nil, errors.New("empty path")
	}
	real, _, err := m.guard.StatSafe(asked)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, browserNotFoundError(shown)
	}
	if err != nil {
		return nil, m.guard.ExplainDenied(asked, err)
	}
	if m.guard.IsHome(real) {
		return nil, editReadOnly(shown)
	}
	if err := m.guard.Writable(real); err != nil {
		return nil, err
	}
	if err := os.Chmod(real, fs.FileMode(*mode)); err != nil {
		return nil, err
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if l := m.env.Logger(); l != nil {
		l.Printf("permissions changed from the phone: %s %o", real, st.Mode().Perm())
	}
	return map[string]any{"path": shown, "mode": fileinfo.UnixMode(st.Mode())}, nil
}

func (m *Maker) zipPaths(ctx context.Context, paths []string, cwd, dir, name string, report *OperationReporter) (*fileZipped, error) {
	z, err := m.zip.ZipPaths(ctx, paths, cwd, dir, name, NewProgressReporter(report, m.ops.afterWrite))
	if err != nil {
		return nil, err
	}
	return &fileZipped{Path: z.Path, Name: z.Name, Size: z.Size, Files: z.Files}, nil
}

func (m *Maker) copyFiles(ctx context.Context, paths []string, cwd, dir, conflict string, report *OperationReporter) (map[string]any, error) {
	res, err := m.copy.CopyFiles(ctx, paths, cwd, dir, conflict, NewProgressReporter(report, m.ops.afterWrite))
	if err != nil {
		return nil, err
	}
	copied := make([]map[string]string, 0, len(res.Copied))
	for _, e := range res.Copied {
		copied = append(copied, map[string]string{"from": e.From, "to": e.To})
	}
	return map[string]any{"copied": copied}, nil
}

func (m *Maker) SetAfterWrite(hook func()) { m.ops.afterWrite = hook }
