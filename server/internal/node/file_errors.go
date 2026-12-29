package node

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errNotFound is the wire error for a file path that does not exist.
func errNotFound(path string) error {
	return &rpc.Error{Code: proto.CodeNotFound, Message: fmt.Sprintf("%s is not there", path)}
}
