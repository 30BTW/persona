package local

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// thumbTestHost is a real-filesystem FilesHost for owner thumbnail tests.
type thumbTestHost struct{ knowledgeTestHost }

func (h thumbTestHost) RealPath(p string) (string, error) {
	if strings.HasPrefix(p, "~") {
		p = filepath.Join(h.home, strings.TrimPrefix(p, "~"))
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, nil
	}
	return filepath.Abs(p)
}

func (h thumbTestHost) StatSafe(p string) (string, os.FileInfo, error) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		real = p
	}
	st, err := os.Stat(real)
	return real, st, err
}

func (h thumbTestHost) FileRevision(st os.FileInfo) string {
	return st.ModTime().UTC().Format(time.RFC3339Nano) + ":" + strconv.FormatInt(st.Size(), 10)
}

func (h thumbTestHost) FileMime(path string, head []byte) string {
	if bytes.Contains(head, []byte("<svg")) {
		return "image/svg+xml"
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".tiff", ".tif":
		return "image/tiff"
	case ".pdf":
		return "application/pdf"
	}
	return ""
}

func (h thumbTestHost) ReadHead(f *os.File) []byte {
	b := make([]byte, 512)
	n, _ := f.ReadAt(b, 0)
	return b[:n]
}

func (h thumbTestHost) InsideVisible(string, []string) bool { return true }

func writeThumbImage(t *testing.T, path string, w, h int, opaque bool) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if !opaque && x < w/2 {
				a = 0
			}
			img.Set(x, y, color.NRGBA{uint8(x), uint8(y), 90, a})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestThumbnailOfAnImageFitsTheSize(t *testing.T) {
	dir := t.TempDir()
	files := NewFiles(thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}})
	writeThumbImage(t, filepath.Join(dir, "wide.png"), 800, 200, true)
	writeThumbImage(t, filepath.Join(dir, "clear.png"), 100, 300, false)
	th, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: "~/wide.png", Size: 128})
	if err != nil || th.Mime != "image/jpeg" || th.ETag == "" {
		t.Fatalf("%+v, %v", th, err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(th.Data))
	if err != nil || cfg.Width != 128 || cfg.Height != 32 {
		t.Fatalf("%dx%d, %v", cfg.Width, cfg.Height, err)
	}
	again, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: "wide.png", Cwd: dir, Size: 128, ETag: th.ETag})
	if err != nil || !again.NotModified || len(again.Data) != 0 {
		t.Fatalf("revalidate = %+v, %v", again, err)
	}
	th, err = files.FileThumb(context.Background(), proto.FileThumbRequest{Path: "~/clear.png", Size: 5000})
	if err != nil || th.Mime != "image/png" {
		t.Fatalf("%+v, %v", th, err)
	}
	if cfg, _ := png.DecodeConfig(bytes.NewReader(th.Data)); cfg.Width != 100 || cfg.Height != 300 {
		t.Fatalf("%dx%d", cfg.Width, cfg.Height)
	}
	time.Sleep(10 * time.Millisecond) // sleep-ok: mtime resolution for the changed-file ETag
	writeThumbImage(t, filepath.Join(dir, "wide.png"), 400, 400, true)
	th2, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: "~/wide.png", Size: 128})
	if err != nil || th2.ETag == again.ETag {
		t.Fatalf("changed file kept its thumbnail: %+v, %v", th2, err)
	}
}

func TestThumbnailOfAnSVG(t *testing.T) {
	dir := t.TempDir()
	files := NewFiles(thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}})
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 100"><rect width="200" height="100" fill="#3a6"/></svg>`
	os.WriteFile(filepath.Join(dir, "logo.svg"), []byte(svg), 0600)
	th, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: "~/logo.svg", Size: 64})
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(th.Data))
	if err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 32 {
		t.Fatalf("%v, %v", img.Bounds(), err)
	}
	if _, _, _, a := img.At(32, 16).RGBA(); a == 0 {
		t.Fatal("svg drew nothing")
	}
}

func TestThumbnailRefusals(t *testing.T) {
	dir := t.TempDir()
	files := NewFiles(thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}})
	os.WriteFile(filepath.Join(dir, "x.bin"), []byte{0, 1, 2, 3}, 0600)
	os.WriteFile(filepath.Join(dir, "broken.png"), []byte("not a png"), 0600)
	for _, p := range []string{"~/x.bin", "~/broken.png"} {
		if runtime.GOOS == "darwin" {
			break
		}
		_, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: p})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeNoThumbnail {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if _, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: dir}); err == nil {
		t.Fatal("a directory got a thumbnail")
	}
}

func TestAHungThumbnailToolIsSkippedForAWhile(t *testing.T) {
	dir := t.TempDir()
	files := NewFiles(thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}})
	tool := "pdftoppm"
	if runtime.GOOS == "darwin" {
		tool = "qlmanage"
	}
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0700)
	os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0700)
	t.Setenv("PATH", bin)
	var calls atomic.Int32
	defer func(f func(*exec.Cmd) error) { runCmd = f }(runCmd)
	run := runCmd
	runCmd = func(cmd *exec.Cmd) error { calls.Add(1); return run(cmd) }
	defer func(d time.Duration) { toolTimeout = d }(toolTimeout)
	toolTimeout = 800 * time.Millisecond
	t.Cleanup(func() { resetToolBlock() })
	os.WriteFile(filepath.Join(dir, "a.pdf"), []byte("%PDF-1.4\n"), 0600)
	os.WriteFile(filepath.Join(dir, "b.pdf"), []byte("%PDF-1.4\nb"), 0600)
	start := time.Now()
	for _, p := range []string{"~/a.pdf", "~/b.pdf"} {
		var re *rpc.Error
		if _, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: p}); !errors.As(err, &re) || re.Code != proto.CodeNoThumbnail {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("tool ran %d times, want once and then skipped", c)
	}
}
