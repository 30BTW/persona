//go:build linux || darwin

package node

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTerminalOutputUsesPrivateReadOnlyNodeSocket(t *testing.T) {
	shortHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := &Node{machineID: "canonical", peer: rpc.New("n", io.Discard)}
	u := outputLease(n, localOutputSecret(3))
	installLocalOutputWatch(ctx, n, u.WatchID)
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	path := nodeclient.SocketPath()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("node.sock mode = %o, want 0600", info.Mode().Perm())
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	local := &outputTestSocket{Conn: conn, dec: json.NewDecoder(conn)}
	write := json.NewEncoder(conn)
	if err := write.Encode(sockRequest{Kind: terminalOutputOpen, Input: json.RawMessage(`{"nonce":"` + u.Nonce + `"}`)}); err != nil {
		t.Fatal(err)
	}
	local.pending(t)
	if !n.applyTerminalOutput(ctx, u, true) {
		t.Fatal("grant refused")
	}
	local.admitted(t, u)
	if err := write.Encode(sockRequest{Kind: "terminal.input", Input: json.RawMessage(`{"text":"echo unexpected"}`)}); err != nil {
		t.Fatal(err)
	}
	local.closed(t)
	if n.applyTerminalOutput(ctx, u, false) {
		t.Fatal("a closed socket's lease renewed")
	}

	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	unprotected, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unprotected.Close()
	_ = unprotected.SetDeadline(time.Now().Add(5 * time.Second))
	nonce := localOutputSecret(4)
	if err := json.NewEncoder(unprotected).Encode(sockRequest{Kind: terminalOutputOpen,
		Input: json.RawMessage(`{"nonce":"` + nonce + `"}`)}); err != nil {
		t.Fatal(err)
	}
	blocked := (&outputTestSocket{Conn: unprotected, dec: json.NewDecoder(unprotected)}).reply(t)
	if blocked.Error != "terminal_output_unavailable" || blocked.Pending {
		t.Fatalf("unprotected socket opened local output: %+v", blocked)
	}
}

func TestTerminalOutputUsesTheAcceptingSocketGeneration(t *testing.T) {
	for _, kept := range []bool{false, true} {
		name := "standalone"
		if kept {
			name = "resident"
		}
		t.Run(name, func(t *testing.T) {
			shortHome(t)
			ctx := t.Context()
			n := &Node{machineID: "canonical", peer: rpc.New("n", io.Discard)}
			u := outputLease(n, localOutputSecret(5))
			installLocalOutputWatch(ctx, n, u.WatchID)
			owner := &socketOwner{lockPath: AttachSocketPath() + ".run"}
			if kept {
				owner = openTestResident(t).sockets
			}
			w := n.hookSocket(ctx, owner)
			if err := w.check(0); err != nil {
				t.Fatal(err)
			}
			old := w.view
			accepted := make(chan struct{})
			old.Listener = &notifyingListener{Listener: old.Listener, accepted: accepted}
			t.Cleanup(func() { _ = old.Close() })
			n.serveHookSocket(ctx, w, old)
			connect := func() net.Conn {
				t.Helper()
				c, err := net.DialTimeout("unix", w.path, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				return c
			}
			stale := connect() // Accepted by the original listener, with no request bytes yet.
			select {
			case <-accepted:
			case <-time.After(5 * time.Second):
				t.Fatal("the original listener did not accept the connection")
			}
			if err := os.Rename(w.path, w.path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := w.check(0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = w.view.Close() })
			n.serveHookSocket(ctx, w, w.view)
			fresh := connect()
			open := func(c net.Conn) terminalOutputOpenReply {
				t.Helper()
				if err := json.NewEncoder(c).Encode(sockRequest{Kind: terminalOutputOpen,
					Input: json.RawMessage(`{"nonce":"` + u.Nonce + `"}`)}); err != nil {
					t.Fatal(err)
				}
				return (&outputTestSocket{Conn: c, dec: json.NewDecoder(c)}).reply(t)
			}
			if got := open(stale); got.Error != "terminal_output_unavailable" {
				t.Fatalf("old connection borrowed the new binding: %+v", got)
			}
			if got := open(fresh); !got.Pending {
				t.Fatalf("new connection did not use its own binding: %+v", got)
			}
		})
	}
}

type notifyingListener struct {
	net.Listener
	accepted chan struct{}
	once     sync.Once
}

func (l *notifyingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.once.Do(func() { close(l.accepted) })
	}
	return c, err
}
