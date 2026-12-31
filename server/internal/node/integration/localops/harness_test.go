// Package localops_test drives the node's machine-local RPC methods over the
// public node.New/Serve entry, black-box style. It contains no production Go
// files: every case enters through the manager peer, never the root package's
// unexported handle.
package localops_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type harness struct {
	t      *testing.T
	node   *node.Node
	peer   *rpc.Peer
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	asked  func(method string, params json.RawMessage) (any, error)
}

// harnessBase is captured before any case overrides TMPDIR, so the node home
// and socket fixtures never count as upload staging files in a case's TMPDIR.
var harnessBase = func() string {
	d, err := os.MkdirTemp("", "localops-base-")
	if err != nil {
		panic(err)
	}
	return d
}()

func newHarness(t *testing.T) *harness {
	t.Helper()
	root, err := os.MkdirTemp(harnessBase, "run-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	personaHome := filepath.Join(home, ".persona")
	for _, d := range []string{home, personaHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", personaHome)
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")

	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	nodeEnd, mgrEnd := net.Pipe()
	serveErr := make(chan error, 1)
	go func() { serveErr <- n.Serve(ctx, nodeEnd, nodeEnd, nil) }()

	h := &harness{t: t, node: n, ctx: ctx, cancel: cancel}
	manager := rpc.New("manager", mgrEnd)
	manager.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		if h.asked != nil {
			return h.asked(method, raw)
		}
		return map[string]any{"ok": true}, nil
	}
	h.peer = manager
	// file.upload.chunk is a bulk-lane method; both peers must enable the lane.
	manager.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	go func() { _ = manager.Serve(ctx, mgrEnd) }()

	t.Cleanup(func() {
		cancel()
		_ = mgrEnd.Close()
		_ = nodeEnd.Close()
		select {
		case <-serveErr:
		case <-time.After(10 * time.Second):
		}
	})

	// The manager's handoff, as the real hub sends it. Extra paths stay inside
	// the throwaway HOME so discovery never reads the developer machine.
	h.must("node.configure", map[string]any{
		"machine_id":      "test-box",
		"manager_id":      "manager",
		"engines":         []string{},
		"extra_path":      []string{filepath.Join(home, "bin")},
		"herdr_autostart": false,
	})
	// Negotiate bulk lanes so file.upload.chunk frames reach the bulk decoder.
	if _, err := h.call("node.info", map[string]any{}); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	if err := manager.UpgradeLanes(h.ctx); err != nil {
		t.Fatalf("UpgradeLanes: %v", err)
	}
	return h
}

func (h *harness) call(method string, params any) (json.RawMessage, error) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer cancel()
	var out json.RawMessage
	err := h.peer.Call(ctx, method, params, &out)
	return out, err
}

func (h *harness) must(method string, params any) json.RawMessage {
	h.t.Helper()
	out, err := h.call(method, params)
	if err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
	return out
}
