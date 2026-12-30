package workspace

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// packMaxAge: a folder's zip that file.pack.done never removed (the manager went away mid-way) is removed by the next
// file.pack once it is this old.
const packMaxAge = 6 * time.Hour

// packSkippedNamed is how many of the entries a folder's zip left out are named in the answer.
const packSkippedNamed = 10

// PackFile hashes a single regular file to send as it is. It opens without blocking or following symlinks,
// bounds reads to proto.MaxAgentTransferBytes, and refuses files that change while being read.
func PackFile(ctx context.Context, asked, real string, info os.FileInfo, explainDenied func(error) error) (*proto.FilePack, error) {
	return packFileWithLimit(ctx, asked, real, info, proto.MaxAgentTransferBytes, explainDenied, nil)
}

func packFileWithLimit(
	ctx context.Context,
	asked, real string,
	info os.FileInfo,
	maxBytes int64,
	explainDenied func(error) error,
	afterStat func(string),
) (*proto.FilePack, error) {
	f, err := localpath.OpenNoBlock(real)
	if err != nil {
		if explainDenied != nil {
			return nil, explainDenied(err)
		}
		return nil, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || (info != nil && !os.SameFile(before, info)) {
		return nil, localpath.ErrFileChanged
	}
	if before.Size() > maxBytes {
		return nil, tooLargeToSend(before.Size())
	}
	if afterStat != nil {
		afterStat(real)
	}
	h := sha256.New()
	copied, err := io.Copy(h, io.LimitReader(ctxReader{ctx: ctx, r: f}, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if copied > maxBytes {
		return nil, tooLargeToSend(copied)
	}
	after, err := os.Lstat(real)
	if err != nil {
		return nil, err
	}
	if copied != before.Size() || !localpath.SameFileRead(before, after) || FileRevision(before) != FileRevision(after) {
		return nil, localpath.ErrFileChanged
	}
	return &proto.FilePack{
		Kind:     proto.FilePackFile,
		Path:     real,
		Name:     filepath.Base(asked),
		Source:   asked,
		Size:     before.Size(),
		Revision: FileRevision(before),
		SHA256:   hex.EncodeToString(h.Sum(nil)),
	}, nil
}

func tooLargeToSend(size int64) error {
	return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("%d MB is over the %d MB a transfer takes", size>>20, proto.MaxAgentTransferBytes>>20)}
}

// ctxReader stops a long read when ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// hashingWriter writes to w and hashes what it wrote.
type hashingWriter struct {
	w io.Writer
	h hash.Hash
}

func (hw hashingWriter) Write(p []byte) (int, error) {
	n, err := hw.w.Write(p)
	hw.h.Write(p[:n])
	return n, err
}

type packDirHooks struct {
	beforeOpen func(path string)
	afterStat  func(path string)
}

// PackDir zips the folder real into a temporary file under base/p-*/top.zip: its files and folders, never
// through a link, without what offLimits refuses or what is a credential by name (left out and counted, as are
// links, special files, TOCTOU-swapped entries and unreadable files). Reads are strictly bounded by maxFiles and maxBytes.
func PackDir(
	ctx context.Context,
	base, asked, real, name, top string,
	maxFiles int,
	maxBytes int64,
	offLimits func(string) error,
	explainDenied func(error) error,
) (*proto.FilePack, error) {
	return packDirWithLimits(ctx, base, asked, real, name, top, maxFiles, maxBytes, offLimits, explainDenied, packDirHooks{})
}

func packDirWithLimits(
	ctx context.Context,
	base, asked, real, name, top string,
	maxFiles int,
	maxBytes int64,
	offLimits func(string) error,
	explainDenied func(error) error,
	hooks packDirHooks,
) (pack *proto.FilePack, err error) {
	CleanOldPacks(base, time.Now())
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(base, "p-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	out, err := os.OpenFile(filepath.Join(dir, top+".zip"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if out != nil {
			_ = out.Close()
		}
	}()
	h := sha256.New()
	zw := zip.NewWriter(hashingWriter{w: out, h: h})
	pack = &proto.FilePack{Kind: proto.FilePackDir, Name: name, Source: asked, Temp: true}
	skip := func(rel string) {
		pack.Skipped++
		if len(pack.SkippedNames) < packSkippedNamed {
			pack.SkippedNames = append(pack.SkippedNames, filepath.ToSlash(rel))
		}
	}
	walkErr := filepath.WalkDir(real, func(path string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, _ := filepath.Rel(real, path)
		if err != nil {
			if path == real {
				return err
			}
			skip(rel)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path != real && ((offLimits != nil && offLimits(path) != nil) || identity.TransferSecretPath(filepath.ToSlash(rel))) {
			skip(rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			skip(rel)
			return nil
		}
		inZip := top
		if path != real {
			inZip = top + "/" + filepath.ToSlash(rel)
		}
		switch {
		case info.IsDir():
			hd, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			hd.Name, hd.Method = inZip+"/", zip.Store
			_, err = zw.CreateHeader(hd)
			return err
		case !info.Mode().IsRegular(): // links, sockets, devices, pipes
			skip(rel)
			return nil
		}
		if hooks.beforeOpen != nil {
			hooks.beforeOpen(path)
		}
		f, err := localpath.OpenNoBlock(path)
		if err != nil {
			skip(rel)
			return nil
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || !os.SameFile(st, info) { // replaced by something else since it was listed
			skip(rel)
			return nil
		}
		if pack.Files+1 > maxFiles {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to send", maxFiles)}
		}
		remaining := maxBytes - pack.Bytes
		if remaining < 0 || st.Size() > remaining {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to send", maxBytes>>30)}
		}
		if hooks.afterStat != nil {
			hooks.afterStat(path)
		}
		hd, err := zip.FileInfoHeader(st)
		if err != nil {
			return err
		}
		hd.Name, hd.Method = inZip, zip.Deflate
		w, err := zw.CreateHeader(hd)
		if err != nil {
			return err
		}
		written, err := io.Copy(w, io.LimitReader(ctxReader{ctx: ctx, r: f}, remaining+1))
		if err != nil {
			return err
		}
		if written > remaining {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to send", maxBytes>>30)}
		}
		pack.Files++
		pack.Bytes += written
		return nil
	})
	if walkErr != nil {
		if explainDenied != nil {
			return nil, explainDenied(walkErr)
		}
		return nil, walkErr
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := out.Close(); err != nil {
		out = nil
		return nil, err
	}
	zipPath := out.Name()
	out = nil
	st, err := os.Stat(zipPath)
	if err != nil {
		return nil, err
	}
	if st.Size() > proto.MaxAgentTransferBytes {
		return nil, tooLargeToSend(st.Size())
	}
	pack.Path, pack.Size, pack.Revision, pack.SHA256 = zipPath, st.Size(), FileRevision(st), hex.EncodeToString(h.Sum(nil))
	return pack, nil
}

// CleanOldPacks removes the zips older than packMaxAge.
func CleanOldPacks(base string, now time.Time) {
	ents, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range ents {
		if info, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), "p-") && now.Sub(info.ModTime()) > packMaxAge {
			_ = os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
}
