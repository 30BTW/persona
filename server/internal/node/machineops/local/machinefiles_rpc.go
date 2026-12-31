package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/localpath"

	"github.com/nwverse/persona/server/internal/proto"
)

// MachineFileUploadLimit resolves the streaming-upload byte cap: a positive
// test or configuration override wins, otherwise the protocol default.
func MachineFileUploadLimit(override int64) int64 {
	if override > 0 {
		return override
	}
	return proto.MachineFileUploadMaxBytes
}

// HandleMachineFiles dispatches machine file browser RPCs (Phase 6A reads plus
// Phase 6B writes/uploads) against the browser engine. A read of a path that is
// not there answers not_found (readMissing); the writes say so
// themselves (errNotFound). The node keeps the path-guard host adapter and the
// shared admission chain; the engine, upload registry and response mapping are
// owned here.
func HandleMachineFiles(ctx context.Context, host BrowserHost, registry *UploadRegistry, maxBytes int64, method string, params json.RawMessage) (any, error) {
	eng := NewBrowserEngine(host)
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
		return eng.UploadBegin(registry, req, MachineFileUploadLimit(maxBytes))
	case proto.MethodMachineFilesUploadChunk:
		var req proto.MachineFileUploadChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		resp, err := eng.UploadChunk(registry, req)
		if errors.Is(err, UploadRetired) {
			return nil, UploadRetired
		}
		return resp, err
	case proto.MethodMachineFilesUploadEnd:
		var req proto.MachineFileUploadEndRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		resp, err := eng.UploadEnd(registry, req)
		if errors.Is(err, UploadRetired) {
			return nil, UploadRetired
		}
		return resp, err
	case proto.MethodMachineFilesUploadAbort:
		var req proto.MachineFileUploadAbortRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		eng.UploadAbort(registry, req.UploadID)
		return map[string]any{"aborted": true}, nil
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

// translateBrowserMarker maps the leaf pinned-file drift marker back to the
// shared node sentinel the root tests assert with errors.Is.
func translateBrowserMarker(err error) error {
	if errors.Is(err, BrowserFileChangedMarker) {
		return localpath.ErrFileChanged
	}
	return err
}
