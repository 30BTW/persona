package lookupload

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/lookmedia"
)

// cropValue converts the wire crop DTO to the planner's value type, as the root adapter does.
func cropValue(c *Crop) *lookmedia.Crop {
	if c == nil {
		return nil
	}
	v := lookmedia.NewCrop(c.X, c.Y, c.Side)
	return &v
}

// TestUploadRefusalMapping pins the HTTP status and stable code the upload route writes for every
// refusal the upload planner can return. The root hub's storage adapter supplies the same planner
// error in production; the route's decode and error mapping live in this package.
func TestUploadRefusalMapping(t *testing.T) {
	img := pngB64(t, solid(t, 120, color.RGBA{40, 120, 200, 255}))
	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, solid(t, 160, color.RGBA{200, 80, 40, 255}), nil); err != nil {
		t.Fatal(err)
	}
	tiny := pngB64(t, solid(t, 32, color.RGBA{40, 120, 200, 255}))

	mux := http.NewServeMux()
	RegisterRoutes(mux, Deps{
		Upload: func(_ context.Context, body UploadRequest) (View, *Current, error) {
			if _, err := PlanUpload(NewUploadInput(
				body.Name, body.Subtitle, body.Image, cropValue(body.Crop), nil, body.Color), planStates); err != nil {
				return View{}, nil, err
			}
			return View{}, nil, nil
		},
	})

	post := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/looks/uploads", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	uploadBody := func(v map[string]any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	for _, tt := range []struct {
		name string
		body map[string]any
		code int
		want string
	}{
		{"no name", map[string]any{"name": "  ", "image": img}, 400, "no_name"},
		{"long name", map[string]any{"name": strings.Repeat("名", 41), "image": img}, 400, "bad_name"}, // i18n-ignore: exact fixture data copied from the root test
		{"control character", map[string]any{"name": "a\x07b", "image": img}, 400, "bad_name"},
		{"bidi override", map[string]any{"name": "a‮b", "image": img}, 400, "bad_name"},
		{"long subtitle", map[string]any{"name": "a", "subtitle": strings.Repeat("x", 81), "image": img}, 400, "bad_subtitle"},
		{"no image", map[string]any{"name": "a"}, 400, "no_image"},
		{"not base64", map[string]any{"name": "a", "image": "%%%"}, 400, "not_image"},
		{"not an image", map[string]any{"name": "a", "image": base64.StdEncoding.EncodeToString([]byte("hello, not a picture"))}, 400, "not_image"},
		{"too small", map[string]any{"name": "a", "image": tiny}, 400, "too_small"},
		{"jpeg as a data URL", map[string]any{"name": "a", "image": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegBuf.Bytes())}, 200, ""},
		{"unpadded base64", map[string]any{"name": "a", "image": strings.TrimRight(img, "=")}, 200, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, out := post(uploadBody(tt.body))
			if code != tt.code || (tt.want != "" && out["code"] != tt.want) {
				t.Fatalf("%d %v, want %d %s", code, out, tt.code, tt.want)
			}
			if tt.want != "" && (out["error"] == "" || out["error"] == "hub-look_uploads."+tt.want) {
				t.Fatalf("no message for %s: %v", tt.want, out)
			}
		})
	}

	// A body over the bound: 413 before anything is decoded.
	huge := `{"name":"a","image":"` + strings.Repeat("A", MaxBody) + `"}`
	if code, out := post(huge); code != 413 || out["code"] != "too_large" {
		t.Fatalf("huge: %d %v", code, out)
	}
}
