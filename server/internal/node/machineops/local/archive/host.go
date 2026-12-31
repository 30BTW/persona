package archive

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// fileRevision is the archive entry identity the node file reads use: size and
// modification nanoseconds. The archive owner keeps this local so it does not
// import the node root's workspace package.
func fileRevision(st os.FileInfo) string {
	return fmt.Sprintf("%x-%x", st.Size(), st.ModTime().UnixNano())
}

// Host supplies the node-owned path guard and regular-file open used by the
// archive RPCs. The archive owner keeps format detection, entry validation,
// streaming cursors and the archive_invalid_entry error contract.
type Host interface {
	OpenRegular(path, cwd string) (resolved string, file *os.File, info os.FileInfo, err error)
	ResolvePath(path, cwd string) string
	StatSafe(path string) (string, os.FileInfo, error)
}

// List handles file.archive_list: inspects an archive directly on this computer
// without extracting anything to disk, returning a display-only entry list plus
// format and revision metadata.
func List(ctx context.Context, host Host, req proto.ArchiveListRequest) (*proto.ArchiveListResponse, error) {
	if strings.TrimSpace(req.Path) == "" {
		return nil, errArchiveInvalidEntry("archive path is required")
	}
	resolved, f, st, err := host.OpenRegular(req.Path, req.Cwd)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	base := filepath.Base(resolved)
	format, err := DetectFormat(base)
	if err != nil {
		return nil, err
	}
	revision := fileRevision(st)

	entries, unsafeCount, err := ListEntries(ctx, f, st, base, format)
	if err != nil {
		return nil, err
	}
	if after, statErr := f.Stat(); statErr != nil || !localpath.SameFileRead(st, after) {
		return nil, localpath.ErrFileChanged
	}
	if entries == nil {
		entries = []proto.ArchiveEntry{}
	}
	return &proto.ArchiveListResponse{
		Path:          resolved,
		Name:          base,
		Format:        format,
		Size:          st.Size(),
		Revision:      revision,
		Entries:       entries,
		TotalEntries:  len(entries),
		UnsafeEntries: unsafeCount,
		MaxEntryBytes: MaxEntryBytes,
	}, nil
}

// Entry handles file.archive_entry: streams a single regular file entry from an
// archive in bounded chunks.
func Entry(ctx context.Context, cache *Cache, host Host, req proto.ArchiveEntryRequest) (*proto.ArchiveEntryChunk, error) {
	if strings.TrimSpace(req.Path) == "" {
		return nil, errArchiveInvalidEntry("archive path is required")
	}
	wantEntry, ok := ValidateRequestedEntry(req.Entry)
	if !ok {
		return nil, errArchiveInvalidEntry("invalid archive entry path")
	}
	if req.Offset < 0 || req.Length < 0 || req.Length > proto.ArchiveEntryChunkBytes {
		return nil, errArchiveInvalidEntry("invalid chunk range")
	}
	wantLen := req.Length
	if wantLen == 0 && req.Offset > 0 {
		wantLen = proto.ArchiveEntryChunkBytes
	}

	// Fast path: continue from an open in-memory cursor for sequential reads (including offset 0 after a length=0 probe),
	// verifying the path and on-disk revision still match what opened the cursor.
	if req.StreamID != "" && req.Revision != "" {
		if resolved := host.ResolvePath(req.Path, req.Cwd); resolved != "" {
			if _, st, err := host.StatSafe(resolved); err == nil && st.Mode().IsRegular() && fileRevision(st) == req.Revision {
				if stream := cache.Take(req.StreamID, resolved, req.Revision, wantEntry, req.Offset); stream != nil {
					return cache.ReadChunk(stream, wantLen)
				}
			} else {
				cache.Discard(req.StreamID, resolved, req.Revision, wantEntry)
			}
		}
	}

	resolved, f, st, err := host.OpenRegular(req.Path, req.Cwd)
	if err != nil {
		return nil, err
	}
	revision := fileRevision(st)
	if req.Revision != "" && req.Revision != revision {
		f.Close()
		return nil, localpath.ErrFileChanged
	}
	format, err := DetectFormat(filepath.Base(resolved))
	if err != nil {
		f.Close()
		return nil, err
	}

	stream, err := OpenEntryStream(ctx, f, resolved, revision, st, format, wantEntry)
	if err != nil {
		f.Close()
		return nil, err
	}
	// Transfer ownership of f to stream.closers; if anything below fails, stream.Close closes everything.
	if req.Offset > 0 {
		if err := stream.SkipTo(req.Offset); err != nil {
			stream.Close()
			return nil, err
		}
	}
	return cache.ReadChunk(stream, wantLen)
}
