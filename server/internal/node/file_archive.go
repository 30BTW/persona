package node

import (
	"context"
	"os"

	archiveops "github.com/nwverse/persona/server/internal/node/machineops/local/archive"
	"github.com/nwverse/persona/server/internal/proto"
)

// archiveHost adapts the node file service to the archive owner's Host port.
// Path resolution and stat safety are supplied by the shared filesHost adapter;
// only regular-file opening needs the Files service. The cursor cache itself is
// owned by the node connection (node.go field) and closed on Serve exit; format
// detection and streaming live in machineops/local/archive.
type archiveHost struct {
	filesHost
}

var _ archiveops.Host = archiveHost{}

func (h archiveHost) OpenRegular(path, cwd string) (string, *os.File, os.FileInfo, error) {
	return h.n.filesService().OpenRegular(path, cwd)
}

func init() {
	nodeRPC(proto.MethodFileArchiveList, func(n *Node, ctx context.Context, req proto.ArchiveListRequest) (*proto.ArchiveListResponse, error) {
		return archiveops.List(ctx, archiveHost{filesHost: filesHost{n: n}}, req)
	})
	nodeRPC(proto.MethodFileArchiveEntry, func(n *Node, ctx context.Context, req proto.ArchiveEntryRequest) (*proto.ArchiveEntryChunk, error) {
		return archiveops.Entry(ctx, &n.archiveStreams, archiveHost{filesHost: filesHost{n: n}}, req)
	})
}
