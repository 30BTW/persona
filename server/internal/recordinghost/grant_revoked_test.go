package recordinghost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extmgr/jobrelay"
)

func wsPair(t *testing.T) (srv, cli *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- c
		_, _, _ = c.Read(r.Context())
	}))
	t.Cleanup(s.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+s.Listener.Addr().String(), nil)
	if err != nil {
		t.Fatalf("dial websocket pair: %v", err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	select {
	case sc := <-accepted:
		t.Cleanup(func() { _ = sc.CloseNow() })
		return sc, c
	case <-ctx.Done():
		t.Fatal("websocket pair server did not accept")
		return nil, nil
	}
}

// TestTranscriptionBridgeRevokedAddRejects closes the revocation window between
// authentication and session publication: add must report a grant revoked
// before registration, and closing the rejected session must close both sockets.
func TestTranscriptionBridgeRevokedAddRejects(t *testing.T) {
	down, peerDown := wsPair(t)
	up, peerUp := wsPair(t)

	g := &bridgeGrant{}
	g.revoke() // revoked before the session is registered

	sess := jobrelay.New(context.Background(), down, up, func(context.Context) bool { return true }, jobrelay.FrameWait, jobrelay.EndWait)
	if g.add(sess) {
		t.Fatal("add on a revoked grant must return false")
	}

	sess.Close() // as handleWS does with a rejected one
	g.mu.Lock()
	n := len(g.sessions)
	revoked := g.revoked
	g.mu.Unlock()
	if n != 0 || !revoked {
		t.Fatalf("grant after rejected add: sessions=%d revoked=%v, want 0/true", n, revoked)
	}

	peerClosed := func(name string, c *websocket.Conn) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, _, err := c.Read(ctx); err == nil {
			t.Fatalf("%s peer read after rejection: expected a close error", name)
		}
	}
	peerClosed("down", peerDown)
	peerClosed("up", peerUp)
}
