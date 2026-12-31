package local

import (
	"errors"
	"io/fs"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// boundaryRPCError keeps errors.Is(err, localpath.ErrOffLimits) true while
// presenting the machine-file boundary code to the RPC client.
type boundaryRPCError struct{ err error }

func (e boundaryRPCError) Error() string { return e.err.Error() }
func (e boundaryRPCError) Unwrap() error { return e.err }
func (e boundaryRPCError) As(target any) bool {
	if dst, ok := target.(**rpc.Error); ok {
		*dst = &rpc.Error{Code: proto.CodeMachineFileBoundary, Message: e.err.Error()}
		return true
	}
	return false
}

// readMissing maps a missing path to not_found and an off-limits secret
// boundary to the machine-file boundary code, matching the node RPC response
// the root package's file reads have always returned.
func readMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return &rpc.Error{Code: proto.CodeNotFound, Message: err.Error()}
	}
	var re *rpc.Error
	if errors.Is(err, localpath.ErrOffLimits) && !errors.As(err, &re) {
		return boundaryRPCError{err: err}
	}
	return err
}
