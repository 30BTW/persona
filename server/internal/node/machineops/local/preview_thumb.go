package local

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders for image.Decode
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/nwverse/persona/server/internal/imageorient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	thumbMaxSource = 64 << 20  // bigger images are not decoded here (a system tool may still draw them)
	thumbMaxPixels = 100 << 20 // decoded size bound: width × height
	thumbMaxSVG    = 4 << 20
	ThumbTimeout   = 25 * time.Second // the hub waits 30
	thumbCacheSize = 128
	// Bump when processing changes so clients revalidate thumbnails drawn by an older node.
	thumbProcessingVersion = "v3"
)

// thumbs keeps the last thumbnails drawn: a file list asks for the same ones each time it scrolls past them.
type thumbs struct {
	mu    sync.Mutex
	order []string
	byKey map[string]*proto.FileThumb
}

var thumbCache = &thumbs{byKey: map[string]*proto.FileThumb{}}

func (c *thumbs) get(key string) *proto.FileThumb {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byKey[key]
}

func (c *thumbs) put(key string, t *proto.FileThumb) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.byKey[key]; ok {
		return
	}
	if len(c.order) >= thumbCacheSize {
		delete(c.byKey, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, key)
	c.byKey[key] = t
}

// fileThumb draws a file's thumbnail: images decoded here, anything else by the system's tools (Quick Look on a
// Mac: PDF, Office, iWork, HEIC, video; pdftoppm / ffmpeg elsewhere when installed). One version of a file at one
// size is drawn once (thumbCache) and named by its ETag.
func (fs *Files) FileThumb(ctx context.Context, p proto.FileThumbRequest) (*proto.FileThumb, error) {
	size := p.Size
	if size == 0 {
		size = proto.ThumbDefault
	}
	size = max(proto.ThumbMin, min(size, proto.ThumbMax))
	path, f, st, err := fs.OpenRegular(p.Path, p.Cwd)
	if err != nil {
		return nil, err
	}
	head := fs.meta.ReadHead(f)
	f.Close()
	etag := fmt.Sprintf("%s-%s-%d", thumbProcessingVersion, fs.meta.FileRevision(st), size)
	if p.ETag == etag {
		return &proto.FileThumb{ETag: etag, NotModified: true}, nil
	}
	key := path + "\x00" + etag
	if t := thumbCache.get(key); t != nil {
		return t, nil
	}
	ctx, cancel := context.WithTimeout(ctx, ThumbTimeout)
	defer cancel()
	m := fs.meta.FileMime(path, head)
	var t *proto.FileThumb
	switch {
	case m == "image/svg+xml" && st.Size() <= thumbMaxSVG:
		t, _ = svgThumb(path, size)
	case strings.HasPrefix(m, "image/") && st.Size() <= thumbMaxSource:
		t, _ = decodeThumb(path, size)
	}
	if t == nil {
		t = toolThumb(ctx, path, m, size)
	}
	if t == nil {
		return nil, &rpc.Error{Code: proto.CodeNoThumbnail, Message: "no thumbnail for " + filepath.Base(path)}
	}
	t.ETag = etag
	thumbCache.put(key, t)
	return t, nil
}

// decodeThumb scales an image Go can decode (PNG, JPEG, GIF, WebP, BMP, TIFF) to fit size.
// decodeThumb draws a thumbnail through the cache and system tools.
func decodeThumb(path string, size int) (*proto.FileThumb, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	_, format, err := thumbImageConfig(f)
	if err != nil {
		return nil, err
	}
	return decodeRasterThumb(f, format, size)
}

func thumbImageConfig(src io.ReadSeeker) (image.Config, string, error) {
	cfg, format, err := image.DecodeConfig(src)
	if err != nil {
		return cfg, "", err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > thumbMaxPixels/cfg.Height {
		return cfg, "", fmt.Errorf("image is %d×%d", cfg.Width, cfg.Height)
	}
	_, err = src.Seek(0, io.SeekStart)
	return cfg, format, err
}

func decodeRasterThumb(r io.ReadSeeker, format string, size int) (*proto.FileThumb, error) {
	orientation := 1
	if format == "jpeg" {
		orientation = jpegThumbOrientation(r)
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	src, _, err := image.Decode(r)
	if err != nil {
		return nil, err
	}
	if orientation >= 2 && orientation <= 8 {
		src = orientedThumb{Image: src, Orientation: orientation}
	}
	return encodeThumb(src, size)
}

// svgThumb draws an SVG (no scripts, no external references: oksvg only paints shapes) into size × size, keeping
// its aspect ratio from the viewBox.
func svgThumb(path string, size int) (t *proto.FileThumb, err error) {
	defer func() {
		if r := recover(); r != nil {
			t, err = nil, fmt.Errorf("svg: %v", r)
		}
	}()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	icon, err := oksvg.ReadIconStream(bytes.NewReader(normalizeSVGSingleArgScale(data)), oksvg.IgnoreErrorMode)
	if err != nil {
		return nil, err
	}
	w, h := size, size
	if vw, vh := icon.ViewBox.W, icon.ViewBox.H; vw > 0 && vh > 0 {
		if vw >= vh {
			h = max(1, int(float64(size)*vh/vw))
		} else {
			w = max(1, int(float64(size)*vw/vh))
		}
	}
	icon.SetTarget(0, 0, float64(w), float64(h))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	icon.Draw(rasterx.NewDasher(w, h, rasterx.NewScannerGV(w, h, img, img.Bounds())), 1)
	return encodeThumb(img, size)
}

// encodeThumb fits img into size × size (never enlarging): JPEG when it is opaque, PNG to keep transparency.
func encodeThumb(img image.Image, size int) (*proto.FileThumb, error) {
	o, ok := img.(interface{ Opaque() bool })
	opaque := ok && o.Opaque() // of the source: scaling may leave an edge pixel a hair short of opaque
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > size || h > size {
		if w >= h {
			w, h = size, max(1, h*size/b.Dx())
		} else {
			w, h = max(1, w*size/b.Dy()), size
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if opaque {
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
			return nil, err
		}
		return &proto.FileThumb{Mime: "image/jpeg", Data: buf.Bytes()}, nil
	}
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return &proto.FileThumb{Mime: "image/png", Data: buf.Bytes()}, nil
}

// tools runs one system tool at a time (a file list asks for dozens of thumbnails at once), and after one timed out
// (Quick Look hangs while the Mac is locked) skips them for toolBackoff rather than making every request wait.
var tools = struct {
	sem          chan struct{}
	mu           sync.Mutex
	blockedUntil time.Time
}{sem: make(chan struct{}, 1)}

const toolBackoff = 5 * time.Minute

var toolTimeout = 12 * time.Second // a var for tests

var runCmd = func(cmd *exec.Cmd) error { return cmd.Run() }

// toolThumb asks the system to draw the file into a temporary folder: Quick Look on a Mac, else pdftoppm for a
// PDF and ffmpeg for a video when the machine has them. The picture it leaves is scaled again to size.
func toolThumb(ctx context.Context, path, mime string, size int) *proto.FileThumb {
	select {
	case tools.sem <- struct{}{}:
		defer func() { <-tools.sem }()
	case <-ctx.Done():
		return nil
	}
	tools.mu.Lock()
	blocked := time.Now().Before(tools.blockedUntil)
	tools.mu.Unlock()
	if blocked {
		return nil
	}
	dir, err := os.MkdirTemp("", "persona-thumb-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	out := ""
	switch {
	case runtime.GOOS == "darwin":
		if runTool(ctx, "qlmanage", "-t", "-s", fmt.Sprint(size), "-o", dir, path) {
			out = filepath.Join(dir, filepath.Base(path)+".png")
		}
	case mime == "application/pdf":
		if runTool(ctx, "pdftoppm", "-png", "-singlefile", "-f", "1", "-l", "1", "-scale-to", fmt.Sprint(size), path, filepath.Join(dir, "page")) {
			out = filepath.Join(dir, "page.png")
		}
	case strings.HasPrefix(mime, "video/"):
		if runTool(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-ss", "1", "-i", path, "-frames:v", "1",
			"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", size, size), filepath.Join(dir, "frame.png")) {
			out = filepath.Join(dir, "frame.png")
		}
	}
	if out == "" {
		return nil
	}
	t, err := decodeThumb(out, size)
	if err != nil {
		return nil
	}
	return t
}

// runTool runs a system tool if the machine has it; true when it succeeded.
func runTool(ctx context.Context, name string, args ...string) bool {
	bin, err := exec.LookPath(name)
	if err != nil {
		return false
	}
	tctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, bin, args...)
	cmd.WaitDelay = time.Second
	err = runCmd(cmd)
	if ctx.Err() == nil && errors.Is(tctx.Err(), context.DeadlineExceeded) { // the tool hung, not the request gone
		tools.mu.Lock()
		tools.blockedUntil = time.Now().Add(toolBackoff)
		tools.mu.Unlock()
	}
	return err == nil
}

// JPEGThumbOrientation reads headers only, within the thumbnail source-size bound. Bad metadata means identity.
func jpegThumbOrientation(src io.Reader) int { return imageorient.JPEG(src, thumbMaxSource) }

// orientedThumb presents display coordinates to the scaler without allocating another full-size image.
type orientedThumb = imageorient.Image

// Bound concurrent full-image decodes on the node, even when a chat opens many previews at once.
var sessionPreviewSlot = make(chan struct{}, 2)

// PreviewSessionImageBounded decodes and resizes a session image behind the shared preview decode slot,
// honoring ctx while waiting for a slot.
func PreviewSessionImageBounded(ctx context.Context, result any, size int) (*proto.Image, error) {
	var source proto.Image
	switch img := result.(type) {
	case *proto.Image:
		if img == nil {
			return nil, errors.New("missing session image")
		}
		source = *img
	case json.RawMessage:
		if err := json.Unmarshal(img, &source); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("invalid session image")
	}
	select {
	case sessionPreviewSlot <- struct{}{}:
		defer func() { <-sessionPreviewSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return PreviewSessionImage(&source, size)
}

// PreviewSessionImage renders a base64 session image down to size using the
// same decoder as file thumbnails.
func PreviewSessionImage(source *proto.Image, size int) (*proto.Image, error) {
	noPreview := &rpc.Error{Code: proto.CodeNoThumbnail, Message: "no preview for this image"}
	if source.Data == "" || len(source.Data) > base64.StdEncoding.EncodedLen(thumbMaxSource) {
		return nil, noPreview
	}
	data, err := base64.StdEncoding.DecodeString(source.Data)
	if err != nil || len(data) > thumbMaxSource {
		return nil, noPreview
	}
	r := bytes.NewReader(data)
	cfg, format, err := thumbImageConfig(r)
	if err != nil {
		return nil, noPreview
	}
	preview := &proto.Image{Preview: size, Version: source.ContentVersion()}
	if max(cfg.Width, cfg.Height) <= size {
		preview.Mime, preview.Data = "image/"+format, source.Data
		return preview, nil
	}
	thumb, err := decodeRasterThumb(r, format, size)
	if err != nil {
		return nil, noPreview
	}
	preview.Mime = thumb.Mime
	preview.Data = base64.StdEncoding.EncodeToString(thumb.Data)
	return preview, nil
}

// ThumbCachePut seeds the shared thumbnail cache for tests that exercise
// cache validation across orientations.
func thumbCachePut(key string, t *proto.FileThumb) { thumbCache.put(key, t) }

func resetToolBlock() {
	tools.mu.Lock()
	tools.blockedUntil = time.Time{}
	tools.mu.Unlock()
}

// normalizeSVGSingleArgScale expands SVG single-argument scale(sx) transforms to scale(sx, sx)
// before passing XML bytes to oksvg. Pinned oksvg v0.0.0-20221011165216-be6e8873101c passes
// m1.Scale(sx, 0) for single-argument scale(), collapsing Y to zero instead of uniform scaling
// required by SVG 1.1 / SVG 2.
//
// Only transform, gradientTransform, inline style transform declarations, and <style> rule
// transform declarations are rewritten; comments, CDATA, processing instructions, DOCTYPE,
// element text, and non-transform attributes are copied verbatim. Malformed XML degrades
// gracefully without panicking and leaves unrecognized regions untouched.
func normalizeSVGSingleArgScale(data []byte) []byte {
	if !containsScaleFold(data) {
		return data
	}
	var out []byte
	copied := 0
	replace := func(start, end int, rewritten string) {
		if out == nil {
			out = make([]byte, 0, len(data)+32)
		}
		out = append(out, data[copied:start]...)
		out = append(out, rewritten...)
		copied = end
	}

	inStyle := false
	for i := 0; i < len(data); {
		lt := bytes.IndexByte(data[i:], '<')
		if lt < 0 {
			if inStyle {
				if rewritten, changed := normalizeCSSSingleArgScale(string(data[i:])); changed {
					replace(i, len(data), rewritten)
				}
			}
			break
		}
		if inStyle && lt > 0 {
			if rewritten, changed := normalizeCSSSingleArgScale(string(data[i : i+lt])); changed {
				replace(i, i+lt, rewritten)
			}
		}
		i += lt
		if i+1 >= len(data) {
			break
		}
		switch {
		case bytes.HasPrefix(data[i:], []byte("<!--")):
			end := bytes.Index(data[i+4:], []byte("-->"))
			if end < 0 {
				i = len(data)
				continue
			}
			i += 4 + end + 3
		case bytes.HasPrefix(data[i:], []byte("<![CDATA[")):
			end := bytes.Index(data[i+9:], []byte("]]>"))
			if end < 0 {
				i = len(data)
				continue
			}
			i += 9 + end + 3
		case data[i+1] == '?':
			end := bytes.Index(data[i+2:], []byte("?>"))
			if end < 0 {
				i = len(data)
				continue
			}
			i += 2 + end + 2
		case data[i+1] == '!':
			end := skipXMLDeclaration(data[i:])
			if end < 0 {
				i = len(data)
				continue
			}
			i += end
		case data[i+1] == '/':
			end := bytes.IndexByte(data[i+2:], '>')
			if end < 0 {
				i = len(data)
				continue
			}
			if inStyle && equalFoldASCII(xmlLocalName(bytes.TrimSpace(data[i+2:i+2+end])), "style") {
				inStyle = false
			}
			i += 2 + end + 1
		case isXMLNameStart(data[i+1]):
			next, tagName, selfClosing := scanSVGStartTag(data, i, replace)
			if !selfClosing && equalFoldASCII(xmlLocalName(tagName), "style") {
				inStyle = true
			}
			i = next
		default:
			i++
		}
	}
	if out == nil {
		return data
	}
	return append(out, data[copied:]...)
}

func scanSVGStartTag(data []byte, start int, replace func(valStart, valEnd int, rewritten string)) (int, []byte, bool) {
	i := start + 1
	tagStart := i
	for i < len(data) && !isXMLSpace(data[i]) && data[i] != '>' && data[i] != '/' {
		i++
	}
	tagName := data[tagStart:i]
	for i < len(data) {
		for i < len(data) && isXMLSpace(data[i]) {
			i++
		}
		if i >= len(data) {
			return i, tagName, false
		}
		if data[i] == '>' {
			return i + 1, tagName, false
		}
		if data[i] == '/' {
			i++
			if i < len(data) && data[i] == '>' {
				return i + 1, tagName, true
			}
			continue
		}
		nameStart := i
		for i < len(data) && !isXMLSpace(data[i]) && data[i] != '=' && data[i] != '>' && data[i] != '/' {
			i++
		}
		name := data[nameStart:i]
		if len(name) == 0 {
			i++
			continue
		}
		for i < len(data) && isXMLSpace(data[i]) {
			i++
		}
		if i >= len(data) || data[i] != '=' {
			continue
		}
		i++ // skip '='
		for i < len(data) && isXMLSpace(data[i]) {
			i++
		}
		if i >= len(data) {
			return i, tagName, false
		}
		if data[i] == '"' || data[i] == '\'' {
			quote := data[i]
			i++
			valStart := i
			closeRel := bytes.IndexByte(data[i:], quote)
			if closeRel < 0 {
				return len(data), tagName, false
			}
			valEnd := i + closeRel
			i = valEnd + 1
			if equalFoldASCII(name, "transform") || equalFoldASCII(name, "gradienttransform") {
				if rewritten, changed := normalizeTransformSingleArgScale(string(data[valStart:valEnd])); changed {
					replace(valStart, valEnd, rewritten)
				}
			} else if equalFoldASCII(name, "style") {
				if rewritten, changed := normalizeStyleSingleArgScale(string(data[valStart:valEnd])); changed {
					replace(valStart, valEnd, rewritten)
				}
			}
			continue
		}
		for i < len(data) && !isXMLSpace(data[i]) && data[i] != '>' && data[i] != '/' {
			i++
		}
	}
	return i, tagName, false
}

func skipXMLDeclaration(b []byte) int {
	i := 2
	subsetDepth := 0
	var quote byte
	for i < len(b) {
		if quote != 0 {
			if b[i] == quote {
				quote = 0
			}
			i++
			continue
		}
		if bytes.HasPrefix(b[i:], []byte("<!--")) {
			end := bytes.Index(b[i+4:], []byte("-->"))
			if end < 0 {
				return -1
			}
			i += 4 + end + 3
			continue
		}
		switch b[i] {
		case '"', '\'':
			quote = b[i]
		case '[':
			subsetDepth++
		case ']':
			if subsetDepth > 0 {
				subsetDepth--
			}
		case '>':
			if subsetDepth == 0 {
				return i + 1
			}
		}
		i++
	}
	return -1
}

func normalizeCSSSingleArgScale(css string) (string, bool) {
	var b strings.Builder
	copied := 0
	changed := false
	for i := 0; i < len(css); {
		open := strings.IndexByte(css[i:], '{')
		if open < 0 {
			break
		}
		bodyStart := i + open + 1
		close := strings.IndexByte(css[bodyStart:], '}')
		if close < 0 {
			break
		}
		bodyEnd := bodyStart + close
		if rewritten, ok := normalizeStyleSingleArgScale(css[bodyStart:bodyEnd]); ok {
			if !changed {
				b.Grow(len(css) + 16)
				changed = true
			}
			b.WriteString(css[copied:bodyStart])
			b.WriteString(rewritten)
			copied = bodyEnd
		}
		i = bodyEnd + 1
	}
	if !changed {
		return css, false
	}
	b.WriteString(css[copied:])
	return b.String(), true
}

func normalizeStyleSingleArgScale(v string) (string, bool) {
	var b strings.Builder
	copied := 0
	changed := false
	for start := 0; start < len(v); {
		end := len(v)
		if semi := strings.IndexByte(v[start:], ';'); semi >= 0 {
			end = start + semi
		}
		decl := v[start:end]
		if colon := strings.IndexByte(decl, ':'); colon >= 0 {
			prop := strings.TrimSpace(decl[:colon])
			if equalFoldASCIIString(prop, "transform") {
				valStart := start + colon + 1
				if rewritten, ok := normalizeTransformSingleArgScale(v[valStart:end]); ok {
					if !changed {
						b.Grow(len(v) + 16)
						changed = true
					}
					b.WriteString(v[copied:valStart])
					b.WriteString(rewritten)
					copied = end
				}
			}
		}
		start = end + 1
	}
	if !changed {
		return v, false
	}
	b.WriteString(v[copied:])
	return b.String(), true
}

func normalizeTransformSingleArgScale(v string) (string, bool) {
	var b strings.Builder
	copied := 0
	changed := false
	for i := 0; i < len(v); {
		if i+5 <= len(v) &&
			(i == 0 || isTransformFuncDelimiter(v[i-1])) &&
			equalFoldASCIIString(v[i:i+5], "scale") {
			j := i + 5
			for j < len(v) && isTransformSpace(v[j]) {
				j++
			}
			if j < len(v) && v[j] == '(' {
				openParen := j
				closeRel := strings.IndexByte(v[openParen+1:], ')')
				if closeRel >= 0 {
					closeParen := openParen + 1 + closeRel
					if num, ok := parseSingleSVGNumber(v[openParen+1 : closeParen]); ok {
						norm := normalizeOKSVGNumber(num)
						if !changed {
							b.Grow(len(v) + 16)
							changed = true
						}
						b.WriteString(v[copied : openParen+1])
						b.WriteString(norm)
						b.WriteString(", ")
						b.WriteString(norm)
						b.WriteByte(')')
						copied = closeParen + 1
					}
					i = closeParen + 1
					continue
				}
			}
		}
		i++
	}
	if !changed {
		return v, false
	}
	b.WriteString(v[copied:])
	return b.String(), true
}

// parseSingleSVGNumber returns the trimmed number token if s holds exactly one SVG number.
func parseSingleSVGNumber(s string) (string, bool) {
	start := 0
	for start < len(s) && isTransformSpace(s[start]) {
		start++
	}
	end := len(s)
	for end > start && isTransformSpace(s[end-1]) {
		end--
	}
	if start == end {
		return "", false
	}
	num := s[start:end]
	i := 0
	if num[i] == '+' || num[i] == '-' {
		i++
	}
	digitsBeforeDot := 0
	for i < len(num) && num[i] >= '0' && num[i] <= '9' {
		i++
		digitsBeforeDot++
	}
	digitsAfterDot := 0
	if i < len(num) && num[i] == '.' {
		i++
		for i < len(num) && num[i] >= '0' && num[i] <= '9' {
			i++
			digitsAfterDot++
		}
	}
	if digitsBeforeDot == 0 && digitsAfterDot == 0 {
		return "", false
	}
	if i < len(num) && (num[i] == 'e' || num[i] == 'E') {
		i++
		if i < len(num) && (num[i] == '+' || num[i] == '-') {
			i++
		}
		expDigits := 0
		for i < len(num) && num[i] >= '0' && num[i] <= '9' {
			i++
			expDigits++
		}
		if expDigits == 0 {
			return "", false
		}
	}
	if i != len(num) {
		return "", false
	}
	return num, true
}

// normalizeOKSVGNumber rewrites valid SVG number syntax that pinned oksvg's GetPoints cannot
// parse as one number (leading '+', uppercase 'E', and explicit 'e+' exponents).
func normalizeOKSVGNumber(num string) string {
	num = strings.TrimPrefix(num, "+")
	num = strings.ReplaceAll(num, "E", "e")
	num = strings.ReplaceAll(num, "e+", "e")
	return num
}

func containsScaleFold(data []byte) bool {
	for i := 0; i+5 <= len(data); i++ {
		if (data[i]|0x20) == 's' &&
			(data[i+1]|0x20) == 'c' &&
			(data[i+2]|0x20) == 'a' &&
			(data[i+3]|0x20) == 'l' &&
			(data[i+4]|0x20) == 'e' {
			return true
		}
	}
	return false
}

func equalFoldASCII(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i := range lower {
		if (b[i] | 0x20) != lower[i] {
			return false
		}
	}
	return true
}

func equalFoldASCIIString(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := range lower {
		if (s[i] | 0x20) != lower[i] {
			return false
		}
	}
	return true
}

func xmlLocalName(b []byte) []byte {
	if i := bytes.LastIndexByte(b, ':'); i >= 0 {
		return b[i+1:]
	}
	return b
}

func isXMLNameStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == ':' || b >= 0x80
}

func isXMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func isTransformFuncDelimiter(c byte) bool {
	return isTransformSpace(c) || c == ',' || c == ')'
}

func isTransformSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f'
}
