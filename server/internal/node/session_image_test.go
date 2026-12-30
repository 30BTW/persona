//go:build !node_shard || node_session

package node

import (
	"bytes"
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
	path := imageSession(t, n, home, sid)
	alphaPath := filepath.Join(t.TempDir(), "alpha.png")
	writeImage(t, alphaPath, 960, 480, false)
	alpha, err := os.ReadFile(alphaPath)
	if err != nil {
		t.Fatal(err)
	}
	wide := cornerJPEG(t, 1200, 600)
	small := jpegWithSegments(cornerJPEG(t, 300, 150), thumbEXIF(binary.BigEndian, 6))
	for _, tc := range []struct {
		id, mime      string
		data          []byte
		width, height int
	}{
		{"wide", "image/jpeg", wide, 800, 400},
		{"alpha", "image/png", alpha, 800, 400},
		{"small", "image/jpeg", small, 300, 150},
		{"rotated", "image/jpeg", jpegWithSegments(wide, thumbEXIF(binary.BigEndian, 6)), 400, 800},
	} {
		t.Run(tc.id, func(t *testing.T) {
			original := proto.Image{Mime: tc.mime, Data: base64.StdEncoding.EncodeToString(tc.data)}
			appendLines(t, path, fmt.Sprintf(`{"type":"user","uuid":%q,"message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":%q,"data":%q}}]}}`, tc.id, original.Mime, original.Data))
			call := func(size int) *proto.Image {
				t.Helper()
				params := json.RawMessage(fmt.Sprintf(`{"session_id":%q,"item_id":%q,"preview":%d}`, sid, tc.id+"#0", size))
				out, err := n.handle(t.Context(), "session.image", params)
				if err != nil {
					t.Fatal(err)
				}
				return out.(*proto.Image)
			}
			out := call(800)
			if out.Preview != 800 || out.Mime != tc.mime || out.Version != original.ContentVersion() {
				t.Fatalf("preview metadata: size=%d mime=%q version=%q", out.Preview, out.Mime, out.Version)
			}
			data, err := base64.StdEncoding.DecodeString(out.Data)
			if err != nil {
				t.Fatal(err)
			}
			img, _, err := image.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if b := img.Bounds(); b.Dx() != tc.width || b.Dy() != tc.height {
				t.Fatalf("image bounds = %v, want %d×%d", b, tc.width, tc.height)
			}
			switch tc.id {
			case "alpha":
				if _, _, _, a := img.At(50, 50).RGBA(); a != 0 {
					t.Fatal("transparent area became opaque")
				}
			case "small":
				if !bytes.Equal(data, tc.data) {
					t.Fatal("an image already within the bounds was re-encoded")
				}
			case "rotated":
				assertThumbCorners(t, &proto.FileThumb{Mime: out.Mime, Data: data}, 400, 800, [4]int{2, 0, 3, 1})
			}
			if img := call(0); img.Data != original.Data || img.Preview != 0 {
				t.Fatal("the original request changed after rendering a preview")
			}
		})
	}
}

func TestSessionImageDoesNotBlockOnSameGenerationCatchUpPushLock(t *testing.T) {
	n, home := testNode(t)
	dir := n.execution()
	n.logical = dir.Connect(t.Context())
	const sid = "23342000-0000-4000-8000-000000000002"
	path := imageSession(t, n, home, sid)
	wide := cornerJPEG(t, 1200, 600)
	original := proto.Image{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(wide)}
	appendLines(t, path, fmt.Sprintf(`{"type":"user","uuid":"img1","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":%q,"data":%q}}]}}`, original.Mime, original.Data))
	f, err := n.file(sid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}

	// Simulate an active watch catch-up holding the same-generation push lock.
	mu := n.pushLock(sid)
	mu.Lock()
	defer mu.Unlock()

	params := json.RawMessage(fmt.Sprintf(`{"session_id":%q,"item_id":"img1#0","preview":800}`, sid))
	done := make(chan error, 1)
	go func() {
		out, err := n.handle(t.Context(), "session.image", params)
		if err != nil {
			done <- err
			return
		}
		img, ok := out.(*proto.Image)
		if !ok || img == nil || img.Preview != 800 {
			done <- fmt.Errorf("unexpected preview result: %#v", out)
			return
		}
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("session.image preview failed while push lock held: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("session.image preview blocked on same-generation catch-up push lock")
	}
}
