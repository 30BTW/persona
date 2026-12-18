package botcard

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/botcard/diagramimage"
)

func seamNum(v float64) *wire.BindableNumber {
	b, _ := json.Marshal(v)
	r := wire.BindableNumber(b)
	return &r
}

func seamDiagram() *wire.Component {
	return &wire.Component{
		Type:    wire.ComponentDiagram,
		Alt:     "seam diagram",
		ViewBox: []float64{0, 0, 100, 60},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindRect, X: seamNum(5), Y: seamNum(5), W: seamNum(40), H: seamNum(30)},
			{Kind: wire.DiagramNodeKindLine, X: seamNum(50), Y: seamNum(10), X2: seamNum(95), Y2: seamNum(50)},
		},
	}
}

type fakeDiagramUploader struct {
	key     string
	gotName string
	gotData []byte
	fail    bool
}

func (u *fakeDiagramUploader) UploadImage(_ context.Context, filename string, data []byte) (string, error) {
	u.gotName = filename
	u.gotData = append(u.gotData, data...)
	if u.fail {
		return "", errors.New("upload boom")
	}
	return u.key, nil
}

func TestDiagramPNGWrapper(t *testing.T) {
	pngBytes, err := DiagramPNG(seamDiagram())
	if err != nil {
		t.Fatalf("DiagramPNG: %v", err)
	}
	if len(pngBytes) < 8 || string(pngBytes[1:4]) != "PNG" {
		t.Fatalf("not a PNG: % x", pngBytes[:min(8, len(pngBytes))])
	}
	if _, err := DiagramPNG(&wire.Component{Type: wire.ComponentText}); err == nil {
		t.Fatal("expected error for non-diagram component")
	}

	// The Options alias keeps the documented literal API usable from another
	// package (FontPath/TargetWidth fields are settable).
	custom, err := diagramimage.RenderPNG(seamDiagram(), diagramimage.Options{TargetWidth: 400})
	if err != nil {
		t.Fatalf("RenderPNG with Options literal: %v", err)
	}
	if len(custom) < 8 || string(custom[1:4]) != "PNG" {
		t.Fatal("custom Options render is not a PNG")
	}
}

func TestDiagramImageElementUploads(t *testing.T) {
	up := &fakeDiagramUploader{key: "img_v2_testkey1234567890abc"}
	el, err := DiagramImageElement(context.Background(), seamDiagram(), up)
	if err != nil {
		t.Fatalf("DiagramImageElement: %v", err)
	}
	if el == nil || el["tag"] != "img" {
		t.Fatalf("element = %#v, want img block", el)
	}
	if el["img_key"] != up.key {
		t.Fatalf("img_key = %v", el["img_key"])
	}
	if up.gotName != "diagram.png" {
		t.Fatalf("filename = %q", up.gotName)
	}
	if len(up.gotData) < 8 || string(up.gotData[1:4]) != "PNG" {
		t.Fatal("uploaded bytes are not PNG")
	}

	if _, err := DiagramImageElement(context.Background(), seamDiagram(), nil); !errors.Is(err, ErrDiagramUploadUnavailable) {
		t.Fatalf("nil uploader err = %v, want ErrDiagramUploadUnavailable", err)
	}
	up.fail = true
	if _, err := DiagramImageElement(context.Background(), seamDiagram(), up); err == nil {
		t.Fatal("expected upload failure to propagate")
	}
}

func TestViewFeishuDiagramHook(t *testing.T) {
	d := seamDiagram()
	v := &wire.View{Sections: []wire.Section{{Items: []wire.Component{*d}}}}

	// Default: no hook registered -> diagram contributes nothing (prior behavior).
	old := DiagramImageHook
	DiagramImageHook = nil
	t.Cleanup(func() { DiagramImageHook = old })
	if els := ViewFeishuElementsLang(v, "zh-Hans"); len(els) != 0 {
		t.Fatalf("default compiler emitted %d elements for diagram, want 0", len(els))
	}

	// Hook wired through the real render+upload helper -> an img element.
	up := &fakeDiagramUploader{key: "img_v2_hookkey1234567890abcd"}
	DiagramImageHook = func(e *wire.Component) (map[string]any, error) {
		return DiagramImageElement(context.Background(), e, up)
	}
	els := ViewFeishuElementsLang(v, "zh-Hans")
	if len(els) != 1 {
		t.Fatalf("elements = %d, want 1: %#v", len(els), els)
	}
	m, ok := els[0].(map[string]any)
	if !ok || m["tag"] != "img" || m["img_key"] != up.key {
		t.Fatalf("element = %#v, want img with key", els[0])
	}

	// Failing hook fails open: diagram omitted, no panic.
	DiagramImageHook = func(*wire.Component) (map[string]any, error) {
		return nil, errors.New("render failed")
	}
	if els := ViewFeishuElementsLang(v, "zh-Hans"); len(els) != 0 {
		t.Fatalf("failing hook emitted %d elements, want 0", len(els))
	}
}

func TestViewFeishuDiagramUploaderEntry(t *testing.T) {
	d := seamDiagram()
	v := &wire.View{Sections: []wire.Section{{Items: []wire.Component{*d}}}}
	up := &fakeDiagramUploader{key: "img_v2_ctxkey1234567890abcdef"}

	els := ViewFeishuElementsLangWithDiagramUploader(context.Background(), v, "zh-Hans", up)
	if len(els) != 1 {
		t.Fatalf("elements = %d, want 1: %#v", len(els), els)
	}
	m, ok := els[0].(map[string]any)
	if !ok || m["tag"] != "img" || m["img_key"] != up.key {
		t.Fatalf("element = %#v, want img with key", els[0])
	}
	if len(up.gotData) == 0 || string(up.gotData[1:4]) != "PNG" {
		t.Fatal("uploader did not receive a PNG")
	}

	// Nil uploader degrades to the plain compiler (no hook registered here).
	if els := ViewFeishuElementsLangWithDiagramUploader(context.Background(), v, "zh-Hans", nil); len(els) != 0 {
		t.Fatalf("nil uploader emitted %d elements, want 0", len(els))
	}

	// Upload failure omits the diagram fail-open.
	bad := &fakeDiagramUploader{fail: true}
	if els := ViewFeishuElementsLangWithDiagramUploader(context.Background(), v, "zh-Hans", bad); len(els) != 0 {
		t.Fatalf("failing uploader emitted %d elements, want 0", len(els))
	}
}
