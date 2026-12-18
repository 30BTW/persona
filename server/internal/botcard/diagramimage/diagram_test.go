package diagramimage

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// ---- wire literal helpers (Bindable* are json.RawMessage aliases) ----

func fnum(v float64) *wire.BindableNumber {
	b, _ := json.Marshal(v)
	r := wire.BindableNumber(b)
	return &r
}

func fstr(v string) *wire.BindableString {
	b, _ := json.Marshal(v)
	r := wire.BindableString(b)
	return &r
}

func fcolor(v string) *wire.BindableColor {
	b, _ := json.Marshal(v)
	r := wire.BindableColor(b)
	return &r
}

func ftone(v string) *wire.BindableTone {
	b, _ := json.Marshal(v)
	r := wire.BindableTone(b)
	return &r
}

// craneDiagram builds a tower-crane-like diagram with tower, jib, trolley,
// pulley and the required CJK labels 吊臂 / 小车 / 滑轮. viewBox 800x520.
func craneDiagram() *wire.Component {
	blue := fcolor("blue")
	gray := fcolor("gray")
	amber := fcolor("amber")
	dark := fcolor("gray")
	strokeW3 := fnum(3)
	strokeW2 := fnum(2)
	strokeW4 := fnum(4)

	nodes := []wire.DiagramNode{
		// ground
		{Kind: wire.DiagramNodeKindLine, X: fnum(40), Y: fnum(480), X2: fnum(760), Y2: fnum(480),
			StrokeColor: gray, StrokeWidth: fnum(3)},
		// tower mast outline
		{Kind: wire.DiagramNodeKindRect, X: fnum(372), Y: fnum(150), W: fnum(28), H: fnum(330),
			StrokeColor: blue, StrokeWidth: strokeW3},
		// tower X braces (one path per two bays)
		{Kind: wire.DiagramNodeKindPath, D: "M372 190 L400 230 M400 190 L372 230 M372 270 L400 310 M400 270 L372 310 M372 350 L400 390 M400 350 L372 390 M372 430 L400 470 M400 430 L372 470",
			StrokeColor: blue, StrokeWidth: strokeW2},
		// tower top cap
		{Kind: wire.DiagramNodeKindRect, X: fnum(360), Y: fnum(132), W: fnum(52), H: fnum(18),
			FillColor: blue},
		// jib chords (slightly rising to the right)
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(140), X2: fnum(720), Y2: fnum(104),
			StrokeColor: blue, StrokeWidth: strokeW3},
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(158), X2: fnum(720), Y2: fnum(122),
			StrokeColor: blue, StrokeWidth: strokeW3},
		// jib zigzag braces
		{Kind: wire.DiagramNodeKindPath,
			D:           "M430 135 L452 147 L474 130 L496 142 L518 125 L540 137 L562 120 L584 132 L606 115 L628 127 L650 110 L672 122 L694 107",
			StrokeColor: blue, StrokeWidth: strokeW2},
		// counter-jib chords
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(140), X2: fnum(180), Y2: fnum(168),
			StrokeColor: blue, StrokeWidth: strokeW3},
		{Kind: wire.DiagramNodeKindLine, X: fnum(386), Y: fnum(158), X2: fnum(180), Y2: fnum(186),
			StrokeColor: blue, StrokeWidth: strokeW3},
		// counterweight
		{Kind: wire.DiagramNodeKindRect, X: fnum(150), Y: fnum(160), W: fnum(44), H: fnum(52),
			FillColor: gray},
		// trolley
		{Kind: wire.DiagramNodeKindRect, X: fnum(540), Y: fnum(120), W: fnum(26), H: fnum(16), Rx: fnum(3),
			FillColor: amber, StrokeColor: dark, StrokeWidth: fnum(1.5)},
		// hoist cable
		{Kind: wire.DiagramNodeKindLine, X: fnum(553), Y: fnum(136), X2: fnum(553), Y2: fnum(250),
			StrokeColor: dark, StrokeWidth: strokeW2},
		// pulley
		{Kind: wire.DiagramNodeKindCircle, X: fnum(553), Y: fnum(262), R: fnum(11),
			FillColor: fcolor("#ffffff"), StrokeColor: dark, StrokeWidth: strokeW4},
		// hook
		{Kind: wire.DiagramNodeKindPath, D: "M553 273 C553 292 532 292 537 278",
			StrokeColor: dark, StrokeWidth: strokeW3},
		// labels (model data, Chinese is allowed in test fixtures)
		{Kind: wire.DiagramNodeKindText, X: fnum(640), Y: fnum(86), Text: fstr("吊臂"),
			TextAnchor: wire.DiagramTextAnchorMiddle, FillColor: blue},
		{Kind: wire.DiagramNodeKindText, X: fnum(553), Y: fnum(104), Text: fstr("小车"),
			TextAnchor: wire.DiagramTextAnchorMiddle, FillColor: fcolor("orange")},
		{Kind: wire.DiagramNodeKindText, X: fnum(580), Y: fnum(268), Text: fstr("滑轮"),
			FillColor: dark},
	}
	return &wire.Component{
		Type:         wire.ComponentDiagram,
		Alt:          "crane diagram",
		ViewBox:      []float64{0, 0, 800, 520},
		DiagramNodes: nodes,
	}
}

func simpleDiagram() *wire.Component {
	return &wire.Component{
		Type:    wire.ComponentDiagram,
		Alt:     "simple shapes",
		ViewBox: []float64{0, 0, 200, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindRect, X: fnum(10), Y: fnum(10), W: fnum(60), H: fnum(40),
				FillColor: fcolor("blue"), StrokeColor: fcolor("indigo"), StrokeWidth: fnum(2)},
			{Kind: wire.DiagramNodeKindLine, X: fnum(80), Y: fnum(10), X2: fnum(190), Y2: fnum(90),
				StrokeColor: fcolor("red"), StrokeWidth: fnum(3)},
			{Kind: wire.DiagramNodeKindPath, D: "M10 80 Q40 50 70 80 T130 80",
				FillColor: fcolor("green"), StrokeColor: fcolor("teal"), StrokeWidth: fnum(2)},
			{Kind: wire.DiagramNodeKindCircle, X: fnum(160), Y: fnum(30), R: fnum(14),
				FillColor: fcolor("amber")},
		},
	}
}

func decodePNG(t *testing.T, data []byte) image.Image {
	t.Helper()
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		t.Fatalf("output missing PNG magic bytes: % x", data[:min(8, len(data))])
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("png decode: %v", err)
	}
	return img
}

// luminanceVariance returns the population variance of per-pixel luminance and
// the count of pixels clearly different from the white background.
func luminanceStats(img image.Image) (variance float64, nonWhite int) {
	b := img.Bounds()
	var sum, sumSq float64
	n := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			lum := 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8)
			sum += lum
			sumSq += lum * lum
			n++
			if uint8(r>>8) < 245 || uint8(g>>8) < 245 || uint8(bl>>8) < 245 {
				nonWhite++
			}
		}
	}
	if n == 0 {
		return 0, 0
	}
	mean := sum / float64(n)
	variance = sumSq/float64(n) - mean*mean
	if variance < 0 {
		variance = 0
	}
	return variance, nonWhite
}

// darkPixels counts pixels in rect with luminance below 180 (ink/glyph pixels).
func darkPixels(img image.Image, rect image.Rectangle) int {
	count := 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			lum := 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8)
			if lum < 180 {
				count++
			}
		}
	}
	return count
}

func TestRenderPNGSimpleShapes(t *testing.T) {
	data, err := RenderPNG(simpleDiagram(), Options{FontPath: FindFont()})
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	img := decodePNG(t, data)
	if got := img.Bounds().Dx(); got != 1400 {
		t.Errorf("width = %d, want 1400", got)
	}
	if got := img.Bounds().Dy(); got != 700 {
		t.Errorf("height = %d, want 700", got)
	}
	v, nonWhite := luminanceStats(img)
	if v < 20 {
		t.Errorf("luminance variance = %.2f, want clearly non-blank (>20)", v)
	}
	if nonWhite < 1000 {
		t.Errorf("non-white pixels = %d, want > 1000", nonWhite)
	}
}

func TestRenderPNGCraneDiagramCJK(t *testing.T) {
	font := FindFont() // empty on a host without any CJK font; shapes must still render
	data, err := RenderPNG(craneDiagram(), Options{FontPath: font})
	if err != nil {
		t.Fatalf("RenderPNG: %v", err)
	}
	img := decodePNG(t, data)
	b := img.Bounds()
	if b.Dx() != 1400 || b.Dy() != 910 {
		t.Fatalf("dims = %dx%d, want 1400x910", b.Dx(), b.Dy())
	}
	v, nonWhite := luminanceStats(img)
	if v < 20 {
		t.Errorf("luminance variance = %.2f, want non-blank content", v)
	}
	if nonWhite < 3000 {
		t.Errorf("non-white pixels = %d, want > 3000 (crane structure)", nonWhite)
	}
	if font == "" {
		t.Skip("no CJK font discovered; shape assertions above still ran")
	}

	// viewBox 800x520 -> scale 1.75, origin (0,0). Crop tight windows around
	// each label's expected glyph box and require real ink.
	scale := 1.75
	cases := []struct {
		name string
		rect image.Rectangle
	}{
		{"jib-label-吊臂", image.Rect(
			int((640-70)*scale), int((86-26)*scale),
			int((640+70)*scale), int((86+6)*scale))},
		{"trolley-label-小车", image.Rect(
			int((553-55)*scale), int((104-22)*scale),
			int((553+55)*scale), int((104+6)*scale))},
		{"pulley-label-滑轮", image.Rect(
			int(580*scale)-4, int((268-20)*scale),
			int((580+70)*scale), int((268+6)*scale))},
	}
	for _, tc := range cases {
		if n := darkPixels(img, tc.rect); n < 25 {
			t.Errorf("%s region %v has %d dark pixels, want >= 25 CJK glyph ink", tc.name, tc.rect, n)
		}
	}
}

func TestRenderPNGMissingFontDegrades(t *testing.T) {
	// No font: shapes still render and text is omitted by the robust default.
	data, err := RenderPNG(simpleDiagram(), Options{FontPath: "/nonexistent/no-such-font.ttf"})
	if err != nil {
		t.Fatalf("default should degrade without font, got %v", err)
	}
	img := decodePNG(t, data)
	if _, nonWhite := luminanceStats(img); nonWhite < 1000 {
		t.Fatalf("shapes missing in degraded render: %d non-white px", nonWhite)
	}

	// RequireFont turns the same situation into the typed error.
	if _, err := RenderPNG(simpleDiagram(), Options{FontPath: "/nonexistent/no-such-font.ttf", RequireFont: true}); !errors.Is(err, ErrNoFont) {
		t.Fatalf("RequireFont error = %v, want ErrNoFont", err)
	}
}

func TestRenderPNGRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		d    *wire.Component
	}{
		{"nil", nil},
		{"wrong type", &wire.Component{Type: wire.ComponentChart, ViewBox: []float64{0, 0, 10, 10}}},
		{"missing viewBox", &wire.Component{Type: wire.ComponentDiagram, DiagramNodes: craneDiagram().DiagramNodes}},
		{"bad viewBox width", &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 0, 0, 10}, DiagramNodes: craneDiagram().DiagramNodes}},
		{"too few viewBox", &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 10}, DiagramNodes: craneDiagram().DiagramNodes}},
		{"no nodes", &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 0, 10, 10}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RenderPNG(tc.d, Options{}); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestRenderPNGRejectsOversizedPathAndNodes(t *testing.T) {
	// A safe-charset path longer than the schema's 4096-char cap.
	longD := ""
	for i := 0; i < maxPathLen+10; i++ {
		longD += "L1 1 "
	}
	d := &wire.Component{
		Type:    wire.ComponentDiagram,
		ViewBox: []float64{0, 0, 100, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindPath, D: longD},
		},
	}
	if _, err := RenderPNG(d, Options{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("long path error = %v, want ErrTooLarge", err)
	}

	many := make([]wire.DiagramNode, maxTopNodes+1)
	for i := range many {
		many[i] = wire.DiagramNode{Kind: wire.DiagramNodeKindRect, X: fnum(1), Y: fnum(1), W: fnum(2), H: fnum(2)}
	}
	d2 := &wire.Component{Type: wire.ComponentDiagram, ViewBox: []float64{0, 0, 100, 100}, DiagramNodes: many}
	if _, err := RenderPNG(d2, Options{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too many nodes error = %v, want ErrTooLarge", err)
	}
}

func TestFindFontDiscoversHostCJK(t *testing.T) {
	// On the dev/CI host a CJK font is expected; discovery must at least not
	// panic and must return a readable file when one exists.
	p := FindFont()
	if p == "" {
		t.Skip("no CJK font installed")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("FindFont returned unreadable %q: %v", p, err)
	}
}
