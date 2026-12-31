//go:build !windows

package localext_test

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

// startNode serves a standalone node whose user folder is home and whose data folder is data, and returns the
// manager's end of its connection. The test's environment is what the node reads at startup.
func startNode(t *testing.T, home, data string) *rpc.Peer {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", data)
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(data, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(data, "plugin-skills"))
	t.Setenv("PATH", os.Getenv("PATH")) // New extends it
	n, err := node.New("0.15.0-test", func(_ *node.Methods, _, _ string, l *log.Logger) { l.SetOutput(io.Discard) })
	if err != nil {
		t.Fatal(err)
	}
	sockets := testhome.ShortTempDir(t)
	config := node.LocalConfig{DataDir: data, AttachPath: filepath.Join(sockets, "a.sock"),
		HookPath: filepath.Join(sockets, "k.sock"), RuntimePath: filepath.Join(sockets, "r.sock")}
	nodeConn, hubConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served, closed := make(chan error, 1), make(chan struct{})
	go func() { served <- node.ServeStandalone(ctx, n, config, nodeConn, nodeConn) }()
	peer := rpc.New("hub", hubConn)
	peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	go func() {
		defer close(closed)
		_ = peer.Serve(ctx, hubConn)
	}()
	t.Cleanup(func() {
		cancel()
		peer.Close(nil)
		_ = hubConn.Close()
		_ = nodeConn.Close()
		<-closed
		<-served
	})
	return peer
}

// call is one manager call's answer.
func call[R any](t *testing.T, peer *rpc.Peer, method string, params any) (R, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var answer R
	err := peer.Call(ctx, method, params, &answer)
	return answer, err
}

// privateDir is a short folder only its owner can write, as the node requires of the path to a registration.
func privateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(testhome.ShortTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}
