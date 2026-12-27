package probe

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestLaunchdLogsAlignsTruncatedUTF8AndXMLPaths(t *testing.T) {
	home := t.TempDir()
	plistDir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(plistDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("truncated_utf8_file_aligns_to_newline", func(t *testing.T) {
		logFile := filepath.Join(home, "big-utf8.log")
		// Use ~280-byte lines so <500 lines fit in 64 KiB and trimLogLines does not
		// drop the truncated first line; shift offset so size-65536 lands mid-rune.
		line := "服务错误-" + strings.Repeat("日志条目", 22) + "\n" // ~278 bytes
		var b strings.Builder
		b.WriteString("x")
		for b.Len() < proto.ServiceLogsMaxBytes+4000 {
			b.WriteString(line)
		}
		if err := os.WriteFile(logFile, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		plist := `<plist><dict><key>StandardErrorPath</key><string>` + logFile + `</string></dict></plist>`
		if err := os.WriteFile(filepath.Join(plistDir, "com.example.utf8.plist"), []byte(plist), 0o600); err != nil {
			t.Fatal(err)
		}
		runner := machineServiceRunner{
			goos:     "darwin",
			home:     home,
			readFile: os.ReadFile,
			lookPath: func(string) (string, error) { return "", os.ErrNotExist },
		}
		res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{
			Kind:  proto.ServiceKindLaunchd,
			ID:    "com.example.utf8",
			Lines: proto.ServiceLogsMaxLines,
		})
		if err != nil {
			t.Fatalf("launchd logs error: %v", err)
		}
		if !res.Truncated {
			t.Fatalf("Truncated = false, want true")
		}
		if !utf8.ValidString(res.Content) {
			t.Fatalf("res.Content contains invalid UTF-8")
		}
		first, _, _ := strings.Cut(res.Content, "\n")
		if want := strings.TrimSuffix(line, "\n"); first != want {
			t.Fatalf("first line = %q, want aligned complete line %q", first, want)
		}
	})

	t.Run("xml_escaped_and_double_dot_filename_allowed_while_traversal_rejected", func(t *testing.T) {
		dir := filepath.Join(home, "A&B")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		logFile := filepath.Join(dir, "worker..v1.log")
		if err := os.WriteFile(logFile, []byte("ok1\nok2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		escaped := strings.ReplaceAll(logFile, "&", "&amp;")
		plist := `<plist><dict><key>StandardOutPath</key><string>` + escaped + `</string></dict></plist>`
		if err := os.WriteFile(filepath.Join(plistDir, "com.example.xmlpath.plist"), []byte(plist), 0o600); err != nil {
			t.Fatal(err)
		}
		runner := machineServiceRunner{
			goos:     "darwin",
			home:     home,
			readFile: os.ReadFile,
			lookPath: func(string) (string, error) { return "", os.ErrNotExist },
		}
		res, err := runner.logs(t.Context(), proto.MachineServiceLogsParams{
			Kind:  proto.ServiceKindLaunchd,
			ID:    "com.example.xmlpath",
			Lines: 10,
		})
		if err != nil {
			t.Fatalf("launchd logs error: %v", err)
		}
		if res.Source != "file" || res.Content != "ok1\nok2" {
			t.Fatalf("got %#v, want file logs ok1\\nok2", res)
		}

		// Relative and traversal paths must stay rejected (avoid filepath.Join which cleans "..").
		traversalPath := home + string(filepath.Separator) + "A&B" + string(filepath.Separator) + ".." + string(filepath.Separator) + "big-utf8.log"
		badPlist := `<plist><dict><key>StandardErrorPath</key><string>relative.log</string><key>StandardOutPath</key><string>` + traversalPath + `</string></dict></plist>`
		if err := os.WriteFile(filepath.Join(plistDir, "com.example.badpath.plist"), []byte(badPlist), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err = runner.logs(t.Context(), proto.MachineServiceLogsParams{
			Kind:  proto.ServiceKindLaunchd,
			ID:    "com.example.badpath",
			Lines: 10,
		})
		if err != nil {
			t.Fatalf("badpath logs error: %v", err)
		}
		if res.Source == "file" {
			t.Fatalf("badpath unexpectedly read file: %#v", res)
		}
	})
}

func TestServiceTailBufferExactLimitAndNonPositiveLimits(t *testing.T) {
	tb := NewServiceTailBuffer(10)
	if _, err := tb.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	if tb.Truncated() {
		t.Fatal("exact-limit single write marked Truncated=true, want false")
	}
	if string(tb.Bytes()) != "0123456789" {
		t.Fatalf("Bytes() = %q, want 0123456789", tb.Bytes())
	}

	tbZero := NewServiceTailBuffer(0)
	if _, err := tbZero.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if !tbZero.Truncated() || len(tbZero.Bytes()) != 0 {
		t.Fatalf("limit=0: bytes=%q truncated=%v, want empty+truncated", tbZero.Bytes(), tbZero.Truncated())
	}

	tbNeg := NewServiceTailBuffer(-5)
	if _, err := tbNeg.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if !tbNeg.Truncated() || len(tbNeg.Bytes()) != 0 {
		t.Fatalf("limit=-5: bytes=%q truncated=%v, want empty+truncated", tbNeg.Bytes(), tbNeg.Truncated())
	}
}

func TestParseDockerContainersPreservesEmptyTrailingStatus(t *testing.T) {
	out := "abcdef1234567890\t/fresh-box\tnginx:1.27\tcreated\t\r\n"
	items := parseDockerContainers(out)
	if len(items) != 1 {
		t.Fatalf("parseDockerContainers len = %d, want 1 (%#v)", len(items), items)
	}
	if items[0].Name != "fresh-box" || items[0].State != proto.ServiceStateActivating || items[0].Status != "" {
		t.Fatalf("container = %#v, want fresh-box activating empty status", items[0])
	}
}

func TestFirstErrorLineUTF8AndTrimLogLinesAndReadTailFileBounds(t *testing.T) {
	msg := strings.Repeat("错", 80) // 240 UTF-8 bytes
	got := FirstErrorLine([]byte(msg), nil)
	if len(got) > 200 || !utf8.ValidString(got) {
		t.Fatalf("FirstErrorLine corrupted UTF-8 or exceeded bound: len=%d valid=%v", len(got), utf8.ValidString(got))
	}
	if got != strings.Repeat("错", 66) {
		t.Fatalf("FirstErrorLine = %q (%d runes), want 66 runes", got, utf8.RuneCountInString(got))
	}

	if content, trunc := trimLogLines("a\nb\n", 0, false); content != "" || !trunc {
		t.Fatalf("trimLogLines(maxLines=0) = (%q, %v), want (\"\", true)", content, trunc)
	}
	if content, trunc := trimLogLines("a\nb\n", -3, false); content != "" || !trunc {
		t.Fatalf("trimLogLines(maxLines=-3) = (%q, %v), want (\"\", true)", content, trunc)
	}

	if _, _, err := readTailFile(t.TempDir(), 1024); err == nil {
		t.Fatal("readTailFile(dir) = nil error, want error for non-regular file")
	}
	f := filepath.Join(t.TempDir(), "sample.log")
	if err := os.WriteFile(f, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readTailFile(f, 0); err == nil {
		t.Fatal("readTailFile(maxBytes=0) = nil error, want error")
	}
	if _, _, err := readTailFile(f, -4); err == nil {
		t.Fatal("readTailFile(maxBytes=-4) = nil error, want error")
	}
}

func TestRapidServiceTailBufferOracleAndFirstErrorLineUTF8(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := rapid.IntRange(-4, 64).Draw(rt, "limit")
		tb := NewServiceTailBuffer(limit)
		nChunks := rapid.IntRange(0, 12).Draw(rt, "nChunks")
		var stream []byte
		for range nChunks {
			chunk := rapid.SliceOfN(rapid.Byte(), 0, 40).Draw(rt, "chunk")
			n, err := tb.Write(chunk)
			if err != nil || n != len(chunk) {
				rt.Fatalf("Write(%d) = (%d, %v)", len(chunk), n, err)
			}
			stream = append(stream, chunk...)
		}
		effLimit := max(0, limit)
		wantTrunc := len(stream) > effLimit
		wantBytes := stream
		if len(wantBytes) > effLimit {
			wantBytes = wantBytes[len(wantBytes)-effLimit:]
		}
		if tb.Truncated() != wantTrunc {
			rt.Fatalf("limit=%d total=%d: Truncated()=%v, want %v", limit, len(stream), tb.Truncated(), wantTrunc)
		}
		if !bytes.Equal(tb.Bytes(), wantBytes) {
			rt.Fatalf("limit=%d total=%d: Bytes mismatch", limit, len(stream))
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.StringN(0, 400, -1).Draw(rt, "errText")
		got := FirstErrorLine([]byte(s), nil)
		if !utf8.ValidString(got) {
			rt.Fatalf("FirstErrorLine returned invalid UTF-8: %q", got)
		}
		if len(got) > 200 {
			rt.Fatalf("FirstErrorLine exceeded 200 bytes: %d", len(got))
		}
	})
}
