package channelimages

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

func TestReadStrictAcceptsValidImagesInsideAssistantDir(t *testing.T) {
	home, dir := assistantDir(t)
	root := NewRoot(dir, home)

	shot := write(t, filepath.Join(dir, "tmp-img", "shot.png"), pngOf(t, 8, 6, false))
	photo := write(t, filepath.Join(dir, "photo.jpg"), encoded(t, func(b *bytes.Buffer) error {
		return jpeg.Encode(b, picture(8, 6, false), nil)
	}))
	anim := write(t, filepath.Join(dir, "anim.gif"), encoded(t, func(b *bytes.Buffer) error {
		return gif.Encode(b, image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White}), nil)
	}))
	spaced := write(t, filepath.Join(dir, "tmp-img", "Screen Shot (1).png"), pngOf(t, 8, 6, false))

	for path, wantMIME := range map[string]string{
		shot:                                    "image/png",
		photo:                                   "image/jpeg",
		anim:                                    "image/gif",
		spaced:                                  "image/png",
		"~/.persona/assistant/tmp-img/shot.png": "image/png",
	} {
		blob, err := root.ReadStrict(path, checked(t), noFit(t))
		if err != nil || blob.MIME != wantMIME || len(blob.Data) == 0 {
			t.Fatalf("ReadStrict(%q) = (%s, %d bytes, %v), want %s", path, blob.MIME, len(blob.Data), err, wantMIME)
		}
	}
}

func TestReadStrictAllowsSymlinkedHostAncestorsWithoutAllowingInnerSymlinks(t *testing.T) {
	base := t.TempDir()
	private := filepath.Join(base, "private")
	shot := write(t, filepath.Join(private, "real", "assistant", "shot.png"), pngOf(t, 6, 6, false))
	if err := os.Symlink(private, filepath.Join(base, "var")); err != nil {
		t.Fatal(err)
	}
	vars := filepath.Join(base, "var")
	home := filepath.Join(vars, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vars, "real"), filepath.Join(home, ".persona")); err != nil {
		t.Fatal(err)
	}
	root := NewRoot(filepath.Join(home, ".persona", "assistant"), home)

	for _, path := range []string{
		filepath.Join(home, ".persona", "assistant", "shot.png"),
		shot,
		"~/.persona/assistant/shot.png",
		filepath.Join(vars, "real", "assistant", "shot.png"),
	} {
		if blob, err := root.ReadStrict(path, checked(t), noFit(t)); err != nil || blob.MIME != "image/png" {
			t.Errorf("ReadStrict(%q) = (%s, %v), want image/png", path, blob.MIME, err)
		}
	}
}

func TestReadStrictRejectsSymlinksTraversalSensitivePathsAndBadFiles(t *testing.T) {
	home, dir := assistantDir(t)
	root := NewRoot(dir, home)

	validPNG := pngOf(t, 8, 8, false)
	inside := write(t, filepath.Join(dir, "inside.png"), validPNG)
	outside := write(t, filepath.Join(home, "outside.png"), validPNG)
	write(t, filepath.Join(home, ".persona", "hub.json"), validPNG)
	write(t, filepath.Join(home, ".ssh", "id_rsa"), validPNG)

	// Symlinks inside assistantDir (both intra-root and escaping, leaf and intermediate dir) must all be denied.
	intraLeafLink := filepath.Join(dir, "intra-link.png")
	if err := os.Symlink(inside, intraLeafLink); err != nil {
		t.Fatal(err)
	}
	escapeLeafLink := filepath.Join(dir, "escape-link.png")
	if err := os.Symlink(outside, escapeLeafLink); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "real-sub")
	write(t, filepath.Join(subDir, "ok.png"), validPNG)
	dirLink := filepath.Join(dir, "link-sub")
	if err := os.Symlink(subDir, dirLink); err != nil {
		t.Fatal(err)
	}

	// Valid PNG bytes placed at credential/config paths inside assistantDir must still be denied.
	sensitiveInside := map[string]string{
		"dotenv":         write(t, filepath.Join(dir, ".env"), validPNG),
		"dotenv local":   write(t, filepath.Join(dir, ".env.local"), validPNG),
		"private pem":    write(t, filepath.Join(dir, "server.pem"), validPNG),
		"private key":    write(t, filepath.Join(dir, "api.key"), validPNG),
		"ssh key name":   write(t, filepath.Join(dir, "id_ed25519"), validPNG),
		"nested .ssh":    write(t, filepath.Join(dir, ".ssh", "shot.png"), validPNG),
		"nested .aws":    write(t, filepath.Join(dir, ".aws", "shot.png"), validPNG),
		"nested gh conf": write(t, filepath.Join(dir, ".config", "gh", "shot.png"), validPNG),
	}

	cases := map[string]string{
		"intra-root leaf symlink": intraLeafLink,
		"escaping leaf symlink":   escapeLeafLink,
		"intermediate dir link":   filepath.Join(dirLink, "ok.png"),
		"outside file":            outside,
		"hub.json":                filepath.Join(home, ".persona", "hub.json"),
		"home ssh key":            filepath.Join(home, ".ssh", "id_rsa"),
		"parent escape":           dir + "/../hub.json",
		"parent inside":           dir + "/tmp-img/../inside.png",
		"home parent escape":      "~/.persona/assistant/../hub.json",
		"relative path":           "inside.png",
		"directory":               filepath.Join(dir, "tmp-img"),
		"root itself":             dir,
		"missing":                 filepath.Join(dir, "missing.png"),
		"empty":                   write(t, filepath.Join(dir, "empty.png"), nil),
		"oversize >5MiB":          write(t, filepath.Join(dir, "huge.png"), padded(localimage.MaxBytes+1)),
		"fake png text":           write(t, filepath.Join(dir, "fake.png"), []byte("not an image")),
		"svg disguised as png":    write(t, filepath.Join(dir, "xss.png"), []byte("<svg onload=alert(1)></svg>")),
		"bmp rejected":            write(t, filepath.Join(dir, "pic.bmp"), append([]byte{'B', 'M'}, make([]byte, 32)...)),
		"truncated png":           write(t, filepath.Join(dir, "cut.png"), validPNG[:len(validPNG)/2]),
	}
	for k, v := range sensitiveInside {
		cases["sensitive "+k] = v
	}

	for name, path := range cases {
		if blob, err := root.ReadStrict(path, checked(t), noFit(t)); err == nil {
			t.Errorf("%s (%q) unexpectedly succeeded: %s (%d bytes)", name, path, blob.MIME, len(blob.Data))
		}
	}
	if _, err := root.ReadStrict(intraLeafLink, checked(t), noFit(t)); !errors.Is(err, errSymlink) {
		t.Errorf("intra-root symlink error = %v, want %v", err, errSymlink)
	}
	if _, err := root.ReadStrict(sensitiveInside["dotenv"], checked(t), noFit(t)); !errors.Is(err, errSensitivePath) {
		t.Errorf("sensitive path error = %v, want %v", err, errSensitivePath)
	}
	if _, err := (Root{}).ReadStrict(inside, checked(t), noFit(t)); !errors.Is(err, errNoRoot) {
		t.Errorf("zero Root error = %v, want %v", err, errNoRoot)
	}
}

func TestReadStrictDownscalesOver3MiBImage(t *testing.T) {
	home, dir := assistantDir(t)
	root := NewRoot(dir, home)
	big := pngOf(t, 1100, 1100, true)
	if len(big) <= channel.ImageMost || len(big) > localimage.MaxBytes {
		t.Fatalf("test image size = %d bytes", len(big))
	}
	fetcher := remoteimage.New(remoteimage.Options{})
	fit := func(data []byte) (*remoteimage.Image, error) {
		return fetcher.Fit(t.Context(), data, channel.ImageMost)
	}
	blob, err := root.ReadStrict(write(t, filepath.Join(dir, "big.png"), big), checked(t), fit)
	if err != nil || len(blob.Data) == 0 || len(blob.Data) > channel.ImageMost {
		t.Fatalf("ReadStrict(big) = (%s, %d bytes, %v), want <= %d", blob.MIME, len(blob.Data), err, channel.ImageMost)
	}
}

func TestAnswerImagePortPermissionsAndSSRFDefense(t *testing.T) {
	home, dir := assistantDir(t)
	shot := write(t, filepath.Join(dir, "chart.png"), pngOf(t, 8, 8, false))
	fetcher := remoteimage.New(remoteimage.Options{})

	port := NewAnswerImagePort(
		func(_ context.Context, machine string) Root {
			if machine == "local-mac" {
				return NewRoot(dir, home)
			}
			return Root{}
		},
		fetcher,
		nil,
		nil,
	)

	if !port.CanSendLocalImage(t.Context(), "local-mac", dir, false) {
		t.Fatal("CanSendLocalImage(local assistant dir) = false, want true")
	}
	if !port.CanSendLocalImage(t.Context(), "local-mac", "", true) {
		t.Fatal("CanSendLocalImage(local new conversation) = false, want true")
	}
	if port.CanSendLocalImage(t.Context(), "local-mac", filepath.Join(home, ".persona", "health"), false) {
		t.Fatal("CanSendLocalImage(non-assistant dir) = true, want false")
	}
	if port.CanSendLocalImage(t.Context(), "remote-link", dir, true) {
		t.Fatal("CanSendLocalImage(remote machine) = true, want false")
	}

	// Owner DM on local machine reads valid local image.
	if blob, ok := port.ResolveAnswerImage(t.Context(), "local-mac", true, shot); !ok || blob.MIME != "image/png" {
		t.Fatalf("ResolveAnswerImage(local, allowLocal=true) = (%s, %v), want image/png", blob.MIME, ok)
	}
	// Group/push/mirror (allowLocal=false) never reads local files.
	if _, ok := port.ResolveAnswerImage(t.Context(), "local-mac", false, shot); ok {
		t.Fatal("ResolveAnswerImage(local, allowLocal=false) = true, want false")
	}
	// Remote machine never reads local files even when allowLocal=true.
	if _, ok := port.ResolveAnswerImage(t.Context(), "remote-link", true, shot); ok {
		t.Fatal("ResolveAnswerImage(remote-link, allowLocal=true) = true, want false")
	}
	// Non-http(s) schemes and private/loopback URLs (SSRF) are refused.
	for _, bad := range []string{
		"file://" + shot,
		"data:image/png;base64,iVBORw0KGgo=",
		"javascript:alert(1)",
		"http://127.0.0.1/secret.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal.png",
		"relative/shot.png",
	} {
		if _, ok := port.ResolveAnswerImage(t.Context(), "local-mac", true, bad); ok {
			t.Errorf("ResolveAnswerImage(%q) = true, want false", bad)
		}
	}

	// Public http(s) URL uses injected get / remoteimage fetcher even when allowLocal=false.
	var gotCaller, gotURL string
	webPort := NewAnswerImagePort(
		nil,
		fetcher,
		func(_ context.Context, caller, rawURL string, _ int) (*remoteimage.Image, error) {
			gotCaller, gotURL = caller, rawURL
			return &remoteimage.Image{Type: "image/png", Data: pngOf(t, 4, 4, false)}, nil
		},
		nil,
	)
	blob, ok := webPort.ResolveAnswerImage(t.Context(), "remote-link", false, "https://pics.example/demo.png")
	if !ok || blob.MIME != "image/png" || gotCaller != "channel:feishu" || gotURL != "https://pics.example/demo.png" {
		t.Fatalf("web resolve = (%s, %v, caller=%q, url=%q)", blob.MIME, ok, gotCaller, gotURL)
	}
}
