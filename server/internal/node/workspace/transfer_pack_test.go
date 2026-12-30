package workspace

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func packTestSHA(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func packTestRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func writePackTestFile(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makePackTestFIFO(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo %s: %v (%s)", path, err, strings.TrimSpace(string(out)))
	}
}

func runPackWithoutBlocking(t *testing.T, label string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("%s blocked for more than 3s", label)
	}
}

func appendPackFileBytes(t *testing.T, path, extra string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(extra); err != nil {
		t.Fatal(err)
	}
}

func packTestZipEntries(t *testing.T, zipPath string) []string {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var out []string
	for _, f := range zr.File {
		out = append(out, f.Name)
	}
	slices.Sort(out)
	return out
}

func readPackZipEntry(t *testing.T, zipPath, entryName string) string {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == entryName {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			b, err := io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatalf("entry %q not found in %s", entryName, zipPath)
	return ""
}

func TestTransferPackFIFOSkippedAndRejectedWithoutBlocking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on Windows")
	}
	packBase := t.TempDir()
	root := t.TempDir()

	// 1. A static FIFO inside a packed directory is skipped without blocking.
	proj := filepath.Join(root, "pipedir")
	writePackTestFile(t, filepath.Join(proj, "ok.txt"), "ok")
	fifo := filepath.Join(proj, "named.pipe")
	makePackTestFIFO(t, fifo)

	var p *proto.FilePack
	var err error
	runPackWithoutBlocking(t, "PackDir with static FIFO", func() {
		p, err = PackDir(context.Background(), packBase, proj, proj, "pipedir", "pipedir", 100, 1024, nil, nil)
	})
	if err != nil {
		t.Fatalf("PackDir with static FIFO: %v", err)
	}
	if p.Files != 1 || p.Bytes != 2 || p.Skipped != 1 || !slices.Contains(p.SkippedNames, "named.pipe") {
		t.Fatalf("unexpected pack summary: %+v", p)
	}
	names := packTestZipEntries(t, p.Path)
	if slices.Contains(names, "pipedir/named.pipe") {
		t.Fatalf("FIFO was included in zip: %v", names)
	}
	if !slices.Contains(names, "pipedir/ok.txt") {
		t.Fatalf("ok.txt missing from zip: %v", names)
	}

	// 2. A regular file swapped for a FIFO between Lstat and OpenNoBlock in PackDir is skipped without blocking.
	swapDir := filepath.Join(root, "swapfifo")
	writePackTestFile(t, filepath.Join(swapDir, "ok.txt"), "ok")
	swapPath := filepath.Join(swapDir, "swap.txt")
	writePackTestFile(t, swapPath, "before")

	var p2 *proto.FilePack
	runPackWithoutBlocking(t, "PackDir with TOCTOU FIFO swap", func() {
		p2, err = packDirWithLimits(context.Background(), packBase, swapDir, swapDir, "swapfifo", "swapfifo", 100, 1024, nil, nil, packDirHooks{
			beforeOpen: func(path string) {
				if path != swapPath {
					return
				}
				_ = os.Remove(path)
				_ = exec.Command("mkfifo", path).Run()
			},
		})
	})
	if err != nil {
		t.Fatalf("PackDir with TOCTOU FIFO swap: %v", err)
	}
	if p2.Files != 1 || p2.Bytes != 2 || p2.Skipped != 1 || !slices.Contains(p2.SkippedNames, "swap.txt") {
		t.Fatalf("unexpected TOCTOU FIFO pack summary: %+v", p2)
	}
	names2 := packTestZipEntries(t, p2.Path)
	if slices.Contains(names2, "swapfifo/swap.txt") {
		t.Fatalf("swapped FIFO was included in zip: %v", names2)
	}

	// 3. PackFile rejects a target swapped for a FIFO after Lstat without blocking.
	regInfo, statErr := os.Lstat(filepath.Join(proj, "ok.txt"))
	if statErr != nil {
		t.Fatal(statErr)
	}
	runPackWithoutBlocking(t, "PackFile with TOCTOU FIFO swap", func() {
		_, err = PackFile(context.Background(), fifo, fifo, regInfo, nil)
	})
	if !errors.Is(err, localpath.ErrFileChanged) {
		t.Fatalf("PackFile on FIFO swap = %v, want ErrFileChanged", err)
	}
}

func TestTransferPackSymlinkNotFollowedOnTOCTOU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	packBase := t.TempDir()
	root := t.TempDir()

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	writePackTestFile(t, outsideFile, "outside-secret-payload")

	// 1. A regular file swapped for a symlink between Lstat and OpenNoBlock in PackDir is skipped.
	proj := filepath.Join(root, "swaplink")
	writePackTestFile(t, filepath.Join(proj, "ok.txt"), "ok")
	swapPath := filepath.Join(proj, "swap.txt")
	writePackTestFile(t, swapPath, "original")

	p, err := packDirWithLimits(context.Background(), packBase, proj, proj, "swaplink", "swaplink", 100, 1024, nil, nil, packDirHooks{
		beforeOpen: func(path string) {
			if path != swapPath {
				return
			}
			_ = os.Remove(path)
			_ = os.Symlink(outsideFile, path)
		},
	})
	if err != nil {
		t.Fatalf("PackDir with TOCTOU symlink swap: %v", err)
	}
	if p.Files != 1 || p.Bytes != 2 || p.Skipped != 1 || !slices.Contains(p.SkippedNames, "swap.txt") {
		t.Fatalf("unexpected TOCTOU symlink pack summary: %+v", p)
	}
	names := packTestZipEntries(t, p.Path)
	if slices.Contains(names, "swaplink/swap.txt") {
		t.Fatalf("swapped symlink was included in zip: %v", names)
	}
	zipRaw, err := os.ReadFile(p.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(zipRaw, []byte("outside-secret-payload")) {
		t.Fatal("outside symlink target content leaked into zip")
	}

	// 2. PackFile refuses a symlink swapped in after Lstat without opening the target.
	regInfo, err := os.Lstat(filepath.Join(proj, "ok.txt"))
	if err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(proj, "direct-link.txt")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := PackFile(context.Background(), linkPath, linkPath, regInfo, nil); err == nil {
		t.Fatal("PackFile followed a symlink swapped in after Lstat")
	}
}

func TestTransferPackBoundedCopyEnforcesMaxBytes(t *testing.T) {
	packBase := t.TempDir()
	root := t.TempDir()

	// 1. Static cumulative size over maxBytes returns CodeTooLarge and cleans up temp zip dir.
	dirStatic := filepath.Join(root, "cap-static")
	writePackTestFile(t, filepath.Join(dirStatic, "a.txt"), "123456")
	writePackTestFile(t, filepath.Join(dirStatic, "b.txt"), "abcdef")
	if _, err := packDirWithLimits(context.Background(), packBase, dirStatic, dirStatic, "cap-static", "cap-static", 10, 10, nil, nil, packDirHooks{}); packTestRPCCode(err) != proto.CodeTooLarge {
		t.Fatalf("static over-limit PackDir = %v, want CodeTooLarge", err)
	}
	if ents, _ := os.ReadDir(packBase); len(ents) != 0 {
		t.Fatalf("failed PackDir leaked temp dirs: %v", ents)
	}

	// 2. A file that grows past remaining after f.Stat() is stopped by LimitReader with CodeTooLarge.
	dirGrowOver := filepath.Join(root, "cap-grow-over")
	growOverPath := filepath.Join(dirGrowOver, "grow.txt")
	writePackTestFile(t, growOverPath, "1234")
	if _, err := packDirWithLimits(context.Background(), packBase, dirGrowOver, dirGrowOver, "cap-grow-over", "cap-grow-over", 10, 10, nil, nil, packDirHooks{
		afterStat: func(path string) {
			if path == growOverPath {
				appendPackFileBytes(t, path, "5678901234567890")
			}
		},
	}); packTestRPCCode(err) != proto.CodeTooLarge {
		t.Fatalf("growing file over limit = %v, want CodeTooLarge", err)
	}
	if ents, _ := os.ReadDir(packBase); len(ents) != 0 {
		t.Fatalf("growing over-limit PackDir leaked temp dirs: %v", ents)
	}

	// 3. A file that grows within remaining updates pack.Bytes to actual copied bytes and produces a valid zip.
	dirGrowFit := filepath.Join(root, "cap-grow-fit")
	growFitPath := filepath.Join(dirGrowFit, "grow.txt")
	writePackTestFile(t, growFitPath, "1234")
	p, err := packDirWithLimits(context.Background(), packBase, dirGrowFit, dirGrowFit, "cap-grow-fit", "cap-grow-fit", 10, 10, nil, nil, packDirHooks{
		afterStat: func(path string) {
			if path == growFitPath {
				appendPackFileBytes(t, path, "5678")
			}
		},
	})
	if err != nil {
		t.Fatalf("growing file within limit: %v", err)
	}
	if p.Files != 1 || p.Bytes != 8 {
		t.Fatalf("pack.Files=%d pack.Bytes=%d, want 1 and 8", p.Files, p.Bytes)
	}
	if got := readPackZipEntry(t, p.Path, "cap-grow-fit/grow.txt"); got != "12345678" {
		t.Fatalf("zip entry content = %q, want %q", got, "12345678")
	}
	zipData, err := os.ReadFile(p.Path)
	if err != nil {
		t.Fatal(err)
	}
	if packTestSHA(zipData) != p.SHA256 || int64(len(zipData)) != p.Size {
		t.Fatal("zip SHA-256 or size mismatch")
	}

	// 4. PackFile bounds io.Copy against maxBytes when a file grows past the limit while reading.
	singleOver := filepath.Join(root, "single-over.txt")
	writePackTestFile(t, singleOver, "1234")
	overInfo, err := os.Lstat(singleOver)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := packFileWithLimit(context.Background(), singleOver, singleOver, overInfo, 8, nil, func(path string) {
		appendPackFileBytes(t, path, "567890")
	}); packTestRPCCode(err) != proto.CodeTooLarge {
		t.Fatalf("PackFile growing over limit = %v, want CodeTooLarge", err)
	}

	// 5. PackFile rejects a file that grows within the limit as ErrFileChanged.
	singleChanged := filepath.Join(root, "single-changed.txt")
	writePackTestFile(t, singleChanged, "1234")
	changedInfo, err := os.Lstat(singleChanged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := packFileWithLimit(context.Background(), singleChanged, singleChanged, changedInfo, 16, nil, func(path string) {
		appendPackFileBytes(t, path, "56")
	}); !errors.Is(err, localpath.ErrFileChanged) {
		t.Fatalf("PackFile growing within limit = %v, want ErrFileChanged", err)
	}
}
