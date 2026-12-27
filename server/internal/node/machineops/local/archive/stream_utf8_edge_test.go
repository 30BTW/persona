package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestTruncateLinkTargetPreservesUTF8(t *testing.T) {
	// 3-byte UTF-8 runes ('中' = 0xe4 0xb8 0xad): 512 % 3 == 2, so raw byte slicing splits a rune.
	for _, prefix := range []string{"", "a", "ab", "🚀"} {
		target := prefix + strings.Repeat("中", 200)
		got := truncateLinkTarget(target)
		if len(got) > maxArchiveLinkTargetBytes {
			t.Fatalf("prefix %q: len(got) = %d, exceeds %d", prefix, len(got), maxArchiveLinkTargetBytes)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("prefix %q: truncated link target is invalid UTF-8 (len=%d)", prefix, len(got))
		}
		if !strings.HasPrefix(target, got) {
			t.Fatalf("prefix %q: truncated link target is not a prefix of original", prefix)
		}
		if len(got) < maxArchiveLinkTargetBytes-utf8.UTFMax {
			t.Fatalf("prefix %q: truncated link target unnecessarily short (%d bytes)", prefix, len(got))
		}
	}

	// End-to-end via tar listing.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	longLink := "a/" + strings.Repeat("文档", 100)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "link",
		Typeflag: tar.TypeSymlink,
		Linkname: longLink,
		Mode:     0o777,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "links.tar")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	entries, _, err := ListEntries(context.Background(), f, st, "links.tar", "tar")
	if err != nil {
		t.Fatalf("ListEntries: %v", err)
	}
	if len(entries) != 1 || !entries[0].Symlink {
		t.Fatalf("entries = %+v, want 1 symlink", entries)
	}
	if !utf8.ValidString(entries[0].LinkTarget) || len(entries[0].LinkTarget) > maxArchiveLinkTargetBytes {
		t.Fatalf("tar symlink LinkTarget invalid UTF-8 or too long: len=%d valid=%v", len(entries[0].LinkTarget), utf8.ValidString(entries[0].LinkTarget))
	}
}

func TestSingleCompressedInnerNameAlwaysOpenable(t *testing.T) {
	for _, tc := range []struct {
		base   string
		format string
		header string
		want   string
	}{
		{"report.txt.gz", "gz", "", "report.txt"},
		{"C:.gz", "gz", "", "content"},
		{"d:.zst", "zst", "", "content"},
		{"a\\b.gz", "gz", "", "content"},
		{".gz", "gz", "", "content"},
		{"foo.gz", "gz", "dir/ok.log", "ok.log"},
		{"C:.gz", "gz", "C:", "content"},
	} {
		got := singleCompressedInnerName(tc.base, tc.format, tc.header)
		if got != tc.want {
			t.Errorf("singleCompressedInnerName(%q, %q, %q) = %q, want %q", tc.base, tc.format, tc.header, got, tc.want)
		}
		if _, ok := ValidateRequestedEntry(got); !ok {
			t.Errorf("ValidateRequestedEntry(%q) = false for singleCompressedInnerName(%q, %q, %q)", got, tc.base, tc.format, tc.header)
		}
	}

	// End-to-end: a gzip file named "C:.gz" without a header name must list an openable entry.
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write([]byte("payload-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "C:.gz")
	if err := os.WriteFile(p, gzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	entries, _, err := ListEntries(context.Background(), f, st, "C:.gz", "gz")
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListEntries = (%+v, %v), want 1 entry", entries, err)
	}
	reqEntry, ok := ValidateRequestedEntry(entries[0].Path)
	if !ok {
		t.Fatalf("listed entry %q rejected by ValidateRequestedEntry", entries[0].Path)
	}
	f2, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := OpenEntryStream(context.Background(), f2, p, "rev1", st, "gz", reqEntry)
	if err != nil {
		_ = f2.Close()
		t.Fatalf("OpenEntryStream(%q): %v", reqEntry, err)
	}
	var cache Cache
	defer cache.CloseAll()
	chunk, err := cache.ReadChunk(stream, 64)
	if err != nil {
		t.Fatalf("ReadChunk: %v", err)
	}
	if string(chunk.Data) != "payload-bytes" || !chunk.EOF {
		t.Fatalf("chunk = (%q, eof=%v), want (%q, true)", string(chunk.Data), chunk.EOF, "payload-bytes")
	}
}

func TestReadChunkAndSkipToEdgeCases(t *testing.T) {
	writeGZ := func(t *testing.T, name string, payload []byte) (string, os.FileInfo) {
		t.Helper()
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		if _, err := gw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return p, st
	}

	assertInvalidEntry := func(t *testing.T, err error) {
		t.Helper()
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeArchiveInvalidEntry {
			t.Fatalf("err = %v, want rpc.Error with code %q", err, proto.CodeArchiveInvalidEntry)
		}
	}

	t.Run("SkipTo rejects negative offset", func(t *testing.T) {
		p, st := writeGZ(t, "hello.txt.gz", []byte("hello world"))
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		s, err := OpenEntryStream(context.Background(), f, p, "r1", st, "gz", "hello.txt")
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		defer s.Close()
		assertInvalidEntry(t, s.SkipTo(-1))
	})

	t.Run("ReadChunk rejects negative wantLen without panicking", func(t *testing.T) {
		p, st := writeGZ(t, "hello.txt.gz", []byte("hello world"))
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		s, err := OpenEntryStream(context.Background(), f, p, "r1", st, "gz", "hello.txt")
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		var cache Cache
		defer cache.CloseAll()
		_, err = cache.ReadChunk(s, -5)
		assertInvalidEntry(t, err)
		if cache.Len() != 0 {
			t.Fatalf("cache.Len() = %d, want 0 after error", cache.Len())
		}
	})

	t.Run("ReadChunk zero-length probe preserves non-zero offset", func(t *testing.T) {
		p, st := writeGZ(t, "hello.txt.gz", []byte("hello world"))
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		s, err := OpenEntryStream(context.Background(), f, p, "r1", st, "gz", "hello.txt")
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := s.SkipTo(6); err != nil {
			s.Close()
			t.Fatalf("SkipTo(6): %v", err)
		}
		var cache Cache
		defer cache.CloseAll()
		probe, err := cache.ReadChunk(s, 0)
		if err != nil {
			t.Fatalf("ReadChunk(0): %v", err)
		}
		if probe.Offset != 6 || probe.EOF || probe.StreamID == "" {
			t.Fatalf("probe = (offset=%d eof=%v streamID=%q), want (6, false, non-empty)", probe.Offset, probe.EOF, probe.StreamID)
		}
		resumed := cache.Take(probe.StreamID, p, "r1", "hello.txt", 6)
		if resumed == nil {
			t.Fatal("failed to resume cached stream at offset 6")
		}
		rest, err := cache.ReadChunk(resumed, 32)
		if err != nil {
			t.Fatalf("ReadChunk(32): %v", err)
		}
		if string(rest.Data) != "world" || rest.Offset != 6 || !rest.EOF {
			t.Fatalf("rest = (%q offset=%d eof=%v), want (%q, 6, true)", string(rest.Data), rest.Offset, rest.EOF, "world")
		}
	})

	t.Run("ReadChunk zero-length probe marks empty unknown-size stream SizeKnown at EOF", func(t *testing.T) {
		p, st := writeGZ(t, "empty.txt.gz", nil)
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		s, err := OpenEntryStream(context.Background(), f, p, "r1", st, "gz", "empty.txt")
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		var cache Cache
		defer cache.CloseAll()
		probe, err := cache.ReadChunk(s, 0)
		if err != nil {
			t.Fatalf("ReadChunk(0): %v", err)
		}
		if !probe.EOF || !probe.SizeKnown || probe.Size != 0 || probe.StreamID != "" {
			t.Fatalf("empty probe = (eof=%v sizeKnown=%v size=%d streamID=%q), want (true, true, 0, \"\")",
				probe.EOF, probe.SizeKnown, probe.Size, probe.StreamID)
		}
	})
}

func TestRapidArchiveLinkTargetAndSingleCompressedNames(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. Valid UTF-8 link targets (with optional NUL bytes) always truncate cleanly on a UTF-8 boundary.
		pieces := rapid.SliceOfN(
			rapid.SampledFrom([]string{"a", "中", "🚀", "é", "/", "\x00", "hello-world"}),
			1, 250,
		).Draw(rt, "pieces")
		rawTarget := strings.Join(pieces, "")
		gotTarget := truncateLinkTarget(rawTarget)
		if len(gotTarget) > maxArchiveLinkTargetBytes {
			rt.Fatalf("len(gotTarget) = %d > %d", len(gotTarget), maxArchiveLinkTargetBytes)
		}
		if strings.IndexByte(gotTarget, 0) >= 0 {
			rt.Fatalf("gotTarget still contains NUL")
		}
		if !utf8.ValidString(gotTarget) {
			rt.Fatalf("gotTarget is invalid UTF-8 for valid UTF-8 input")
		}

		// 2. Every singleCompressedInnerName output must be accepted by ValidateRequestedEntry.
		format := rapid.SampledFrom([]string{"gz", "bz2", "xz", "zst"}).Draw(rt, "format")
		base := rapid.SampledFrom([]string{
			"file." + format, "C:." + format, "a\\b." + format, "." + format, ".." + format,
			"...gz", "dir/sub." + format, "x\x00y." + format, "a//b." + format, "normal-1.txt." + format,
		}).Draw(rt, "base")
		header := rapid.SampledFrom([]string{
			"", "inner.txt", "C:", "dir/sub.log", "a\\b\\c.txt", "../escape", "x\x00y", ".", "..", "foo/",
		}).Draw(rt, "header")
		inner := singleCompressedInnerName(base, format, header)
		if clean, ok := ValidateRequestedEntry(inner); !ok || clean != inner {
			rt.Fatalf("singleCompressedInnerName(%q, %q, %q) = %q failed ValidateRequestedEntry", base, format, header, inner)
		}
	})
}
