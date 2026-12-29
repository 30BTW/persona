package store

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func partsZip(t *testing.T, rectsDoc any, extraPNGs map[string][2]int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	dir := t.TempDir()
	addPNG := func(name string, w, h int, c color.NRGBA) {
		p := filepath.Join(dir, name)
		writeGeoPNG(t, p, w, h, c)
		w2, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w2.Write(mustReadFile(p)); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := json.Marshal(rectsDoc)
	if err != nil {
		t.Fatal(err)
	}
	w, err := zw.Create("rects.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(doc); err != nil {
		t.Fatal(err)
	}
	addPNG("base.png", 512, 512, color.NRGBA{R: 236, G: 240, B: 245, A: 255})
	for _, st := range []string{"open", "half", "closed"} {
		addPNG("eyes_"+st+".png", 320, 92, color.NRGBA{R: 20, G: 20, B: 20, A: 255})
	}
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		addPNG("mouth_"+sh+".png", 64, 48, color.NRGBA{R: 120, G: 30, B: 30, A: 255})
	}
	for name, dims := range extraPNGs {
		addPNG(name, dims[0], dims[1], color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A state, shape or overlay named like a metadata key ("name", "id", "label")
// is still a file reference and must stay confined to the extracted tree.
func TestImportConfinesMetadataNamedRectsKeys(t *testing.T) {
	cases := []struct {
		name   string
		secret [2]int
		rects  func(secretRel string) any
	}{
		{
			name:   "eye state named name",
			secret: [2]int{320, 92},
			rects: func(secretRel string) any {
				return map[string]any{
					"eyes": map[string]any{
						"rect": []any{88, 156, 320, 92},
						"states": map[string]any{
							"open":   "eyes_open.png",
							"half":   "eyes_half.png",
							"closed": "eyes_closed.png",
							"name":   secretRel,
						},
					},
					"mouth": []any{221, 286, 64, 48},
				}
			},
		},
		{
			name:   "mouth shape named id",
			secret: [2]int{64, 48},
			rects: func(secretRel string) any {
				return map[string]any{
					"eyes": []any{88, 156, 320, 92},
					"mouth": map[string]any{
						"rect": []any{221, 286, 64, 48},
						"shapes": map[string]any{
							"X": "mouth_X.png", "A": "mouth_A.png", "I": "mouth_I.png",
							"U": "mouth_U.png", "E": "mouth_E.png", "O": "mouth_O.png",
							"id": secretRel,
						},
					},
				}
			},
		},
		{
			name:   "overlay named name",
			secret: [2]int{64, 48},
			rects: func(secretRel string) any {
				return map[string]any{
					"eyes":  []any{88, 156, 320, 92},
					"mouth": []any{221, 286, 64, 48},
					"overlays": map[string]any{
						"name": map[string]any{"rect": []any{0, 0, 64, 48}, "image": secretRel},
					},
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			dataDir := filepath.Join(base, "data")
			s, err := New(dataDir, "")
			if err != nil {
				t.Fatal(err)
			}
			secret := filepath.Join(base, "secret.png")
			writeGeoPNG(t, secret, tc.secret[0], tc.secret[1], color.NRGBA{R: 255, G: 0, B: 0, A: 255})
			rel := "../../../../secret.png"
			res := s.ImportZip(partsZip(t, tc.rects(rel), nil), "escape.zip", "new_pack", "", false)
			if res["ok"] == true {
				t.Fatalf("import read a file outside the upload tree: %v", res["summary"])
			}
			errs, _ := res["errors"].([]Problem)
			if len(errs) == 0 || errs[0].Code != "unsafe_path" {
				t.Fatalf("errors = %+v, want unsafe_path", res["errors"])
			}
			if entries, err := os.ReadDir(filepath.Join(dataDir, "packs")); err == nil && len(entries) != 0 {
				t.Fatalf("refused import left packs behind: %v", entries)
			}
		})
	}
}

// Extension keys are ignored by the importer, so comment-like values must not
// be treated as file references.
func TestImportIgnoresExtensionKeyPaths(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{
		"_comment": `C:\Users\demo\art\eyes_open.png`,
		"x-note":   `../outside.png`,
		"eyes":     []any{88, 156, 320, 92},
		"mouth":    []any{221, 286, 64, 48},
	}
	res := s.ImportZip(partsZip(t, doc, nil), "ext.zip", "new_pack", "", false)
	if res["ok"] != true {
		t.Fatalf("extension keys blocked a valid parts import: %v", res["errors"])
	}
}

// Overlays named like metadata keys are legitimate and still load.
func TestImportAllowsOverlayNamedLikeMetadata(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{
		"eyes":  []any{88, 156, 320, 92},
		"mouth": []any{221, 286, 64, 48},
		"overlays": map[string]any{
			"name": map[string]any{"rect": []any{0, 0, 64, 48}, "image": "overlay_name.png"},
		},
	}
	res := s.ImportZip(partsZip(t, doc, map[string][2]int{"overlay_name.png": {64, 48}}), "overlay.zip", "new_pack", "", false)
	if res["ok"] != true {
		t.Fatalf("overlay named name failed: %v", res["errors"])
	}
}

// A ready pack with Chinese file names and label imports and loads unchanged.
func TestImportAllowsChineseNamesAndPaths(t *testing.T) {
	dir := t.TempDir()
	writeGeoPNG(t, filepath.Join(dir, "身体", "底图.png"), 512, 512, color.NRGBA{R: 236, G: 240, B: 245, A: 255})
	for _, st := range []string{"睁眼", "半睁", "闭眼"} {
		writeGeoPNG(t, filepath.Join(dir, "眼睛", st+".png"), 320, 92, color.NRGBA{R: 20, G: 20, B: 20, A: 255})
	}
	shapes := map[string]string{}
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		writeGeoPNG(t, filepath.Join(dir, "嘴", sh+".png"), 64, 48, color.NRGBA{R: 120, G: 30, B: 30, A: 255})
		shapes[sh] = "嘴/" + sh + ".png"
	}
	pack := map[string]any{
		"format":  "rig2d-pack",
		"version": 1,
		"id":      "cn-pack",
		"label":   "中文角色",
		"size":    []int{512, 512},
		"variants": []any{
			map[string]any{"id": "base", "label": "默认", "base": "身体/底图.png"},
		},
		"parts": map[string]any{
			"eyes": map[string]any{
				"rect": []int{88, 156, 320, 92},
				"states": map[string]any{
					"open": "眼睛/睁眼.png", "half": "眼睛/半睁.png", "closed": "眼睛/闭眼.png",
				},
			},
			"mouth": map[string]any{
				"rect":   []int{221, 286, 64, 48},
				"shapes": shapes,
			},
		},
		"rig": map[string]any{
			"regions": map[string]any{
				"head": map[string]any{"ellipse": []float64{253, 230, 175, 165}},
			},
		},
	}
	b, err := json.MarshalIndent(pack, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := s.ImportZip(zipTree(t, dir), "中文角色包.zip", "new_pack", "", true)
	if res["ok"] != true {
		t.Fatalf("Chinese ready pack failed: %v", res["errors"])
	}
	if res["pack"] != "cn-pack" || res["activated"] != true {
		t.Fatalf("result = %v", res)
	}
	pk, err := s.Pack("cn-pack", 1)
	if err != nil {
		t.Fatal(err)
	}
	if pk["label"] != "中文角色" {
		t.Fatalf("label = %v", pk["label"])
	}
	if name, _ := pk["name"].(string); !strings.Contains(name, "中文") {
		t.Fatalf("stored upload name = %q", name)
	}
}

// Extension-key rig regions are ignored like other extension keys and their
// mask strings must not be read as files.
func TestImportIgnoresExtensionRegionMasks(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{
		"eyes":  []any{88, 156, 320, 92},
		"mouth": []any{221, 286, 64, 48},
		"rig": map[string]any{
			"regions": map[string]any{
				"x-note": map[string]any{"mask": "../../../../missing.png"},
			},
		},
	}
	res := s.ImportZip(partsZip(t, doc, nil), "extrig.zip", "new_pack", "", false)
	if res["ok"] != true {
		t.Fatalf("extension region mask blocked a valid import: %v", res["errors"])
	}
}

// A ready pack's labels and extension comment values are not file references,
// even when they end in .png.
func TestImportReadyPackIgnoresCommentAndLabelPNGStrings(t *testing.T) {
	dir := t.TempDir()
	writeGeoPNG(t, filepath.Join(dir, "base.png"), 64, 64, color.NRGBA{R: 120, G: 130, B: 140, A: 255})
	for _, st := range []string{"open", "half", "closed"} {
		writeGeoPNG(t, filepath.Join(dir, "eyes", st+".png"), 16, 8, color.NRGBA{R: 20, G: 20, B: 20, A: 255})
	}
	shapes := map[string]any{}
	for _, sh := range []string{"X", "A", "I", "U", "E", "O"} {
		writeGeoPNG(t, filepath.Join(dir, "mouth", sh+".png"), 16, 8, color.NRGBA{R: 120, G: 30, B: 30, A: 255})
		shapes[sh] = "mouth/" + sh + ".png"
	}
	writeGeoPNG(t, filepath.Join(dir, "notes.png"), 16, 8, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	pack := map[string]any{
		"format":   "rig2d-pack",
		"version":  1,
		"id":       "ready-comment",
		"label":    "小明的头像.png",
		"_comment": "art: eyes/open.png",
		"x-note":   "notes.png",
		"size":     []int{64, 64},
		"variants": []any{
			map[string]any{"id": "base", "label": "Day", "base": "base.png"},
		},
		"parts": map[string]any{
			"eyes": map[string]any{
				"rect": []int{8, 16, 16, 8},
				"states": map[string]any{
					"open": "eyes/open.png", "half": "eyes/half.png", "closed": "eyes/closed.png",
				},
			},
			"mouth": map[string]any{
				"rect":   []int{24, 40, 16, 8},
				"shapes": shapes,
			},
		},
		"rig": map[string]any{
			"regions": map[string]any{
				"head": map[string]any{"ellipse": []float64{32, 30, 20, 20}},
			},
		},
	}
	b, err := json.MarshalIndent(pack, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := s.ImportZip(zipTree(t, dir), "ready.zip", "new_pack", "", false)
	if res["ok"] != true {
		t.Fatalf("ready pack comments blocked import: %v", res["errors"])
	}
	pk, err := s.Pack("ready-comment", 1)
	if err != nil {
		t.Fatal(err)
	}
	if pk["label"] != "小明的头像.png" {
		t.Fatalf("label = %v", pk["label"])
	}
}
