//go:build unix

package fileops

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/testhome"
)

// TestArchiveServeLeavesOuterHomeSocketsAlone verifies that a stdio node
// Serve lifecycle does not touch the outer home node/runtime sockets. The
// archive stream close-on-exit assertion formerly run as the "archive serve"
// subtest is covered in machineops/local/archive by
// TestArchiveCacheCloseAllClosesInjectedStreams (Cache.CloseAll closes every
// injected cursor); the Node.Serve defer wiring is production code.
func TestArchiveServeLeavesOuterHomeSocketsAlone(t *testing.T) {
	testhome.ShortHome(t)
	const reply = "outer home\n"
	before := make(map[string]os.FileInfo)
	for _, path := range []string{nodeclient.SocketPath(), node.RuntimeSocketPath()} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_, _ = io.WriteString(c, reply)
				_ = c.Close()
			}
		}()
		before[path], err = os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Run a full stdio Serve lifecycle and end it by closing the input pipe,
	// as the former archive-close subtest did.
	n, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- n.Serve(ctx, pr, io.Discard, nil) }()

	_ = pw.Close()
	select {
	case err := <-serveDone:
		if err != nil && err != io.EOF {
			t.Fatalf("Node.Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Node.Serve did not exit")
	}

	for path, file := range before {
		if after, err := os.Lstat(path); err != nil || !os.SameFile(file, after) {
			t.Errorf("outer socket %s changed: %v", path, err)
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Error(err)
			continue
		}
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		got, err := io.ReadAll(c)
		_ = c.Close()
		if err != nil || string(got) != reply {
			t.Errorf("outer socket %s replied %q, %v", path, got, err)
		}
	}
}
