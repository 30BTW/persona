// Package fileops_test drives file and archive RPCs against a real in-process
// node through the exported stdio Serve API. It exists for guard behavior that
// depends on the root node's connection-scoped state and cannot be replicated
// inside the machineops/local owner package.
package fileops

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/rpc"
)

const callTimeout = 30 * time.Second

type fileNode struct {
	t      *testing.T
	n      *node.Node
	peer   *rpc.Peer
	cancel context.CancelFunc
	conn   net.Conn
	done   chan error
}

// startFileNode serves a standalone node whose home is the given directory.
// Environment variables the node guard reads (PERSONA_HOME, CLAUDE_CONFIG_DIR,
// CODEX_HOME) are left to the test, so set them before calling.
func startFileNode(t *testing.T, home string) *fileNode {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serverConn, clientConn := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx, serverConn, serverConn, nil) }()

	peer := rpc.New("hub", clientConn)
	go func() { _ = peer.Serve(ctx, clientConn) }()

	f := &fileNode{
		t:      t,
		n:      n,
		peer:   peer,
		cancel: cancel,
		conn:   clientConn,
		done:   done,
	}
	t.Cleanup(func() {
		cancel()
		_ = clientConn.Close()
		_ = serverConn.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("node.Serve did not exit within 10s")
		}
	})
	return f
}

func (f *fileNode) call(method string, params any, out any) error {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return f.peer.Call(ctx, method, params, out)
}

func (f *fileNode) mustCall(method string, params any, out any) {
	f.t.Helper()
	if err := f.call(method, params, out); err != nil {
		f.t.Fatalf("%s: %v", method, err)
	}
}

func assertRPCCode(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected rpc.Error %q, got nil", name, want)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != want {
		t.Fatalf("%s: got %v, want rpc.Error with code %q", name, err, want)
	}
}
