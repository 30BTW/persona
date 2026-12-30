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

func TestThumbnailOfAnSVGSingleArgScale(t *testing.T) {
	dir := t.TempDir()
	files := NewFiles(thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}, thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}})

	render := func(t *testing.T, name, svg string, size int) (*proto.FileThumb, image.Image) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(svg), 0o600); err != nil {
			t.Fatal(err)
		}
		th, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: p, Size: size})
		if err != nil {
			t.Fatalf("%s: FileThumb: %v", name, err)
		}
		img, _, err := image.Decode(bytes.NewReader(th.Data))
		if err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		return th, img
	}

	assertOpaqueBlue := func(t *testing.T, img image.Image, x, y int) {
		t.Helper()
		r, _, b, a := img.At(x, y).RGBA()
		if a == 0 || b <= r {
			t.Fatalf("pixel (%d,%d) = rgba(%d,_,%d,%d), want opaque blue", x, y, r, b, a)
		}
	}
	assertTransparent := func(t *testing.T, img image.Image, x, y int) {
		t.Helper()
		if _, _, _, a := img.At(x, y).RGBA(); a != 0 {
			t.Fatalf("pixel (%d,%d) alpha = %d, want transparent", x, y, a)
		}
	}

	// Centered single-arg scale (common Figma/SVGO output): 100x100 rect scaled by 0.5 around (50,50) occupies [25..75]x[25..75].
	for _, tc := range []struct {
		name string
		svg  string
	}{
		{
			name: "centered-decimal",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="translate(50, 50) scale(0.5) translate(-50, -50)"><rect width="100" height="100" fill="#2266cc"/></g></svg>`,
		},
		{
			name: "leading-dot-chained",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="translate(50,50)scale(.5)translate(-50,-50)"><rect width="100" height="100" fill="#2266cc"/></g></svg>`,
		},
		{
			name: "scientific-uppercase",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="translate(50, 50) SCALE( +5E-1 ) rotate(0) translate(-50, -50)"><rect width="100" height="100" fill="#2266cc"/></g></svg>`,
		},
		{
			name: "inline-style",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g style="transform: translate(50, 50) scale(0.5) translate(-50, -50); opacity: 1"><rect width="100" height="100" fill="#2266cc"/></g></svg>`,
		},
		{
			name: "defs-style-class",
			svg:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><defs><style>.box { transform: translate(50, 50) scale(0.5) translate(-50, -50); }</style></defs><g class="box"><rect width="100" height="100" fill="#2266cc"/></g></svg>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, img := render(t, tc.name+".svg", tc.svg, 100)
			// Verify vertical extent across [25..75] (not collapsed to a zero-height horizontal line at y=50).
			assertOpaqueBlue(t, img, 50, 35)
			assertOpaqueBlue(t, img, 50, 50)
			assertOpaqueBlue(t, img, 50, 65)
			// Verify scaling was actually applied outside [25..75].
			assertTransparent(t, img, 10, 10)
			assertTransparent(t, img, 90, 90)
		})
	}

	t.Run("negative-single-arg-scale", func(t *testing.T) {
		// translate(100,100) scale(-0.5) maps [0..100]x[0..100] onto [50..100]x[50..100].
		svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="translate(100, 100) scale(-0.5)"><rect width="100" height="100" fill="#2266cc"/></g></svg>`
		_, img := render(t, "negative.svg", svg, 100)
		assertOpaqueBlue(t, img, 75, 65)
		assertOpaqueBlue(t, img, 75, 85)
		assertTransparent(t, img, 25, 25)
	})

	t.Run("two-arg-anisotropic-scale-preserved", func(t *testing.T) {
		// scale(0.8, 0.2) maps [0..100]x[0..100] onto [0..80]x[0..20].
		svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="scale(0.8, 0.2)"><rect width="100" height="100" fill="#2266cc"/></g></svg>`
		_, img := render(t, "two-arg.svg", svg, 100)
		assertOpaqueBlue(t, img, 60, 10)
		assertTransparent(t, img, 60, 50)
	})

	t.Run("gradient-transform-single-arg-scale", func(t *testing.T) {
		svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><defs><linearGradient id="g" x1="0" y1="0" x2="0" y2="1" gradientTransform="scale(0.5)"><stop offset="0" stop-color="#ff0000"/><stop offset="1" stop-color="#0000ff"/></linearGradient></defs><rect width="100" height="100" fill="url(#g)"/></svg>`
		_, img := render(t, "grad.svg", svg, 100)
		rTop, _, bTop, aTop := img.At(50, 2).RGBA()
		rBot, _, bBot, aBot := img.At(50, 75).RGBA()
		if aTop == 0 || rTop <= bTop {
			t.Fatalf("top pixel = rgba(%d,_,%d,%d), want red-dominant", rTop, bTop, aTop)
		}
		if aBot == 0 || bBot <= rBot {
			t.Fatalf("bottom pixel = rgba(%d,_,%d,%d), want blue-dominant", rBot, bBot, aBot)
		}
	})

	t.Run("v2-etag-invalidated-for-svg", func(t *testing.T) {
		p := filepath.Join(dir, "etag-svg.svg")
		svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="translate(50, 50) scale(0.5) translate(-50, -50)"><rect width="100" height="100" fill="#2266cc"/></g></svg>`
		if err := os.WriteFile(p, []byte(svg), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		host := thumbTestHost{knowledgeTestHost: knowledgeTestHost{home: dir}}
		oldV2ETag := "v2-" + host.FileRevision(st) + "-100"
		th, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: p, Size: 100, ETag: oldV2ETag})
		if err != nil {
			t.Fatal(err)
		}
		if th.NotModified || th.ETag == "" || th.ETag == oldV2ETag {
			t.Fatalf("stale v2 ETag was not invalidated: %+v", th)
		}
		again, err := files.FileThumb(context.Background(), proto.FileThumbRequest{Path: p, Size: 100, ETag: th.ETag})
		if err != nil || !again.NotModified || len(again.Data) != 0 {
			t.Fatalf("current ETag revalidation = %+v, %v", again, err)
		}
	})

	t.Run("malformed-svg-degrades-gracefully", func(t *testing.T) {
		p := filepath.Join(dir, "truncated.svg")
		if err := os.WriteFile(p, []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><g transform="scale(0.5`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := svgThumb(p, 64); err == nil {
			t.Fatal("truncated SVG unexpectedly succeeded")
		}
	})
}

func TestNormalizeSVGSingleArgScale(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "decimal",
			in:   `<svg><g transform="scale(0.92)"/></svg>`,
			want: `<svg><g transform="scale(0.92, 0.92)"/></svg>`,
		},
		{
			name: "integer",
			in:   `<svg><g transform="scale(2)"/></svg>`,
			want: `<svg><g transform="scale(2, 2)"/></svg>`,
		},
		{
			name: "negative",
			in:   `<svg><g transform="scale(-0.5)"/></svg>`,
			want: `<svg><g transform="scale(-0.5, -0.5)"/></svg>`,
		},
		{
			name: "explicit-positive",
			in:   `<svg><g transform="scale(+0.5)"/></svg>`,
			want: `<svg><g transform="scale(0.5, 0.5)"/></svg>`,
		},
		{
			name: "leading-dot-variants",
			in:   `<svg><g transform="scale(.5) scale(-.5) scale(+.5)"/></svg>`,
			want: `<svg><g transform="scale(.5, .5) scale(-.5, -.5) scale(.5, .5)"/></svg>`,
		},
		{
			name: "trailing-dot",
			in:   `<svg><g transform="scale(2.)"/></svg>`,
			want: `<svg><g transform="scale(2., 2.)"/></svg>`,
		},
		{
			name: "scientific-notation",
			in:   `<svg><g transform="scale(1e-1) scale(1E-1) scale(1e+1) scale(-2.5E-2)"/></svg>`,
			want: `<svg><g transform="scale(1e-1, 1e-1) scale(1e-1, 1e-1) scale(1e1, 1e1) scale(-2.5e-2, -2.5e-2)"/></svg>`,
		},
		{
			name: "whitespace-and-case",
			in:   `<svg><g TRANSFORM="  SCALE (  0.75  )  "/></svg>`,
			want: `<svg><g TRANSFORM="  SCALE (0.75, 0.75)  "/></svg>`,
		},
		{
			name: "chained-transforms",
			in:   `<svg><g transform="translate(10, 20) scale(0.92) rotate(10)"/></svg>`,
			want: `<svg><g transform="translate(10, 20) scale(0.92, 0.92) rotate(10)"/></svg>`,
		},
		{
			name: "compact-chained-transforms",
			in:   `<svg><g transform="translate(10,20)scale(0.92)translate(-10,-20)"/></svg>`,
			want: `<svg><g transform="translate(10,20)scale(0.92, 0.92)translate(-10,-20)"/></svg>`,
		},
		{
			name: "comma-chained-transforms",
			in:   `<svg><g transform="translate(10,20),scale(0.5),rotate(5)"/></svg>`,
			want: `<svg><g transform="translate(10,20),scale(0.5, 0.5),rotate(5)"/></svg>`,
		},
		{
			name: "single-quoted-attribute",
			in:   `<svg><g transform='scale(0.5)'/></svg>`,
			want: `<svg><g transform='scale(0.5, 0.5)'/></svg>`,
		},
		{
			name: "gradient-transform",
			in:   `<svg><defs><linearGradient id="g" gradientTransform="translate(1,2) scale(.5)"/></defs></svg>`,
			want: `<svg><defs><linearGradient id="g" gradientTransform="translate(1,2) scale(.5, .5)"/></defs></svg>`,
		},
		{
			name: "inline-style-transform-only",
			in:   `<svg><g style="fill:#000; transform: translate(1,2) scale(0.5); content: 'scale(0.5)'"/></svg>`,
			want: `<svg><g style="fill:#000; transform: translate(1,2) scale(0.5, 0.5); content: 'scale(0.5)'"/></svg>`,
		},
		{
			name: "defs-style-element",
			in:   `<svg><defs><style>.a { fill: red; transform: scale(0.5); }</style></defs></svg>`,
			want: `<svg><defs><style>.a { fill: red; transform: scale(0.5, 0.5); }</style></defs></svg>`,
		},
		{
			name: "gt-inside-earlier-quoted-attr",
			in:   `<svg><g data-expr="a>b" transform="scale(0.5)"/></svg>`,
			want: `<svg><g data-expr="a>b" transform="scale(0.5, 0.5)"/></svg>`,
		},
		{
			name: "mixed-two-arg-and-single-arg",
			in:   `<svg><g transform="scale(0.5, 1) scale(0.25)"/></svg>`,
			want: `<svg><g transform="scale(0.5, 1) scale(0.25, 0.25)"/></svg>`,
		},
		{
			name: "two-arg-comma-untouched",
			in:   `<svg><g transform="scale(0.5, 0.8)"/></svg>`,
			want: `<svg><g transform="scale(0.5, 0.8)"/></svg>`,
		},
		{
			name: "two-arg-space-untouched",
			in:   `<svg><g transform="scale(0.5 0.8)"/></svg>`,
			want: `<svg><g transform="scale(0.5 0.8)"/></svg>`,
		},
		{
			name: "two-arg-compact-sign-untouched",
			in:   `<svg><g transform="scale(1-2) scale(1+2) scale(.5.5)"/></svg>`,
			want: `<svg><g transform="scale(1-2) scale(1+2) scale(.5.5)"/></svg>`,
		},
		{
			name: "invalid-and-other-functions-untouched",
			in:   `<svg><g transform="scale() scale( ) scale(.) scale(1e) scale(1e-) scale(50%) scaleX(0.5) scaleY(0.5) grayscale(0.5) my-scale(0.5) my_scale(0.5) url(scale(0.5))"/></svg>`,
			want: `<svg><g transform="scale() scale( ) scale(.) scale(1e) scale(1e-) scale(50%) scaleX(0.5) scaleY(0.5) grayscale(0.5) my-scale(0.5) my_scale(0.5) url(scale(0.5))"/></svg>`,
		},
		{
			name: "utf8-bom-and-xml-decl-preserved",
			in:   "\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<svg><g transform=\"scale(0.5)\"/></svg>",
			want: "\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<svg><g transform=\"scale(0.5, 0.5)\"/></svg>",
		},
		{
			name: "text-comment-cdata-pi-doctype-untouched",
			in: `<?xml version="1.0"?>` +
				`<?pi transform="scale(0.5)"?>` +
				`<!DOCTYPE svg [ <!ENTITY x '<g transform="scale(0.5)"/>'> ]>` +
				`<svg>` +
				`<!-- <g transform="scale(0.5)"/> -->` +
				`<text x="0" y="10">transform="scale(0.5)"</text>` +
				`<desc><![CDATA[<g transform="scale(0.5)"/>]]></desc>` +
				`<style><![CDATA[.a { transform: scale(0.5); }]]></style>` +
				`</svg>`,
			want: `<?xml version="1.0"?>` +
				`<?pi transform="scale(0.5)"?>` +
				`<!DOCTYPE svg [ <!ENTITY x '<g transform="scale(0.5)"/>'> ]>` +
				`<svg>` +
				`<!-- <g transform="scale(0.5)"/> -->` +
				`<text x="0" y="10">transform="scale(0.5)"</text>` +
				`<desc><![CDATA[<g transform="scale(0.5)"/>]]></desc>` +
				`<style><![CDATA[.a { transform: scale(0.5); }]]></style>` +
				`</svg>`,
		},
		{
			name: "non-transform-attributes-untouched",
			in:   `<svg><g id="scale(0.5)" data-transform="scale(0.5)" custom:transform="scale(0.5)" title='transform="scale(0.5)"' style="--transform: scale(0.5); fill: red"/></svg>`,
			want: `<svg><g id="scale(0.5)" data-transform="scale(0.5)" custom:transform="scale(0.5)" title='transform="scale(0.5)"' style="--transform: scale(0.5); fill: red"/></svg>`,
		},
		{
			name: "malformed-unclosed-constructs-no-panic",
			in:   `<svg><g transform="scale(0.5`,
			want: `<svg><g transform="scale(0.5`,
		},
		{
			name: "malformed-unclosed-comment-cdata-doctype",
			in:   `<!-- transform="scale(0.5)"`,
			want: `<!-- transform="scale(0.5)"`,
		},
		{
			name: "malformed-stray-lt-and-bare-attrs",
			in:   `<svg><text>1 < 2 scale(0.5)</text><g hidden ="x" foo=bar transform="scale(0.5)"/></svg>`,
			want: `<svg><text>1 < 2 scale(0.5)</text><g hidden ="x" foo=bar transform="scale(0.5, 0.5)"/></svg>`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(normalizeSVGSingleArgScale([]byte(tc.in)))
			if got != tc.want {
				t.Fatalf("normalizeSVGSingleArgScale:\n got: %s\nwant: %s", got, tc.want)
			}
		})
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
