package fileops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/local/archive/archivetest"
	"github.com/nwverse/persona/server/internal/proto"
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
