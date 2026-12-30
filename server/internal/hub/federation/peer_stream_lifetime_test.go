package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// TestPeerStreamLifetime is the migrated HUB-MESH-STREAM-LIFETIME property case
// (#631): a dialed multiplexed stream is accepted onto the peer listener and
// keeps carrying bytes across setup, large payloads and closure.
func TestPeerStreamLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		ln := &chanListener{ch: make(chan net.Conn, 1), done: make(chan struct{})}
		p := NewPeer(&streamLifetimeHost{id: "local"}, &TunnelState{}, nil, nil)
		p.peerServer = &peerHTTPServer{ln: ln}
		local := &Link{H: p, HubID: "remote", Ctx: ctx}
		remote := &Link{H: p, HubID: "local", Ctx: ctx}
		local.RPC, remote.RPC = rpc.New("l", a), rpc.New("r", b)
		local.Mux, remote.Mux = streams.New(local.RPC.Notify), streams.New(remote.RPC.Notify)
		defer local.Mux.CloseAll()
		defer remote.Mux.CloseAll()
		local.RPC.OnEvent = func(e string, p json.RawMessage) { local.Mux.Event(e, p) }
		remote.RPC.OnEvent = func(e string, p json.RawMessage) { remote.Mux.Event(e, p) }

		remote.RPC.OnRequest = func(_ context.Context, _ string, params json.RawMessage) (any, error) {
			var open StreamOpen
			if err := json.Unmarshal(params, &open); err != nil {
				return nil, err
			}
			return struct{}{}, p.AcceptPeerStream(remote, open.ID)
		}
		go local.RPC.Serve(ctx, a)
		go remote.RPC.Serve(ctx, b)
		setup, cancel := context.WithCancel(ctx)
		conn, err := local.DialStream(setup)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		mate := <-ln.ch
		defer mate.Close()
		go io.Copy(mate, mate)
		rng := rand.New(rand.NewPCG(0x132598d867f9e9e3, 1))
		for _, n := range []int{1, 127, 4097} {
			payload := make([]byte, n)
			for i := range payload {
				payload[i] = byte(rng.Uint32())
			}
			if _, err := conn.Write(payload); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, n)
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("stream after setup: %v", err)
			}
		}
		conn.Close()
	})
}

type streamLifetimeHost struct {
	Host
	id string
}

func (h *streamLifetimeHost) HubID() string { return h.id }
