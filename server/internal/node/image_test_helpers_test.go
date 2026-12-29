package node

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func writeImage(t *testing.T, path string, w, h int, opaque bool) {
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
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func cornerJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			corner := 0
			if x >= w/2 {
				corner++
			}
			if y >= h/2 {
				corner += 2
			}
			img.SetNRGBA(x, y, thumbCornerColors[corner])
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func thumbEXIF(order binary.ByteOrder, orientation uint16) []byte {
	data := make([]byte, 32)
	copy(data, "Exif\x00\x00")
	tiff := data[6:]
	if order == binary.LittleEndian {
		copy(tiff, "II")
	} else {
		copy(tiff, "MM")
	}
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], 8)
	order.PutUint16(tiff[8:], 1)
	order.PutUint16(tiff[10:], 0x0112)
	order.PutUint16(tiff[12:], 3) // SHORT
	order.PutUint32(tiff[14:], 1)
	order.PutUint16(tiff[18:], orientation)
	return data
}

func jpegWithSegments(jpg []byte, segments ...[]byte) []byte {
	out := append([]byte{}, jpg[:2]...)
	for _, segment := range segments {
		out = append(out, 0xff, 0xe1, byte((len(segment)+2)>>8), byte(len(segment)+2))
		out = append(out, segment...)
	}
	return append(out, jpg[2:]...)
}

func assertThumbCorners(t *testing.T, th *proto.FileThumb, w, h int, corners [4]int) {
	t.Helper()
	if th == nil || th.Mime != "image/jpeg" || th.NotModified || len(th.Data) == 0 {
		t.Fatalf("expected a JPEG thumbnail, got %+v", th)
	}
	img, err := jpeg.Decode(bytes.NewReader(th.Data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != w || b.Dy() != h {
		t.Fatalf("thumbnail is %dx%d, want %dx%d", b.Dx(), b.Dy(), w, h)
	}
	for i, p := range []image.Point{{w / 4, h / 4}, {3 * w / 4, h / 4}, {w / 4, 3 * h / 4}, {3 * w / 4, 3 * h / 4}} {
		got := color.NRGBAModel.Convert(img.At(p.X, p.Y)).(color.NRGBA)
		want := thumbCornerColors[corners[i]]
		if abs(int(got.R)-int(want.R)) > 20 || abs(int(got.G)-int(want.G)) > 20 || abs(int(got.B)-int(want.B)) > 20 {
			t.Errorf("corner %d = %v, want near %v", i, got, want)
		}
	}
}

var thumbCornerColors = [4]color.NRGBA{
	{220, 30, 40, 255}, {30, 210, 50, 255}, {30, 50, 220, 255}, {220, 210, 30, 255},
}
