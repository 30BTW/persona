package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/localpath"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// machineFileUploads owns the Node field that holds the streaming-upload
// session registry; the concrete registry and its session state live in
// machineops/local.
type machineFileUploads struct {
	reg filelocal.UploadRegistry
}

// browserHost adapts the Node path-guard kernel and its filesystem primitives to
// the machineops/local BrowserHost port. The browser engine owns the
// orchestration; the node keeps the security guards and platform explanations.
type browserHost struct{ n *Node }

var _ filelocal.BrowserHost = browserHost{}

func (h browserHost) Home() string { return h.n.home }

func (h browserHost) RealPath(path string) (string, error) { return h.n.realPath(path) }

func (h browserHost) IsPathGuardError(err error) bool {
	return errors.Is(err, localpath.ErrOffLimits) || errors.Is(err, errICloud) || errors.Is(err, localpath.ErrTooManyLinks)
}

func (h browserHost) IsLinkLoopError(err error) bool {
	return errors.Is(err, localpath.ErrTooManyLinks)
}

func (h browserHost) OffLimitsResolved(real string) error { return h.n.offLimitsResolved(real) }

func (h browserHost) ExplainDenied(path string, err error) error {
	return explainDenied(path, h.n.home, err)
}

func (h browserHost) StatSafe(path string) (string, os.FileInfo, error) {
	return h.n.statSafe(path)
}

func (h browserHost) IsHome(p string) bool { return isHome(p, h.n.home) }

func (h browserHost) IsManagerDir(dir string) bool { return isManagerDir(dir) }

func (h browserHost) HasProtectedDescendant(real string) bool {
	return h.n.hasProtectedDescendant(real)
}

func (h browserHost) InDataDirs(p string) []string { return h.n.inDataDirs(p) }

func (h browserHost) SecretBehind(next string) bool { return h.n.secretBehind(next) }

func (h browserHost) RenameExclusive(from, to string) error {
	return workspace.RenameExclusive(from, to)
}

func (h browserHost) PastRevision(real string, old os.FileInfo) {
	filelocal.PastRevision(real, old)
}

func (h browserHost) LogicalDriveRoots() []string { return machinefile.EnumerateLogicalDriveRoots() }

func (h browserHost) ListWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error) {
	return h.n.listWorkspaces(ctx)
}

func (h browserHost) RecentDirs() []proto.RecentDir { return h.n.recentDirs() }

func (h browserHost) PreviewAfterRead() func() { return h.n.machineFilePreviewAfterRead }

func (h browserHost) WriteBeforeVerify() func() { return h.n.machineFileWriteBeforeVerify }

func (n *Node) machineUploadLimit() int64 {
	if n.machineFileUploadMaxBytes > 0 {
		return n.machineFileUploadMaxBytes
	}
	return proto.MachineFileUploadMaxBytes
}

// handleMachineFiles dispatches machine file browser RPCs (Phase 6A reads +
// Phase 6B writes/uploads). A read of a path that is not there answers
// not_found (readMissing); the writes say so themselves (errNotFound).
func (n *Node) handleMachineFiles(ctx context.Context, method string, params json.RawMessage) (any, error) {
	eng := filelocal.NewBrowserEngine(browserHost{n: n})
	switch method {
	case proto.MethodMachineFilesRoots:
		return eng.Roots(ctx), nil
	case proto.MethodMachineFilesList:
		var req proto.MachineFileListRequest
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("bad params: %w", err)
			}
		}
		res, err := eng.List(req)
		return res, workspace.ReadMissing(err)
	case proto.MethodMachineFilesPreview:
		var req proto.MachineFilePreviewRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := eng.Preview(req)
		return res, workspace.ReadMissing(err)
	case proto.MethodMachineFilesTail:
		var req proto.MachineFileTailRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := eng.Tail(req)
		return res, workspace.ReadMissing(err)
	case proto.MethodMachineFilesChunk:
		var req proto.MachineFileChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := eng.Chunk(req)
		return res, workspace.ReadMissing(translateBrowserMarker(err))
	case proto.MethodMachineFilesWrite:
		var req proto.MachineFileWriteRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return eng.WriteEdit(req)
	case proto.MethodMachineFilesCreate:
		var req proto.MachineFileCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return eng.Create(req)
	case proto.MethodMachineFilesRename:
		var req proto.MachineFileRenameRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return eng.Rename(req)
	case proto.MethodMachineFilesDelete:
		var req proto.MachineFileDeleteRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return eng.Delete(req)
	case proto.MethodMachineFilesUploadBegin:
		var req proto.MachineFileUploadBeginRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return eng.UploadBegin(&n.mfUps.reg, req, n.machineUploadLimit())
	case proto.MethodMachineFilesUploadChunk:
		var req proto.MachineFileUploadChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		resp, err := eng.UploadChunk(&n.mfUps.reg, req)
		if errors.Is(err, filelocal.UploadRetired) {
			return nil, filelocal.UploadRetired
		}
		return resp, err
	case proto.MethodMachineFilesUploadEnd:
		var req proto.MachineFileUploadEndRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		resp, err := eng.UploadEnd(&n.mfUps.reg, req)
		if errors.Is(err, filelocal.UploadRetired) {
			return nil, filelocal.UploadRetired
		}
		return resp, err
	case proto.MethodMachineFilesUploadAbort:
		var req proto.MachineFileUploadAbortRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		eng.UploadAbort(&n.mfUps.reg, req.UploadID)
		return map[string]any{"aborted": true}, nil
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

// translateBrowserMarker maps the leaf pinned-file drift marker back to the
// shared node sentinel the root tests assert with errors.Is.
func translateBrowserMarker(err error) error {
	if errors.Is(err, filelocal.BrowserFileChangedMarker) {
		return localpath.ErrFileChanged
	}
	return err
}

// These registrations bind methods whose state and engines live in the
// machineops/local owner. The root keeps decoding, the shared admission chain
// and node-owned guards; machine.files still run through handleMachineFiles.

func init() {
	nodeRequest("dirs.list", func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, fmt.Errorf("bad params: %w", err)
			}
		}
		return filelocal.ListDirs(n.home, in.Path, n.recentDirs())
	})
	for _, name := range []string{
		methodFileUploadBegin, methodFileUploadChunk, methodFileUploadEnd, methodFileUploadAbort,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return n.uploadCall(name, raw)
		})
	}
	for _, name := range []string{
		proto.MethodMachineFilesRoots, proto.MethodMachineFilesList, proto.MethodMachineFilesPreview,
		proto.MethodMachineFilesTail, proto.MethodMachineFilesChunk,
		proto.MethodMachineFilesWrite, proto.MethodMachineFilesCreate,
		proto.MethodMachineFilesRename, proto.MethodMachineFilesDelete,
		proto.MethodMachineFilesUploadBegin, proto.MethodMachineFilesUploadChunk,
		proto.MethodMachineFilesUploadEnd, proto.MethodMachineFilesUploadAbort,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return n.handleMachineFiles(ctx, name, raw)
		})
	}
	nodeRequest(methodFileRead, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fileReadParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		fc, err := n.filesService().ReadFile(in.Path, in.Cwd, in.Offset, in.Stream, n.fileReadDeps)
		return fc, workspace.ReadMissing(err)
	})
	nodeRequest(methodFileChunk, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var chunk proto.FileChunkRequest
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return nil, err
		}
		return n.filesService().ReadChunk(chunk)
	})
	nodeRequest(methodFsStat, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsStatParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return map[string]any{"stats": n.filesService().StatPaths(in.Paths, in.Cwd, in.Detail)}, nil
	})
	nodeRequest(methodFsList, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsListParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.filesService().ListDir(in.Path, in.Cwd)
		return res, workspace.ReadMissing(err)
	})
	nodeRequest(methodFsTaskList, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsListParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.filesService().ListTaskDir(in.Path, in.Cwd)
		return res, workspace.ReadMissing(err)
	})
	nodeRequest(methodFsFind, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsFindParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.filesService().FindFiles(ctx, in.Cwd, in.Limit)
	})
	nodeRequest(methodFsWatch, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		if err := n.filesService().WatchSet(raw); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	})
	nodeRequest(devicewire.KnowledgeSearch, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in devicewire.KnowledgeSearchRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		return n.filesService().SearchKnowledge(ctx, in)
	})
	nodeRequest(devicewire.KnowledgeRead, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in devicewire.KnowledgeReadRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		return n.filesService().ReadKnowledge(in)
	})
	for _, name := range []string{
		methodFileRename, methodFileMove, methodFileTrash, methodFileRestore,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return n.fileEditor().EditCall(name, raw)
		})
	}
	for _, name := range []string{
		methodFileMkdir, methodFileWrite, methodFileZip, methodFileCopy,
		methodFileChmod, methodFileOperation,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return n.machineMaker.Call(ctx, name, raw)
		})
	}
	nodeRequest(methodFileConvert, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var c proto.FileConvertRequest
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		return n.filesService().ConvertFile(ctx, c)
	})
	nodeRequest(methodFileThumb, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var t proto.FileThumbRequest
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, err
		}
		return n.filesService().FileThumb(ctx, t)
	})
}

// filesHost adapts the node path guards to the machineops/local Files owner.
type filesHost struct{ n *Node }

var (
	_ filelocal.PathGuard     = filesHost{}
	_ filelocal.FileMetaHost  = filesHost{}
	_ filelocal.ListingHost   = filesHost{}
	_ filelocal.WatchHost     = filesHost{}
	_ filelocal.EditHost      = filesHost{}
	_ filelocal.EditLogHost   = filesHost{}
	_ filelocal.MakeGuardHost = filesHost{}
	_ filelocal.MakeEnvHost   = filesHost{}
)

func (h filesHost) Home() string { return h.n.home }
func (h filesHost) RealPath(p string) (string, error) {
	return h.n.realPath(p)
}
func (h filesHost) OffLimitsResolved(p string) error {
	return h.n.offLimitsResolved(p)
}
func (h filesHost) IsOffLimits(err error) bool { return errors.Is(err, localpath.ErrOffLimits) }
func (h filesHost) OpenNoBlockInRoot(root *os.Root, name string) (*os.File, error) {
	return localpath.OpenNoBlockInRoot(root, name)
}
func (h filesHost) StatSafe(path string) (string, os.FileInfo, error) {
	return h.n.statSafe(path)
}
func (h filesHost) ResolveDir(path, cwd string) (string, string, error) {
	return h.n.resolveDir(path, cwd)
}
func (h filesHost) ExplainDenied(path string, err error) error {
	return explainDenied(path, h.n.home, err)
}
func (h filesHost) FileChangedError() error { return localpath.ErrFileChanged }
func (h filesHost) PathKind(info os.FileInfo) string {
	return workspace.PathKindOf(info.Mode(), info.IsDir())
}
func (h filesHost) ReadMissing(err error) error { return workspace.ReadMissing(err) }
func (h filesHost) MarkIgnored(dir string, entries []filelocal.DirEntry) {
	markIgnored(dir, entries)
}
func (h filesHost) IsLinkLoop(err error) bool { return errors.Is(err, localpath.ErrTooManyLinks) }
func (h filesHost) InsideVisible(path string, within []string) bool {
	return workspace.InsideVisible(path, within, h.n.home, h.n.realPath)
}
func (h filesHost) FileRevision(info os.FileInfo) string { return workspace.FileRevision(info) }
func (h filesHost) FileMime(path string, head []byte) string {
	return workspace.FileMime(path, head)
}
func (h filesHost) MimeAt(path, at string) string { return workspace.MimeAt(path, at) }
func (h filesHost) ReadHead(file *os.File) []byte { return workspace.ReadHead(file) }
func (h filesHost) GitSignature(ctx context.Context, cwd string) string {
	return h.n.gitSignature(ctx, cwd)
}

// Shared edit/make guard surface (EditHost and MakeHost).
func (h filesHost) Logf(format string, args ...any) {
	if h.n.logger != nil {
		h.n.logger.Printf(format, args...)
	}
}
func (h filesHost) ResolvePath(path, cwd string) string { return h.n.resolvePath(path, cwd) }
func (h filesHost) Writable(real string) error          { return h.n.writable(real) }
func (h filesHost) WritableTree(real string) error      { return h.n.writableTree(real) }
func (h filesHost) WritableDir(path, cwd string) (string, string, error) {
	return h.n.writableDir(path, cwd)
}
func (h filesHost) IsHome(path string) bool               { return isHome(fold(path), h.n.home) }
func (h filesHost) RenameExclusive(from, to string) error { return workspace.RenameExclusive(from, to) }
func (h filesHost) Logger() *log.Logger                   { return h.n.logger }
func (h filesHost) BeforeTree() func()                    { return h.n.copyBeforeTreeHook }
func (h filesHost) ZipTempBase() string                   { return zipTempBase() }
func (h filesHost) SameFileRead(a, b os.FileInfo) bool    { return localpath.SameFileRead(a, b) }

// files is the connection-scoped Files owner.
func (n *Node) filesService() *filelocal.Files {
	n.machineFilesOnce.Do(func() {
		n.machineFiles = filelocal.NewFiles(filesHost{n: n}, filesHost{n: n}, filesHost{n: n}, filesHost{n: n})
	})
	return n.machineFiles
}
