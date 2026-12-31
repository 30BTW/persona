package fileops

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/machineops/local/archive/archivetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

// TestArchiveRPCDispatch pins the nodeRPC registration of the archive methods:
// the archive owner package owns the streaming/cursor behavior (covered in
// machineops/local/archive), while this test verifies the node connection
// actually dispatches file.archive_list / file.archive_entry over RPC.
func TestArchiveRPCDispatch(t *testing.T) {
	home := testhome.ShortTempDir(t)
	host := startFileNode(t, home)

	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "keys.zip"),
		archivetest.Zip(t, []archivetest.ZipItem{{Name: "a.txt", Data: []byte("secret")}}), 0o600); err != nil {
		t.Fatal(err)
	}

	// The node path guard refuses the secret archive through the RPC boundary.
	err := host.call(proto.MethodFileArchiveList, proto.ArchiveListRequest{Path: "~/.ssh/keys.zip"}, nil)
	assertRPCCode(t, "archive list secret", err, proto.CodeMachineFileBoundary)

	zipPath := filepath.Join(home, "demo.zip")
	body := strings.Repeat("hello archive streaming\n", 100)
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "folder", IsDir: true},
		{Name: "folder/hello.txt", Data: []byte(body)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	var list proto.ArchiveListResponse
	if err := host.call(proto.MethodFileArchiveList, proto.ArchiveListRequest{Path: "~/demo.zip"}, &list); err != nil {
		t.Fatalf("file.archive_list: %v", err)
	}
	if list.Format != "zip" || list.TotalEntries != 2 {
		t.Fatalf("unexpected RPC list: %+v", list)
	}

	err = host.call(proto.MethodFileArchiveEntry, proto.ArchiveEntryRequest{
		Path: "~/demo.zip", Entry: "folder", Length: 64,
	}, nil)
	assertRPCCode(t, "archive entry directory", err, proto.CodeArchiveInvalidEntry)

	// A real file entry streams through the node-owned cursor cache.
	var chunk proto.ArchiveEntryChunk
	if err := host.call(proto.MethodFileArchiveEntry, proto.ArchiveEntryRequest{
		Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 100,
	}, &chunk); err != nil {
		t.Fatalf("file.archive_entry: %v", err)
	}
	if chunk.EOF || len(chunk.Data) != 100 {
		t.Fatalf("unexpected first chunk: %+v", chunk)
	}
}

// openZipFDs counts open file descriptors in this process whose target is the
// resolved zip path. The node runs in-process, so its retained archive cursor
// appears in /proc/self/fd.
func openZipFDs(t *testing.T, zipPath string) int {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(zipPath)
	if err != nil {
		t.Fatalf("eval zip path: %v", err)
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("/proc/self/fd unavailable: %v", err)
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err != nil {
			continue
		}
		if real, evalErr := filepath.EvalSymlinks(target); evalErr == nil {
			target = real
		}
		if target == resolved {
			count++
		}
	}
	return count
}

// TestArchiveServeExitClosesCursor proves the root Serve defer
// archiveStreams.CloseAll() releases an open archive cursor when the
// connection ends. It drives a real cursor over RPC and inspects the open file
// descriptors while Serve is alive and after it returns.
func TestArchiveServeExitClosesCursor(t *testing.T) {
	home := testhome.ShortTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, ".persona"))

	zipPath := filepath.Join(home, "cursor.zip")
	body := strings.Repeat("hello archive streaming\n", 100)
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "folder", IsDir: true},
		{Name: "folder/hello.txt", Data: []byte(body)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	n, err := node.New("test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverConn, clientConn := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- n.Serve(ctx, serverConn, serverConn, nil) }()
	peer := rpc.New("hub", clientConn)
	go func() { _ = peer.Serve(ctx, clientConn) }()

	call := func(method string, params, out any) {
		t.Helper()
		cctx, ccancel := context.WithTimeout(context.Background(), callTimeout)
		defer ccancel()
		if err := peer.Call(cctx, method, params, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}

	var list proto.ArchiveListResponse
	call(proto.MethodFileArchiveList, proto.ArchiveListRequest{Path: "~/cursor.zip"}, &list)
	var chunk proto.ArchiveEntryChunk
	call(proto.MethodFileArchiveEntry, proto.ArchiveEntryRequest{
		Path: "~/cursor.zip", Entry: "folder/hello.txt", Revision: list.Revision,
		Offset: 0, Length: 100,
	}, &chunk)
	if chunk.EOF || chunk.StreamID == "" {
		t.Fatalf("expected an open non-EOF cursor, got %+v", chunk)
	}

	if runtime.GOOS == "linux" {
		if before := openZipFDs(t, zipPath); before < 1 {
			t.Fatalf("expected an open zip fd while Serve runs, got %d", before)
		}
	}

	// End the connection without t.Cleanup closing it first, then wait for Serve.
	_ = clientConn.Close()
	_ = serverConn.Close()
	select {
	case serveErr := <-done:
		if serveErr != nil && !errors.Is(serveErr, io.EOF) {
			t.Fatalf("Serve: %v", serveErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not exit after the connection closed")
	}

	if runtime.GOOS == "linux" {
		if after := openZipFDs(t, zipPath); after != 0 {
			t.Fatalf("archive cursor fds still open after Serve exit: %d", after)
		}
	}
	// On Windows the open file lock would make deletion fail; closing the cursor
	// on Serve exit must let the zip be removed.
	if err := os.Remove(zipPath); err != nil {
		t.Fatalf("zip still locked after Serve exit: %v", err)
	}
}
