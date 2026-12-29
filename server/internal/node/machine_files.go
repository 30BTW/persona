package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// machineFileUploads is the Node-owned streaming-upload session registry. The
// concrete registry and its session state live in machineops/local; this wrapper
// preserves the Node field type and the lowercase shutdown hook node.go calls.
type machineFileUploads struct {
	reg filelocal.UploadRegistry
}

func (u *machineFileUploads) abortAll() { u.reg.AbortAll() }

// browserHost adapts the Node path-guard kernel and its filesystem primitives to
// the machineops/local BrowserHost port. The browser engine owns the
// orchestration; the node keeps the security guards and platform explanations.
type browserHost struct{ n *Node }

var _ filelocal.BrowserHost = browserHost{}

func (h browserHost) Home() string { return h.n.home }

func (h browserHost) RealPath(path string) (string, error) { return h.n.realPath(path) }

func (h browserHost) IsPathGuardError(err error) bool {
	return errors.Is(err, errOffLimits) || errors.Is(err, errICloud) || errors.Is(err, errTooManyLinks)
}

func (h browserHost) IsLinkLoopError(err error) bool { return errors.Is(err, errTooManyLinks) }

func (h browserHost) OffLimitsResolved(real string) error { return h.n.offLimitsResolved(real) }

func (h browserHost) ExplainDenied(path string, err error) error {
	return explainDenied(path, h.n.home, err)
}

func (h browserHost) ExplainRename(shown string, err error) error { return explainRename(shown, err) }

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

func (h browserHost) RenameExclusive(from, to string) error { return renameExcl(from, to) }

func (h browserHost) PastRevision(real string, old os.FileInfo) {
	pastRevision(real, old)
}

func (h browserHost) LogicalDriveRoots() []string { return machinefile.EnumerateLogicalDriveRoots() }

func (h browserHost) ListWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error) {
	return h.n.listWorkspaces(ctx)
}

func (h browserHost) RecentDirs() []proto.RecentDir { return h.n.recentDirs() }

func (h browserHost) PreviewAfterRead() func() { return h.n.machineFilePreviewAfterRead }

func (h browserHost) WriteBeforeVerify() func() { return h.n.machineFileWriteBeforeVerify }

// browserEngine builds a stateless engine over this node's guard host. Upload
// sessions live in n.mfUps (a long-lived Node field).
func (n *Node) browserEngine() *filelocal.BrowserEngine {
	return filelocal.NewBrowserEngine(browserHost{n: n})
}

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
	eng := n.browserEngine()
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
		return res, readMissing(err)
	case proto.MethodMachineFilesPreview:
		var req proto.MachineFilePreviewRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := eng.Preview(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesTail:
		var req proto.MachineFileTailRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := eng.Tail(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesChunk:
		var req proto.MachineFileChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := eng.Chunk(req)
		return res, readMissing(translateBrowserMarker(err))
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
		return errFileChanged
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
}
