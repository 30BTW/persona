package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png" // a vacuum's map camera answers PNG
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// A camera's snapshot (homeassistant_camera_snapshot): Home Assistant's /api/camera_proxy/<camera>, which every
// camera entity answers with its current image, a real camera's frame or a picture another integration draws (a
// vacuum's map). It goes to the assistant as an image (the result's images, for a hub that passes them on) and is kept
// in the extension's data directory, the newest few, so an assistant on the hub's machine can open the file.

const (
	snapshotMost = 20      // files kept
	snapshotSide = 1600    // pixels on the longest side, beyond which the image is scaled down
	snapshotMax  = 8 << 20 // bytes read from Home Assistant

	cameraRefPrefix = "camera-now:" // a camera page's picture: camera-now:<time>:<entity>
)

// Image is an image of a tool's result.
type Image struct {
	Data     string `json:"data"` // base64
	MimeType string `json:"mime_type"`
}

// detectImageType sniffs an image's media type from its raw bytes without trusting HTTP headers.
// It also recognizes WebP containers whose RIFF/WEBP header lacks the VP8 chunk checked by http.DetectContentType.
func detectImageType(raw []byte) string {
	typ := http.DetectContentType(raw)
	if typ == "application/octet-stream" && len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
		return "image/webp"
	}
	return typ
}

// Snapshot reads camera's current image and sniffs its media type from the bytes (never trusting Content-Type alone).
func (h *ha) Snapshot(ctx context.Context, camera string) ([]byte, string, error) {
	raw, _, err := h.sendTypedLimit(ctx, http.MethodGet, "/api/camera_proxy/"+url.PathEscape(camera), nil, snapshotMax)
	if err != nil {
		return nil, "", err
	}
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("Home Assistant 回的不是图片（空内容）")
	}
	if len(raw) > snapshotMax {
		return nil, "", fmt.Errorf("摄像头的图太大了（%d MB）", len(raw)>>20)
	}
	typ := detectImageType(raw)
	if !strings.HasPrefix(typ, "image/") {
		return nil, "", fmt.Errorf("Home Assistant 回的不是图片（%s）", typ)
	}
	return raw, typ, nil
}

// shrink scales an image down to snapshotSide on its longest side, as JPEG; one already small enough (or that does
// not decode) is kept as it is.
func shrink(raw []byte, typ string) ([]byte, string, image.Point) {
	return shrinkTo(raw, typ, snapshotSide, 0)
}

// imageDimsWithinBounds inspects image headers via DecodeConfig before full pixel decoding so a
// small compressed decompression bomb cannot allocate gigabytes of pixel memory.
func imageDimsWithinBounds(raw []byte) (int, int, bool, bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return 0, 0, false, false
	}
	ok := cfg.Width > 0 && cfg.Height > 0 &&
		cfg.Width <= wire.ImageSideMost && cfg.Height <= wire.ImageSideMost &&
		int64(cfg.Width)*int64(cfg.Height) <= wire.ImagePixelsMost
	return cfg.Width, cfg.Height, true, ok
}

// shrinkTo scales an image to fit within maxSide pixels on its longest side and, when maxBytes > 0, within maxBytes
// bytes of a wire.ImageTypes format (re-encoding as JPEG and stepping down quality/dimensions if needed).
func shrinkTo(raw []byte, typ string, maxSide, maxBytes int) ([]byte, string, image.Point) {
	if _, _, parsed, ok := imageDimsWithinBounds(raw); parsed && !ok {
		return raw, typ, image.Point{}
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return raw, typ, image.Point{}
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	withinBytes := maxBytes <= 0 || (len(raw) <= maxBytes && slices.Contains(wire.ImageTypes, http.DetectContentType(raw)))
	if max(w, h) <= maxSide && withinBytes {
		return raw, typ, image.Point{w, h}
	}
	encodeJPEG := func(side, quality int) ([]byte, image.Point, error) {
		src := img
		nw, nh := w, h
		if max(w, h) > side {
			scale := float64(side) / float64(max(w, h))
			nw, nh = max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
			out := image.NewRGBA(image.Rect(0, 0, nw, nh))
			for y := range nh {
				sy := b.Min.Y + int(float64(y)/scale)
				for x := range nw {
					out.Set(x, y, img.At(b.Min.X+int(float64(x)/scale), sy))
				}
			}
			src = out
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: quality}); err != nil {
			return nil, image.Point{}, err
		}
		return buf.Bytes(), image.Point{nw, nh}, nil
	}
	side := min(max(w, h), maxSide)
	attempts := [][2]int{{side, 82}}
	if maxBytes > 0 {
		attempts = append(attempts,
			[2]int{side, 70},
			[2]int{side, 55},
			[2]int{min(side, 1200), 65},
			[2]int{min(side, 800), 60},
			[2]int{min(side, 480), 50},
			[2]int{min(side, 320), 40},
		)
	}
	var best []byte
	var bestSize image.Point
	for _, a := range attempts {
		out, size, err := encodeJPEG(a[0], a[1])
		if err != nil {
			continue
		}
		if len(best) == 0 || len(out) < len(best) {
			best, bestSize = out, size
		}
		if maxBytes <= 0 || len(out) <= maxBytes {
			return out, "image/jpeg", size
		}
	}
	if len(best) > 0 {
		return best, "image/jpeg", bestSize
	}
	return raw, typ, image.Point{w, h}
}

// cameraSection is a camera's current picture on its page. The time in the ref makes each refresh of the page ask for
// a new one.
func cameraSection(r *ext.UIRequest, s State, now time.Time) (wire.Section, bool) {
	if r.UIVersion < 6 || s.Domain() != "camera" || s.Unavailable() {
		return wire.Section{}, false
	}
	return wire.Section{Items: []wire.Component{{
		Type:   wire.ComponentImage,
		Key:    "camera",
		Src:    &wire.ImageSource{Ref: fmt.Sprintf("%s%d:%s", cameraRefPrefix, now.Unix()/refreshEntity, s.EntityID)},
		Alt:    clip(s.Name(), 80),
		Aspect: wire.ImageAspectWide,
	}}}, true
}

// cameraImage answers ui.image for a camera page's picture. Only a camera the page may show is read, and nothing is
// written to disk.
func (a *app) cameraImage(ctx context.Context, ref string) (*wire.UIImage, error) {
	_, camera, _ := strings.Cut(ref, ":")
	gone := &ext.Error{Code: "not_found", Message: "no such camera"}
	if !strings.HasPrefix(camera, "camera.") || !entityRE.MatchString(camera) {
		return nil, gone
	}
	hm, err := a.home(ctx, statesFor)
	if err != nil {
		return nil, err
	}
	if s, ok := hm.ByID[camera]; !ok || !hm.visible(camera) || s.Unavailable() {
		return nil, gone
	}
	h, _, _ := a.client()
	raw, typ, err := h.Snapshot(ctx, camera)
	if err != nil {
		return nil, err
	}
	raw, typ, _ = shrinkTo(raw, typ, snapshotSide, wire.ImageBytesMost)
	out := ext.Image(typ, raw, 5)
	if _, err := wire.CheckImage(out); err != nil {
		if len(raw) > wire.ImageBytesMost {
			return nil, &ext.Error{
				Code:    "too_large",
				Message: fmt.Sprintf("camera picture exceeds the %d MB limit and could not be resized", wire.ImageBytesMost>>20),
			}
		}
		return nil, &ext.Error{Code: "invalid_image", Message: "camera returned an unsupported picture"}
	}
	return out, nil
}

func (a *app) toolCamera(ctx context.Context, camera string) (map[string]any, error) {
	camera = strings.TrimSpace(camera)
	hm, err := a.home(ctx, statesFor)
	if err != nil {
		return nil, err
	}
	var cams []string
	for _, s := range hm.States {
		if s.Domain() == "camera" && !(hm.Hidden[s.EntityID] && hm.AreaOf[s.EntityID] == nil) {
			cams = append(cams, fmt.Sprintf("%s（%s）", s.Name(), s.EntityID))
		}
	}
	if camera == "" {
		if len(cams) == 0 {
			return nil, fmt.Errorf("Home Assistant 里没有摄像头（camera 实体）")
		}
		return nil, fmt.Errorf("要写 entity_id：有 %s", strings.Join(cams, "、"))
	}
	s, ok := hm.ByID[camera]
	switch {
	case !strings.HasPrefix(camera, "camera.") || !entityRE.MatchString(camera):
		return nil, fmt.Errorf("「%s」不是摄像头：要 camera.xxx", clip(camera, 60))
	case !ok || (hm.Hidden[camera] && hm.AreaOf[camera] == nil):
		if len(cams) == 0 {
			return nil, fmt.Errorf("Home Assistant 里没有摄像头（camera 实体）")
		}
		return nil, fmt.Errorf("没有 %s；有：%s", camera, strings.Join(cams, "、"))
	case s.Unavailable():
		return nil, fmt.Errorf("「%s」离线了，拿不到图", s.Name())
	}
	h, _, _ := a.client()
	raw, typ, err := h.Snapshot(ctx, camera)
	if err != nil {
		return nil, err
	}
	small, typ, size := shrinkTo(raw, typ, snapshotSide, wire.ImageBytesMost)
	checked, err := wire.CheckImage(ext.Image(typ, small, 0))
	if err != nil {
		return nil, fmt.Errorf("摄像头的图片格式或尺寸超限：%v", err)
	}
	small, typ = checked.Data, checked.Mime
	if size.X == 0 && checked.Width > 0 {
		size = image.Point{X: checked.Width, Y: checked.Height}
	}
	at := time.Now().In(a.loc())
	text := fmt.Sprintf("「%s」（%s）%s 的画面", s.Name(), camera, at.Format("2006-01-02 15:04:05"))
	if size.X > 0 {
		text += fmt.Sprintf("，%d×%d", size.X, size.Y)
	}
	text += "，" + typ
	if strings.Contains(camera, "_map") || strings.Contains(s.Name(), "地图") || strings.Contains(strings.ToLower(s.Name()), " map") {
		text += "（这是设备画的地图，不是摄像头拍的）"
	}
	if path, err := a.keepSnapshot(camera, at, small, typ); err == nil {
		text += "。图片也存在 " + path + "（hub 这台机器上）"
	}
	return map[string]any{"text": text, "images": []Image{{Data: base64.StdEncoding.EncodeToString(small), MimeType: typ}}}, nil
}

// keepSnapshot writes the image atomically into the data directory and keeps the newest snapshotMost.
func (a *app) keepSnapshot(camera string, at time.Time, raw []byte, typ string) (string, error) {
	if !entityRE.MatchString(camera) {
		return "", fmt.Errorf("invalid camera entity id")
	}
	a.mu.Lock()
	dir := a.dataDir
	a.mu.Unlock()
	if dir == "" {
		return "", fmt.Errorf("no data directory")
	}
	dir = filepath.Join(dir, "snapshots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	suffix := ".jpg"
	switch typ {
	case "image/png":
		suffix = ".png"
	case "image/gif":
		suffix = ".gif"
	case "image/webp":
		suffix = ".webp"
	}
	path := filepath.Join(dir, strings.ReplaceAll(camera, ".", "_")+"-"+at.Format("20060102-150405")+suffix)
	if err := pluginkit.WriteFileAtomic(path, raw, 0o600); err != nil {
		return "", err
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	sort.Strings(files)
	if len(files) > snapshotMost {
		// by time: the names end with it, so sort by the part after the camera
		sort.Slice(files, func(i, j int) bool { return stamp(files[i]) < stamp(files[j]) })
		for _, f := range files[:len(files)-snapshotMost] {
			_ = os.Remove(f)
		}
	}
	return path, nil
}

func stamp(path string) string {
	base := filepath.Base(path)
	if i := strings.LastIndex(base, "-"); i > 0 {
		if j := strings.LastIndex(base[:i], "-"); j > 0 {
			return base[j+1:]
		}
	}
	return base
}
