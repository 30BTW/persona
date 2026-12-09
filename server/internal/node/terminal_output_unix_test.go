//go:build linux || darwin

package node

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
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
