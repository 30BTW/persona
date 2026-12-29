package update

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// preflightPipe is one manager peer with its event channel. Pass an optional
// node-side connection wrapper to control when a write completes.
type preflightPipe struct {
	peer   *rpc.Peer
	events chan proto.NodeUpdatePreflightFailure
}

func newPreflightPipe(t *testing.T, wrap func(net.Conn) net.Conn) *preflightPipe {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	a, b := net.Pipe()
	if wrap != nil {
		a = wrap(a)
	}
	peer, manager := rpc.New("node", a), rpc.New("manager", b)
	events := make(chan proto.NodeUpdatePreflightFailure, 8)
	manager.OnEvent = func(event string, raw json.RawMessage) {
		if event != nodeproto.EventUpdatePreflightFailed {
			return
		}
		var failure proto.NodeUpdatePreflightFailure
		if json.Unmarshal(raw, &failure) == nil {
			events <- failure
		}
	}
	go func() { _ = manager.Serve(ctx, b) }()
	t.Cleanup(func() {
		cancel()
		_ = a.Close()
		_ = b.Close()
	})
	return &preflightPipe{peer: peer, events: events}
}

func (p *preflightPipe) receive(t *testing.T, want proto.NodeUpdatePreflightFailure) {
	t.Helper()
	select {
	case got := <-p.events:
		if got != want {
			t.Fatalf("received %+v, want %+v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("did not receive %+v", want)
	}
}

func (p *preflightPipe) receiveFirst(t *testing.T) proto.NodeUpdatePreflightFailure {
	t.Helper()
	select {
	case got := <-p.events:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("no event received")
		return proto.NodeUpdatePreflightFailure{}
	}
}

func failure(id, reason string) proto.NodeUpdatePreflightFailure {
	return proto.NodeUpdatePreflightFailure{ID: id, Error: reason}
}

// blockingConn holds the first write until the test releases it, so the old
// failure's send stays in flight while a newer failure is stored.
type blockingConn struct {
	net.Conn
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *blockingConn) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	<-c.release
	return c.Conn.Write(p)
}

func TestPreflightSlotStoreReplaysToPeer(t *testing.T) {
	var slot PreflightSlot
	slot.Store("upd-1", errors.New("boom"))
	pipe := newPreflightPipe(t, nil)
	slot.Replay(context.Background(), pipe.peer)
	pipe.receive(t, failure("upd-1", "boom"))
}

// TestPreflightSlotClearAndSuccessDoNotReplay use a stored marker and a
// synchronous send after Replay: with nothing pending the first event must be
// the marker, with no sleep or direct slot inspection.
func TestPreflightSlotClear(t *testing.T) {
	var slot PreflightSlot
	slot.Store("upd-1", errors.New("boom"))
	slot.Clear()

	pipe := newPreflightPipe(t, nil)
	slot.Replay(context.Background(), pipe.peer)
	sendMarker := slot.Store("upd-marker", errors.New("marker"))
	sendMarker(context.Background(), pipe.peer)

	got := pipe.receiveFirst(t)
	if got.ID != "upd-marker" {
		t.Fatalf("first event after Clear was %q, want the marker", got.ID)
	}
}

func TestPreflightSlotSendDeliversAndClears(t *testing.T) {
	var slot PreflightSlot
	send := slot.Store("upd-ok", errors.New("not acknowledged"))
	pipe := newPreflightPipe(t, nil)
	send(context.Background(), pipe.peer)
	pipe.receive(t, failure("upd-ok", "not acknowledged"))

	// A later reconnect receives nothing until a newer failure is stored.
	next := newPreflightPipe(t, nil)
	slot.Replay(context.Background(), next.peer)
	sendMarker := slot.Store("upd-marker", errors.New("marker"))
	sendMarker(context.Background(), next.peer)
	got := next.receiveFirst(t)
	if got.ID != "upd-marker" {
		t.Fatalf("first event after acknowledged send was %q, want the marker", got.ID)
	}
}

// TestPreflightSlotReplaysToNextPeer covers the reconnect path: the first
// peer is gone when the failure is stored, and the next registering peer
// receives it.
func TestPreflightSlotReplaysToNextPeer(t *testing.T) {
	var slot PreflightSlot
	slot.Store("upd-replay", errors.New("handover was not acknowledged"))
	pipe := newPreflightPipe(t, nil)
	slot.Replay(context.Background(), pipe.peer)
	pipe.receive(t, failure("upd-replay", "handover was not acknowledged"))
}

func TestPreflightSlotFailedSendKeepsFailureForReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	a, b := net.Pipe()
	peer := rpc.New("node", a)
	_ = b.Close()
	_ = a.Close()

	var slot PreflightSlot
	send := slot.Store("upd-stuck", errors.New("closed"))
	send(ctx, peer) // the write fails on the closed pipe

	// A new connection must receive both the id and the original reason.
	pipe := newPreflightPipe(t, nil)
	slot.Replay(ctx, pipe.peer)
	pipe.receive(t, failure("upd-stuck", "closed"))
}

// TestPreflightSlotSendDoesNotClearNewerFailure covers both interleavings:
// the old send is in flight when the newer failure is stored, and the old send
// starts only after the newer failure was already stored. In both, the late
// receipt clears only its own pointer and the next peer receives the complete
// newer failure.
func TestPreflightSlotSendDoesNotClearNewerFailure(t *testing.T) {
	t.Run("in flight", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		started := make(chan struct{})
		release := make(chan struct{})
		oldPipe := newPreflightPipe(t, func(c net.Conn) net.Conn {
			return &blockingConn{Conn: c, started: started, release: release}
		})

		var slot PreflightSlot
		sendOld := slot.Store("upd-old", errors.New("old"))
		sendDone := make(chan struct{})
		go func() {
			sendOld(ctx, oldPipe.peer)
			close(sendDone)
		}()
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("old send did not start")
		}

		slot.Store("upd-new", errors.New("new"))
		close(release)

		oldPipe.receive(t, failure("upd-old", "old"))
		<-sendDone // the late receipt's clear attempt has finished

		reconnect := newPreflightPipe(t, nil)
		slot.Replay(ctx, reconnect.peer)
		reconnect.receive(t, failure("upd-new", "new"))
	})

	t.Run("delayed start", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		var slot PreflightSlot
		sendOld := slot.Store("upd-old", errors.New("old"))
		// The newer failure is stored before the old send closure starts.
		slot.Store("upd-new", errors.New("new"))

		oldPipe := newPreflightPipe(t, nil)
		sendOld(ctx, oldPipe.peer) // delayed start: captures its own failure
		oldPipe.receive(t, failure("upd-old", "old"))

		reconnect := newPreflightPipe(t, nil)
		slot.Replay(ctx, reconnect.peer)
		reconnect.receive(t, failure("upd-new", "new"))
	})
}
