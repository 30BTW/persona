package displays

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestParseDisplaysInvalidFirstScreenFallsBackToFirstValidMain(t *testing.T) {
	out := []byte(`[` +
		`{"id":9,"frame":{"origin":{"x":0,"y":0},"size":{"width":0,"height":0}}},` +
		`{"id":3,"frame":{"origin":{"x":0,"y":0},"size":{"width":2560,"height":1440}}},` +
		`{"id":5,"frame":{"origin":{"x":320,"y":1440},"size":{"width":1920,"height":1080}}}` +
		`]`)
	want := []proto.Display{
		{ID: 3, X: 0, Y: 0, Width: 2560, Height: 1440, Main: true},
		{ID: 5, X: 320, Y: -1080, Width: 1920, Height: 1080},
	}
	if got := parseDisplays(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseDisplays(invalid first screen) = %+v\nwant %+v", got, want)
	}
	if got := parseDisplays([]byte(`[{"id":1,"frame":{"origin":{"x":0,"y":0},"size":{"width":0,"height":0}}}]`)); got != nil {
		t.Fatalf("parseDisplays(all zero) = %+v, want nil", got)
	}
}

func TestParseDisplaysRejectsSubPixelZeroRoundedDimensions(t *testing.T) {
	out := []byte(`[` +
		`{"id":1,"frame":{"origin":{"x":0,"y":0},"size":{"width":0.4,"height":100}}},` +
		`{"id":2,"frame":{"origin":{"x":0,"y":0},"size":{"width":100,"height":0.49}}},` +
		`{"id":3,"frame":{"origin":{"x":0,"y":0},"size":{"width":1920,"height":1080}}}` +
		`]`)
	want := []proto.Display{
		{ID: 3, X: 0, Y: 0, Width: 1920, Height: 1080, Main: true},
	}
	if got := parseDisplays(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseDisplays(sub-pixel) = %+v\nwant %+v", got, want)
	}
}

func TestParseDisplaysUTF8BOM(t *testing.T) {
	out := append([]byte{0xef, 0xbb, 0xbf}, []byte(`[{"id":1,"scale":2,"frame":{"origin":{"x":0,"y":0},"size":{"width":1920,"height":1080}}}]`)...)
	want := []proto.Display{
		{ID: 1, X: 0, Y: 0, Width: 1920, Height: 1080, Main: true, Scale: 2},
	}
	if got := parseDisplays(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseDisplays(BOM) = %+v\nwant %+v", got, want)
	}
}

func TestScreenDisplaysNilContextDefaultsToBackground(t *testing.T) {
	var gotCtx context.Context
	old := readDisplays
	readDisplays = func(ctx context.Context) []proto.Display {
		gotCtx = ctx
		return nil
	}
	t.Cleanup(func() { readDisplays = old })

	ScreenDisplays(nil, true)
	if gotCtx == nil {
		t.Fatal("ScreenDisplays(nil, true) passed nil context to readDisplays")
	}
}

func TestRapidParseDisplaysInvariants(t *testing.T) {
	type origin struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	type size struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	}
	type frame struct {
		Origin origin `json:"origin"`
		Size   size   `json:"size"`
	}
	type screen struct {
		ID    int     `json:"id"`
		Scale float64 `json:"scale"`
		Frame frame   `json:"frame"`
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 6).Draw(rt, "n")
		screens := make([]screen, 0, n)
		for i := range n {
			w := rapid.SampledFrom([]float64{-10, 0, 0.2, 0.49, 800, 1920, 2560.4}).Draw(rt, "w")
			h := rapid.SampledFrom([]float64{-5, 0, 0.3, 600, 1080, 1440}).Draw(rt, "h")
			x := rapid.Float64Range(-3000, 3000).Draw(rt, "x")
			y := rapid.Float64Range(-2000, 2000).Draw(rt, "y")
			sc := rapid.SampledFrom([]float64{-1, 0, 1, 1.5, 2}).Draw(rt, "scale")
			screens = append(screens, screen{
				ID:    i + 1,
				Scale: sc,
				Frame: frame{Origin: origin{X: x, Y: y}, Size: size{Width: w, Height: h}},
			})
		}
		raw, err := json.Marshal(screens)
		if err != nil {
			rt.Fatal(err)
		}
		got := parseDisplays(raw)
		gotBOM := parseDisplays(append([]byte{0xef, 0xbb, 0xbf}, raw...))
		if !reflect.DeepEqual(got, gotBOM) {
			rt.Fatalf("BOM changed parseDisplays: plain=%+v bom=%+v", got, gotBOM)
		}
		mainCount := 0
		for i, d := range got {
			if d.Width <= 0 || d.Height <= 0 {
				rt.Fatalf("returned non-positive display dimensions: %+v", d)
			}
			if d.Main {
				mainCount++
				if i != 0 {
					rt.Fatalf("Main display at index %d, want 0: %+v", i, got)
				}
			}
		}
		if len(got) > 0 {
			if mainCount != 1 {
				rt.Fatalf("mainCount = %d, want 1 in %+v", mainCount, got)
			}
			// Find first valid input screen and check main display Y flip invariant.
			for _, s := range screens {
				if int(math.Round(s.Frame.Size.Width)) > 0 && int(math.Round(s.Frame.Size.Height)) > 0 {
					wantY := int(math.Round(-s.Frame.Origin.Y))
					if got[0].ID != s.ID || got[0].Y != wantY {
						rt.Fatalf("first display = %+v, want ID=%d Y=%d", got[0], s.ID, wantY)
					}
					break
				}
			}
		}
	})
}
