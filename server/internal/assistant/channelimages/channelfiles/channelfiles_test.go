package channelfiles

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

func setupRoot(t *testing.T) (home, dir string, root Root) {
	t.Helper()
	home = t.TempDir()
	dir = filepath.Join(home, ".persona", "assistant")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return home, dir, NewRoot(dir, home)
}

func TestTakeParsesStandaloneLocalLinksOnly(t *testing.T) {
	home, dir, root := setupRoot(t)
	mp3Path := filepath.Join(dir, "2 track (1).mp3")
	pdfPath := filepath.Join(dir, "sub", "report.pdf")
	if err := os.MkdirAll(filepath.Dir(pdfPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mp3Path, []byte("ID3mp3-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.7\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}

	answer := strings.Join([]string{
		"Done, files attached:",
		"",
		"[Track 1](<" + mp3Path + ">)",
		"",
		"[Report](~/.persona/assistant/sub/report.pdf)",
		"",
		"![Chart](/Users/me/.persona/assistant/chart.png)",
		"",
		"[Docs](https://example.com/docs)",
		"",
		"[Relative](relative/file.pdf)",
		"",
		"Inline [inline](" + mp3Path + ") stays in prose.",
		"",
		"```md",
		"[InFence](" + mp3Path + ")",
		"```",
		"",
		"    [InIndent](" + mp3Path + ")",
	}, "\n")

	text, blobs := Collect("wechat", answer, i18n.Lang("en"), true, root, "My Mac", t.Logf)
	if len(blobs) != 2 {
		t.Fatalf("got %d blobs, want 2: %+v", len(blobs), blobs)
	}
	if blobs[0].Name != "2 track (1).mp3" || blobs[0].MIME != "audio/mpeg" || string(blobs[0].Data) != "ID3mp3-payload" {
		t.Fatalf("unexpected first blob: %+v", blobs[0])
	}
	if blobs[1].Name != "report.pdf" || blobs[1].MIME != "application/pdf" || string(blobs[1].Data) != "%PDF-1.7\nbody" {
		t.Fatalf("unexpected second blob: %+v", blobs[1])
	}
	if strings.Contains(text, "[Track 1]") || strings.Contains(text, "[Report]") {
		t.Errorf("attached file links remained in text:\n%s", text)
	}
	for _, keep := range []string{
		"![Chart](/Users/me/.persona/assistant/chart.png)",
		"[Docs](https://example.com/docs)",
		"[Relative](relative/file.pdf)",
		"Inline [inline](" + mp3Path + ") stays in prose.",
		"[InFence](" + mp3Path + ")",
		"    [InIndent](" + mp3Path + ")",
	} {
		if !strings.Contains(text, keep) {
			t.Errorf("expected text to preserve %q:\n%s", keep, text)
		}
	}
	_ = home
}

func TestTakeRespectsListIndentationAndListCodeBlocks(t *testing.T) {
	_, dir, root := setupRoot(t)
	fileA := filepath.Join(dir, "a.mp3")
	fileB := filepath.Join(dir, "b.mp3")
	if err := os.WriteFile(fileA, []byte("ID3a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("ID3b"), 0o600); err != nil {
		t.Fatal(err)
	}
	answer := strings.Join([]string{
		"- Item",
		"",
		"  [A](" + fileA + ")",
		"",
		"      [CodeInList](" + fileB + ")",
	}, "\n")
	text, blobs := Collect("wechat", answer, i18n.Lang("en"), true, root, "My Mac", t.Logf)
	if len(blobs) != 1 || blobs[0].Name != "a.mp3" {
		t.Fatalf("got blobs %+v, want only a.mp3", blobs)
	}
	if !strings.Contains(text, "[CodeInList]("+fileB+")") {
		t.Fatalf("indented code under list item was stripped:\n%s", text)
	}
}

func TestRootSecurityGates(t *testing.T) {
	home, dir, root := setupRoot(t)
	outside := filepath.Join(home, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	pemFile := filepath.Join(dir, "server.pem")
	if err := os.WriteFile(pemFile, []byte("-----BEGIN KEY-----"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyFile := filepath.Join(dir, "empty.txt")
	if err := os.WriteFile(emptyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "folder")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(dir, "huge.bin")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte{1}, channel.FileOutMost+1), 0o600); err != nil {
		t.Fatal(err)
	}
	maxFile := filepath.Join(dir, "exact.bin")
	if err := os.WriteFile(maxFile, bytes.Repeat([]byte{2}, channel.FileOutMost), 0o600); err != nil {
		t.Fatal(err)
	}

	// Exact 16 MiB file must succeed.
	blob, err := root.Read(maxFile)
	if err != nil {
		t.Fatalf("exact FileOutMost failed: %v", err)
	}
	if len(blob.Data) != channel.FileOutMost || blob.MIME != "application/octet-stream" {
		t.Fatalf("unexpected exact blob: len=%d mime=%q", len(blob.Data), blob.MIME)
	}

	rejectCases := []struct {
		name string
		root Root
		path string
	}{
		{"zero root", Root{}, maxFile},
		{"relative path", root, "exact.bin"},
		{"parent traversal", root, filepath.Join(dir, "..", "outside.txt")},
		{"outside root", root, outside},
		{"sensitive .env", root, envFile},
		{"sensitive .pem", root, pemFile},
		{"empty file", root, emptyFile},
		{"directory", root, subDir},
		{"oversize file", root, bigFile},
		{"missing file", root, filepath.Join(dir, "missing.mp3")},
		{"tilde without home", NewRoot(dir, ""), "~/.persona/assistant/exact.bin"},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.root.Read(tc.path); err == nil {
				t.Fatalf("Read(%q) succeeded, want error", tc.path)
			}
		})
	}

	if runtime.GOOS != "windows" {
		insideTarget := filepath.Join(dir, "real.txt")
		if err := os.WriteFile(insideTarget, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		leafLink := filepath.Join(dir, "leaf-link.txt")
		if err := os.Symlink(insideTarget, leafLink); err != nil {
			t.Fatal(err)
		}
		escapeLink := filepath.Join(dir, "escape-link.txt")
		if err := os.Symlink(outside, escapeLink); err != nil {
			t.Fatal(err)
		}
		dirLink := filepath.Join(dir, "dir-link")
		if err := os.Symlink(subDir, dirLink); err != nil {
			t.Fatal(err)
		}
		nestedTarget := filepath.Join(subDir, "nested.txt")
		if err := os.WriteFile(nestedTarget, []byte("nested"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, p := range map[string]string{
			"leaf symlink inside root":         leafLink,
			"leaf symlink escaping root":       escapeLink,
			"intermediate symlink inside root": filepath.Join(dirLink, "nested.txt"),
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := root.Read(p); err == nil {
					t.Fatalf("Read(%q) accepted symlink", p)
				}
			})
		}

		// Ancestor alias above realRoot (such as symlinked ~/.persona) must still resolve safely.
		aliasParent := t.TempDir()
		aliasDir := filepath.Join(aliasParent, "assistant-alias")
		if err := os.Symlink(dir, aliasDir); err != nil {
			t.Fatal(err)
		}
		aliasedRoot := NewRoot(aliasDir, aliasParent)
		if b, err := aliasedRoot.Read(filepath.Join(aliasDir, "real.txt")); err != nil || string(b.Data) != "hello" {
			t.Fatalf("ancestor symlink alias failed: %+v, %v", b, err)
		}
	}
}

func TestCollectCapsCountAndDegradesWithLocalizedCopy(t *testing.T) {
	_, dir, root := setupRoot(t)
	var lines []string
	for i := range channel.FilesOutMost + 1 {
		p := filepath.Join(dir, "f"+string(rune('0'+i))+".mp3")
		if err := os.WriteFile(p, []byte("ID3data"), 0o600); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, "[Track "+string(rune('1'+i))+"]("+p+")")
	}
	answer := strings.Join(lines, "\n")

	// With files_out enabled: first 4 attached, 5th falls back with machine name.
	text, blobs := Collect("wechat", answer, i18n.Lang("en"), true, root, "Studio Mac", t.Logf)
	if len(blobs) != channel.FilesOutMost {
		t.Fatalf("got %d blobs, want %d", len(blobs), channel.FilesOutMost)
	}
	wantOverflow := i18n.T(i18n.Lang("en"), "assistant-channels_plugin.file_link_machine", i18n.Args{
		"name":    i18n.Verbatim("Track 5"),
		"machine": i18n.Verbatim("Studio Mac"),
		"path":    i18n.Verbatim(filepath.Join(dir, "f4.mp3")),
	})
	if text != wantOverflow {
		t.Fatalf("overflow fallback = %q, want %q", text, wantOverflow)
	}

	// Without files_out: 0 blobs, degraded in all three locales.
	singlePath := filepath.Join(dir, "f0.mp3")
	single := "[Song](" + singlePath + ")"
	for _, tc := range []struct {
		lang    i18n.Lang
		machine string
		key     string
	}{
		{"en", "Studio Mac", "assistant-channels_plugin.file_link_machine"},
		{"zh-Hans", "Studio Mac", "assistant-channels_plugin.file_link_machine"},
		{"ja", "Studio Mac", "assistant-channels_plugin.file_link_machine"},
		{"en", "", "assistant-channels_plugin.file_link"},
		{"zh-Hans", "", "assistant-channels_plugin.file_link"},
		{"ja", "", "assistant-channels_plugin.file_link"},
	} {
		gotText, gotBlobs := Collect("wechat", single, tc.lang, false, root, tc.machine, t.Logf)
		if len(gotBlobs) != 0 {
			t.Fatalf("%s: expected 0 blobs when filesOut=false, got %d", tc.lang, len(gotBlobs))
		}
		args := i18n.Args{"name": i18n.Verbatim("Song"), "path": i18n.Verbatim(singlePath)}
		if tc.machine != "" {
			args["machine"] = i18n.Verbatim(tc.machine)
		}
		want := i18n.T(tc.lang, tc.key, args)
		if gotText != want {
			t.Fatalf("%s (machine=%q): got %q, want %q", tc.lang, tc.machine, gotText, want)
		}
	}

	// Remote / non-private (zero root) with filesOut=true also degrades cleanly.
	gotText, gotBlobs := Collect("wechat", single, i18n.Lang("en"), true, Root{}, "Remote Laptop", t.Logf)
	if len(gotBlobs) != 0 || !strings.Contains(gotText, "Remote Laptop") || !strings.Contains(gotText, singlePath) {
		t.Fatalf("remote degradation got text=%q blobs=%d", gotText, len(gotBlobs))
	}
}

func TestDetectMIME(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"song.MP3", []byte{0, 1, 2, 3}, "audio/mpeg"},
		{"clip.mp4", []byte{0, 1, 2, 3}, "video/mp4"},
		{"doc.pdf", []byte{0, 1, 2, 3}, "application/pdf"},
		{"sheet.xlsx", []byte("PK\x03\x04"), "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"archive.zip", []byte("PK\x03\x04"), "application/zip"},
		{"notes.txt", []byte("hello world"), "text/plain"},
		{"unknown.bin", []byte{0x00, 0x01, 0x02, 0x03}, "application/octet-stream"},
		{"plain_no_ext", []byte("just ascii text"), "text/plain"},
	} {
		if got := detectMIME(tc.name, tc.data); got != tc.want {
			t.Errorf("detectMIME(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCollectAllRespectsPrivacyLocalAndCapabilities(t *testing.T) {
	home, dir, _ := setupRoot(t)
	mp3Path := filepath.Join(dir, "clip.mp3")
	if err := os.WriteFile(mp3Path, []byte("ID3audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	answer := "Attached:\n\n[Clip](" + mp3Path + ")"
	viewIM := channel.View{ID: "wechat", Kind: channel.KindIM, Capabilities: channel.Capabilities{FilesOut: true}}
	viewMention := channel.View{ID: "larkx", Kind: channel.KindMention, Capabilities: channel.Capabilities{FilesOut: true}}
	viewNoFiles := channel.View{ID: "plain", Kind: channel.KindIM, Capabilities: channel.Capabilities{FilesOut: false}}

	// Private IM answer on local machine attaches the file.
	text, imgs, files := CollectAll(t.Context(), "wechat", answer, channel.OutAnswer, viewIM, i18n.Lang("en"), true, dir, home, "My Mac", nil, nil, t.Logf)
	if text != "Attached:" || len(imgs) != 0 || len(files) != 1 || files[0].Name != "clip.mp3" {
		t.Fatalf("private local answer got text=%q imgs=%d files=%+v", text, len(imgs), files)
	}

	// OutPush and KindMention never read or touch local file links.
	for name, tc := range map[string]struct {
		kind string
		view channel.View
	}{
		"push":    {channel.OutPush, viewIM},
		"mention": {channel.OutAnswer, viewMention},
	} {
		gotText, _, gotFiles := CollectAll(t.Context(), tc.view.ID, answer, tc.kind, tc.view, i18n.Lang("en"), true, dir, home, "My Mac", nil, nil, t.Logf)
		if gotText != answer || len(gotFiles) != 0 {
			t.Errorf("%s modified or attached files: text=%q files=%d", name, gotText, len(gotFiles))
		}
	}

	// Channel without files_out degrades to localized fallback line.
	gotText, _, gotFiles := CollectAll(t.Context(), "plain", answer, channel.OutAnswer, viewNoFiles, i18n.Lang("en"), true, dir, home, "My Mac", nil, nil, t.Logf)
	if len(gotFiles) != 0 || !strings.Contains(gotText, "My Mac") || !strings.Contains(gotText, mp3Path) {
		t.Fatalf("files_out=false got text=%q files=%d", gotText, len(gotFiles))
	}
}
