//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionImagePreview(t *testing.T) {
	n, home := testNode(t)
	if !slices.Contains(n.capabilities(), nodeproto.SessionImagePreview) {
		t.Fatal("node does not announce image previews")
	}
	const sid = "23342000-0000-4000-8000-000000000001"
	path, alphaPath := imageSession(t, n, home, sid), filepath.Join(t.TempDir(), "alpha.png")
	writeImage(t, alphaPath, 960, 480, false)
	alpha, err := os.ReadFile(alphaPath)
	if err != nil {
		t.Fatal(err)
	}
	wide, small := cornerJPEG(t, 1200, 600), jpegWithSegments(cornerJPEG(t, 300, 150), thumbEXIF(binary.BigEndian, 6))
	type imgCase struct {
		id, mime      string
		data          []byte
		width, height int
	}
	cases := []imgCase{
		{"wide", "image/jpeg", wide, 800, 400}, {"alpha", "image/png", alpha, 800, 400},
		{"small", "image/jpeg", small, 300, 150}, {"rotated", "image/jpeg", jpegWithSegments(wide, thumbEXIF(binary.BigEndian, 6)), 400, 800},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			original := proto.Image{Mime: tc.mime, Data: base64.StdEncoding.EncodeToString(tc.data)}
			appendLines(t, path, fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":%q,"data":%q}}]}}`, tc.id, original.Mime, original.Data))
			call := func(size int) *proto.Image {
				t.Helper()
				out, err := n.handle(t.Context(), "session.image", json.RawMessage(fmt.Sprintf(`{"session_id":%q,"item_id":%q,"preview":%d}`, sid, tc.id+"#0", size)))
				if err != nil {
					t.Fatal(err)
				}
				return out.(*proto.Image)
			}
			out := call(800)
			data, err := base64.StdEncoding.DecodeString(out.Data)
			if err != nil || out.Preview != 800 || out.Mime != tc.mime || out.Version != original.ContentVersion() {
				t.Fatalf("preview metadata: size=%d mime=%q version=%q err=%v", out.Preview, out.Mime, out.Version, err)
			}
			img, _, err := image.Decode(bytes.NewReader(data))
			if err != nil || img.Bounds().Dx() != tc.width || img.Bounds().Dy() != tc.height {
				t.Fatalf("image decode/bounds: err=%v bounds=%v want=%d×%d", err, img.Bounds(), tc.width, tc.height)
			}
			if tc.id == "alpha" {
				if _, _, _, a := img.At(50, 50).RGBA(); a != 0 {
					t.Fatal("transparent area became opaque")
				}
			} else if tc.id == "small" && !bytes.Equal(data, tc.data) {
				t.Fatal("an image already within the bounds was re-encoded")
			} else if tc.id == "rotated" {
				assertThumbCorners(t, &proto.FileThumb{Mime: out.Mime, Data: data}, 400, 800, [4]int{2, 0, 3, 1})
			}
			if img := call(0); img.Data != original.Data || img.Preview != 0 {
				t.Fatal("the original request changed after rendering a preview")
			}
		})
	}
	n.logical = n.execution().Connect(t.Context())
	mu := n.pushLock(sid)
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	out, err := n.handle(ctx, "session.image", json.RawMessage(fmt.Sprintf(`{"session_id":%q,"item_id":"wide#0","preview":800}`, sid)))
	if err != nil || out.(*proto.Image).Preview != 800 {
		t.Fatalf("session.image preview while push lock held: err=%v out=%+v", err, out)
	}
}
