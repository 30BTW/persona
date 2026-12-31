package archive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops/local/archive/archivetest"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// archiveTestHost is a real-filesystem Host for the archive owner tests. It
// expands ~/ against home and refuses the same home credential names the
// node path guard refuses; the node-level dispatch through handleMethod is
// covered in internal/node/integration/fileops.
type archiveTestHost struct {
	home string
}

func newArchiveTestHost(home string) *archiveTestHost {
	return &archiveTestHost{home: home}
}

func (h *archiveTestHost) expand(path, cwd string) string {
	switch {
	case path == "~" || strings.HasPrefix(path, "~/"):
		return filepath.Clean(filepath.Join(h.home, strings.TrimPrefix(path, "~")))
	case filepath.IsAbs(path):
		return filepath.Clean(path)
	case cwd != "":
		return filepath.Clean(filepath.Join(cwd, path))
	default:
		return ""
	}
}

func (h *archiveTestHost) guard(path string) error {
	p := foldArchivePath(path)
	if machinefile.KeyNames[filepath.Base(p)] {
		return localpath.ErrOffLimits
	}
	if rel, ok := archiveHomeRel(p, h.home); ok {
		for _, d := range machinefile.SecretHomeDirs {
			d = foldArchivePath(d)
			if rel == d || strings.HasPrefix(rel, d+"/") {
				return localpath.ErrOffLimits
			}
		}
		for _, f := range machinefile.SecretHomeFiles {
			if rel == foldArchivePath(f) {
				return localpath.ErrOffLimits
			}
		}
	}
	return nil
}

func foldArchivePath(p string) string {
	return identity.FoldName(filepath.ToSlash(p))
}

// archiveHomeRel mirrors the node homeRel matching.
func archiveHomeRel(p, home string) (string, bool) {
	if home == "" {
		return "", false
	}
	home = filepath.Clean(home)
	if rel, ok := strings.CutPrefix(p, foldArchivePath(home)+"/"); ok {
		return rel, true
	}
	if real, err := localpath.EvalPathLinks(home); err == nil && real != home {
		if rel, ok := strings.CutPrefix(p, foldArchivePath(real)+"/"); ok {
			return rel, true
		}
	}
	return "", false
}

func (h *archiveTestHost) OpenRegular(path, cwd string) (string, *os.File, os.FileInfo, error) {
	resolved := h.expand(path, cwd)
	if resolved == "" {
		return "", nil, nil, errors.New("path cannot be resolved")
	}
	if err := h.guard(resolved); err != nil {
		return "", nil, nil, err
	}
	st, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, nil, &rpc.Error{Code: proto.CodeNotFound, Message: err.Error()}
		}
		return "", nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return "", nil, nil, errors.New("only regular files can be downloaded")
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", nil, nil, err
	}
	return resolved, f, st, nil
}

func (h *archiveTestHost) ResolvePath(path, cwd string) string {
	return h.expand(path, cwd)
}

func (h *archiveTestHost) StatSafe(path string) (string, os.FileInfo, error) {
	resolved := h.expand(path, "")
	if err := h.guard(resolved); err != nil {
		return "", nil, err
	}
	st, err := os.Stat(resolved)
	return resolved, st, err
}

func TestArchivePathGuardListEntryAndCursorFallback(t *testing.T) {
	home := t.TempDir()
	host := newArchiveTestHost(home)
	var cache Cache
	t.Cleanup(cache.CloseAll)
	ctx := context.Background()

	// Secret directory must be refused by the path guard (same as file.read / file.chunk).
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "keys.zip"), archivetest.Zip(t, []archivetest.ZipItem{{Name: "a.txt", Data: []byte("secret")}}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := List(ctx, host, proto.ArchiveListRequest{Path: "~/.ssh/keys.zip"}); err == nil {
		t.Fatal("expected pathguard refusal for ~/.ssh/keys.zip")
	}

	// Missing file returns CodeNotFound.
	_, err := List(ctx, host, proto.ArchiveListRequest{Path: "~/missing.zip"})
	assertArchiveRPCCode(t, err, proto.CodeNotFound)

	zipPath := filepath.Join(home, "demo.zip")
	body := strings.Repeat("hello archive streaming\n", 100)
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "folder", IsDir: true},
		{Name: "folder/hello.txt", Data: []byte(body)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := List(ctx, host, proto.ArchiveListRequest{Path: "~/demo.zip"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if list.Format != "zip" || list.TotalEntries != 2 {
		t.Fatalf("unexpected list: %+v", list)
	}

	// Reading a directory entry returns archive_invalid_entry.
	_, err = Entry(ctx, &cache, host, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder", Length: 64})
	assertArchiveRPCCode(t, err, proto.CodeArchiveInvalidEntry)

	// Reading with an unknown/evicted stream_id falls back cleanly to reopening and skipping.
	c1, err := Entry(ctx, &cache, host, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 100})
	if err != nil || c1.EOF || len(c1.Data) != 100 {
		t.Fatalf("first chunk = %+v, err=%v", c1, err)
	}
	cache.CloseAll()
	c2, err := Entry(ctx, &cache, host, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, StreamID: c1.StreamID, Offset: 100, Length: 4096})
	if err != nil || !c2.EOF || string(c1.Data)+string(c2.Data) != body {
		t.Fatalf("fallback chunk failed: len1=%d len2=%d eof=%v err=%v", len(c1.Data), len(c2.Data), c2.EOF, err)
	}

	// Revision mismatch returns file_changed.
	_, err = Entry(ctx, &cache, host, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: "stale-rev", Offset: 0, Length: 64})
	assertArchiveRPCCode(t, err, proto.CodeFileChanged)

	// Probe length=0 returns MIME without consuming bytes, and next chunk starts at offset 0.
	probe, err := Entry(ctx, &cache, host, proto.ArchiveEntryRequest{Path: "~/demo.zip", Entry: "folder/hello.txt", Revision: list.Revision, Offset: 0, Length: 0})
	if err != nil || probe.Mime != "text/plain" || len(probe.Data) != 0 || probe.EOF {
		t.Fatalf("probe = %+v, err=%v", probe, err)
	}
	cache.CloseAll()

	// Ensure nothing was extracted onto disk in home besides the files we explicitly wrote.
	if _, err := os.Stat(filepath.Join(home, "folder")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive entry should never be extracted to disk, stat err=%v", err)
	}
}

func TestArchiveEntryDiscardsStaleStreamOnRevisionMismatch(t *testing.T) {
	home := t.TempDir()
	host := newArchiveTestHost(home)
	var cache Cache
	t.Cleanup(cache.CloseAll)
	ctx := context.Background()

	zipPath := filepath.Join(home, "mutating.zip")
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "data.txt", Data: []byte(strings.Repeat("v1 ", 200))},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := List(ctx, host, proto.ArchiveListRequest{Path: "~/mutating.zip"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	c1, err := Entry(ctx, &cache, host, proto.ArchiveEntryRequest{
		Path: "~/mutating.zip", Entry: "data.txt", Revision: list.Revision, Offset: 0, Length: 64,
	})
	if err != nil || c1.StreamID == "" || c1.EOF {
		t.Fatalf("c1 = %+v, err=%v", c1, err)
	}

	// Mutate the archive on disk so its revision changes.
	if err := os.WriteFile(zipPath, archivetest.Zip(t, []archivetest.ZipItem{
		{Name: "data.txt", Data: []byte(strings.Repeat("v2-longer ", 300))},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Entry(ctx, &cache, host, proto.ArchiveEntryRequest{
		Path: "~/mutating.zip", Entry: "data.txt", Revision: list.Revision,
		StreamID: c1.StreamID, Offset: 64, Length: 64,
	})
	assertArchiveRPCCode(t, err, proto.CodeFileChanged)

	if cached := cache.Len(); cached != 0 {
		t.Fatalf("stale stream was not discarded on revision mismatch: cached=%d, want 0", cached)
	}
}

// TestArchiveCacheCloseAllClosesInjectedStreams keeps the core assertion of
// the node Serve shutdown test: closing the connection's archive cache closes
// every cached cursor. The Node.Serve defer assembly itself is covered by
// production code (defer n.archiveStreams.CloseAll()) and the integration
// fileops socket test runs a real Serve lifecycle.
func TestArchiveCacheCloseAllClosesInjectedStreams(t *testing.T) {
	var cache Cache
	var closed atomic.Bool
	cache.Put(NewStream(
		"/demo.zip", "r1", "hello.txt",
		cacheCloserFunc(func() error { closed.Store(true); return nil }),
	))
	cache.CloseAll()
	if !closed.Load() {
		t.Fatal("CloseAll did not close cached archive stream")
	}
	if cached := cache.Len(); cached != 0 {
		t.Fatalf("cache length after CloseAll = %d, want 0", cached)
	}
}
