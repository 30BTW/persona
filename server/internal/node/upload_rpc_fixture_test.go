package node

import (
	"context"
	"io"
	"log"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// uploadRPCFixture serves one Node over an in-memory pipe for RPC-level tests. The
// upload registry itself is tested in machineops/local; this fixture only
// wires the connection and request handler.
type uploadRPCFixture struct {
	n    *Node
	peer *rpc.Peer
}

func newUploadRPCFixture(t *testing.T) *uploadRPCFixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	n := &Node{home: dir, dir: dir, state: newRecords(), logger: log.New(io.Discard, "", 0)}
	n.initFileEngines()
	client, server := net.Pipe()
	peer, nodePeer := rpc.New("h", client), rpc.New("n", server)
	nodePeer.OnRequest = n.handle
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 2)
	go func() { _ = peer.Serve(ctx, client); done <- struct{}{} }()
	go func() { _ = nodePeer.Serve(ctx, server); done <- struct{}{} }()
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
		_ = server.Close()
		awaitUpload(t, done)
		awaitUpload(t, done)
	})
	return &uploadRPCFixture{n: n, peer: peer}
}

func awaitUpload[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("operation did not settle")
		var zero T
		return zero
	}
}
