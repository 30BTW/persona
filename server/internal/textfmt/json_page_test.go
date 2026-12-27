package textfmt

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

type bytePageEnvelope struct {
	Format     string `json:"format"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset"`
	TotalBytes int    `json:"total_bytes"`
	Complete   bool   `json:"complete"`
	Data       string `json:"data"`
}

// rebuildJSONPages follows next_offset and concatenates data until complete,
// mirroring the model's reconstruction path.
func rebuildJSONPages(t *testing.T, text string, maxBytes int, offset int) string {
	t.Helper()
	var joined strings.Builder
	seen := map[int]bool{}
	for {
		if seen[offset] {
			t.Fatalf("offset %d revisited; continuation did not advance", offset)
		}
		seen[offset] = true
		raw := JSONBytePage(text, offset, maxBytes, "persona_settings", "appearance.ui_placements")
		if !utf8.ValidString(raw) {
			t.Fatalf("page is not valid UTF-8 at offset %d", offset)
		}
		var page bytePageEnvelope
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatalf("page at offset %d is not valid JSON: %v\n%s", offset, err, raw)
		}
		if len(raw) > maxBytes {
			t.Fatalf("page at offset %d is %d bytes, over cap %d", offset, len(raw), maxBytes)
		}
		if page.TotalBytes != len(text) {
			t.Fatalf("total_bytes = %d, want %d", page.TotalBytes, len(text))
		}
		if page.Offset != offset {
			t.Fatalf("page offset = %d, want %d", page.Offset, offset)
		}
		joined.WriteString(page.Data)
		if page.Complete {
			if page.NextOffset != len(text) {
				t.Fatalf("final next_offset = %d, want %d", page.NextOffset, len(text))
			}
			return joined.String()
		}
		if page.NextOffset <= offset {
			t.Fatalf("next_offset %d did not advance from %d", page.NextOffset, offset)
		}
		offset = page.NextOffset
	}
}

func TestJSONBytePageReconstructsLargeJSONExactly(t *testing.T) {
	// Synthetic >70 KiB layout-shaped value with multibyte content so chunk
	// boundaries can split a rune.
	entry := strings.Repeat("slot_visibility_", 20) + "色" + strings.Repeat("x", 200)
	var b strings.Builder
	b.WriteString(`{"format":"entries","surfaces":{"main":{"regions":[`)
	for i := 0; i < 400; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"region_`)
		b.WriteString(strings.Repeat("a", 12))
		b.WriteString(`_` + strings.Repeat("0123456789", 4) + `","rows":["`)
		b.WriteString(entry)
		b.WriteString(`"]}`)
	}
	b.WriteString(`]}}}`)
	text := b.String()
	if len(text) <= 70*1024 {
		t.Fatalf("fixture must exceed 70 KiB, got %d", len(text))
	}
	if !json.Valid([]byte(text)) {
		t.Fatal("fixture is not valid JSON")
	}

	for _, maxBytes := range []int{4096, 48 * 1024} {
		got := rebuildJSONPages(t, text, maxBytes, 0)
		if got != text {
			t.Fatalf("reconstruction at cap %d differs (%d vs %d bytes)", maxBytes, len(got), len(text))
		}
		if !json.Valid([]byte(got)) {
			t.Fatalf("reconstructed text at cap %d is not valid JSON", maxBytes)
		}
	}
}

func TestJSONBytePagePreservesOffsetAndEnd(t *testing.T) {
	text := `{"a":"` + strings.Repeat("é", 5000) + `"}`
	first := JSONBytePage(text, 0, 2048, "persona_settings", "")
	var page bytePageEnvelope
	if err := json.Unmarshal([]byte(first), &page); err != nil {
		t.Fatal(err)
	}
	if page.Complete || page.NextOffset == 0 || page.NextOffset >= len(text) {
		t.Fatalf("unexpected first page: %+v", page)
	}
	// An offset inside a rune is snapped to a rune boundary and data matches the range.
	mid := page.NextOffset + 1
	snapped := JSONBytePage(text, mid, 2048, "", "")
	var p2 bytePageEnvelope
	if err := json.Unmarshal([]byte(snapped), &p2); err != nil {
		t.Fatal(err)
	}
	if p2.Offset < page.NextOffset {
		t.Fatalf("offset moved backwards: page1=%d got=%d", page.NextOffset, p2.Offset)
	}
	if !utf8.ValidString(text[p2.Offset:]) {
		t.Fatal("snapped offset does not start at a rune boundary")
	}
	if p2.NextOffset <= p2.Offset || text[p2.Offset:p2.NextOffset] != p2.Data {
		t.Fatal("data does not match the advertised byte range")
	}

	// Past-the-end offset returns a valid empty final page.
	end := JSONBytePage(text, len(text)+99, 2048, "", "")
	var last bytePageEnvelope
	if err := json.Unmarshal([]byte(end), &last); err != nil {
		t.Fatal(err)
	}
	if !last.Complete || last.Offset != len(text) || last.NextOffset != len(text) || last.Data != "" {
		t.Fatalf("bad end page: %+v", last)
	}
}

func TestJSONBytePageKeepsSmallText(t *testing.T) {
	text := `{"ok":true}`
	if got := JSONBytePage(text, 0, 4096, "x", ""); got != text {
		t.Fatalf("small text changed: %q", got)
	}
}

func TestJSONBytePageHonorsOffsetOnSmallText(t *testing.T) {
	text := `{"ok":true,"n":1}`
	// Positive continuation offset must page even though the whole value fits.
	got := JSONBytePage(text, 4, 4096, "x", "")
	var page bytePageEnvelope
	if err := json.Unmarshal([]byte(got), &page); err != nil {
		t.Fatalf("offset page is not JSON: %v\n%s", err, got)
	}
	if page.Offset != 4 || page.Data != text[4:] || !page.Complete {
		t.Fatalf("unexpected page for offset 4: %+v", page)
	}

	// An offset at/after the end is a valid empty final page.
	end := JSONBytePage(text, len(text), 4096, "x", "")
	var last bytePageEnvelope
	if err := json.Unmarshal([]byte(end), &last); err != nil {
		t.Fatal(err)
	}
	if !last.Complete || last.Data != "" || last.NextOffset != len(text) {
		t.Fatalf("bad end page: %+v", last)
	}
}

type fullBytePageEnvelope struct {
	Format     string `json:"format"`
	Tool       string `json:"tool"`
	Key        string `json:"key"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset"`
	TotalBytes int    `json:"total_bytes"`
	Complete   bool   `json:"complete"`
	Data       string `json:"data"`
	Notice     string `json:"notice"`
}

func TestJSONBytePageKeepsMetadataOnCompleteShortTail(t *testing.T) {
	text := `{"v":"` + strings.Repeat("a", 300) + `"}`
	// Final tail is shorter than jsonBytePageMinPayload (256), but fits completely with full metadata.
	tailOffset := len(text) - 50
	raw := JSONBytePage(text, tailOffset, 4096, "persona_settings", "appearance.ui_placements")
	var page fullBytePageEnvelope
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		t.Fatalf("tail page invalid JSON: %v\n%s", err, raw)
	}
	if !page.Complete || page.Offset != tailOffset || page.NextOffset != len(text) || page.Data != text[tailOffset:] {
		t.Fatalf("unexpected tail page slice: %+v", page)
	}
	if page.Tool != "persona_settings" || page.Key != "appearance.ui_placements" || page.Notice == "" {
		t.Fatalf("metadata dropped on complete short tail: tool=%q key=%q notice=%q", page.Tool, page.Key, page.Notice)
	}

	// Past-the-end continuation also retains metadata when it fits.
	endRaw := JSONBytePage(text, len(text), 4096, "persona_settings", "appearance.ui_placements")
	var endPage fullBytePageEnvelope
	if err := json.Unmarshal([]byte(endRaw), &endPage); err != nil {
		t.Fatalf("end page invalid JSON: %v\n%s", err, endRaw)
	}
	if !endPage.Complete || endPage.Data != "" || endPage.Tool != "persona_settings" || endPage.Key != "appearance.ui_placements" || endPage.Notice == "" {
		t.Fatalf("metadata dropped on empty end page: %+v", endPage)
	}

	// When notice does not fit with the complete tail but tool+key does, keep tool+key rather than stripping all metadata.
	withMetaOnly := len(marshalJSONBytePage(text, tailOffset, len(text), len(text), jsonBytePageMeta{
		notice: false, tool: "persona_settings", key: "appearance.ui_placements",
	}))
	tightRaw := JSONBytePage(text, tailOffset, withMetaOnly, "persona_settings", "appearance.ui_placements")
	var tight fullBytePageEnvelope
	if err := json.Unmarshal([]byte(tightRaw), &tight); err != nil {
		t.Fatalf("tight tail page invalid JSON: %v\n%s", err, tightRaw)
	}
	if !tight.Complete || tight.Data != text[tailOffset:] || tight.Tool != "persona_settings" || tight.Key != "appearance.ui_placements" || tight.Notice != "" {
		t.Fatalf("expected tool+key preserved without notice on tight cap %d, got %+v", withMetaOnly, tight)
	}
}

func TestJSONBytePageNeverEmitsNonAdvancingIncompletePage(t *testing.T) {
	// Multibyte / escaped runes make the first rune cost 3–6 JSON bytes beyond the empty envelope skeleton.
	for _, tc := range []struct {
		name string
		text string
	}{
		{"cjk", `{"s":"` + strings.Repeat("色", 100) + `"}`},
		{"escaped control", `"` + strings.Repeat(`\u0000`, 50) + `"`},
		{"ascii", `{"s":"` + strings.Repeat("x", 300) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for maxBytes := 2; maxBytes <= 220; maxBytes++ {
				raw := JSONBytePage(tc.text, 0, maxBytes, "persona_settings", "appearance.ui_placements")
				if !json.Valid([]byte(raw)) {
					t.Fatalf("cap %d produced invalid JSON: %q", maxBytes, raw)
				}
				if len(raw) > maxBytes {
					t.Fatalf("cap %d exceeded budget (%d bytes): %q", maxBytes, len(raw), raw)
				}
				if raw == "{}" {
					continue
				}
				var page fullBytePageEnvelope
				if err := json.Unmarshal([]byte(raw), &page); err != nil {
					t.Fatalf("cap %d unmarshal: %v", maxBytes, err)
				}
				if page.Format == jsonBytePageFormat && !page.Complete && page.NextOffset <= page.Offset {
					t.Fatalf("cap %d emitted non-advancing incomplete page: %+v", maxBytes, page)
				}
			}
		})
	}
}

func TestRapidJSONBytePageProgressAndMetadata(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		body := rapid.StringOf(rapid.SampledFrom([]rune{'a', 'b', '"', '\\', '\n', '色', 'é', '\x01'})).Draw(rt, "body")
		encoded, err := json.Marshal(body)
		if err != nil {
			rt.Fatal(err)
		}
		text := string(encoded)
		offset := rapid.IntRange(-4, len(text)+4).Draw(rt, "offset")
		maxBytes := rapid.IntRange(2, 2048).Draw(rt, "maxBytes")
		label := rapid.SampledFrom([]string{"", "persona_settings"}).Draw(rt, "label")
		key := rapid.SampledFrom([]string{"", "appearance.ui_placements"}).Draw(rt, "key")

		raw := JSONBytePage(text, offset, maxBytes, label, key)
		if !utf8.ValidString(raw) || !json.Valid([]byte(raw)) {
			rt.Fatalf("invalid UTF-8/JSON for offset=%d cap=%d: %q", offset, maxBytes, raw)
		}
		if len(raw) > maxBytes {
			rt.Fatalf("exceeded maxBytes=%d: got %d bytes", maxBytes, len(raw))
		}
		if raw == text || raw == "{}" {
			return
		}
		var page fullBytePageEnvelope
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			rt.Fatalf("unmarshal envelope: %v", err)
		}
		if page.Format != jsonBytePageFormat {
			rt.Fatalf("unexpected format %q", page.Format)
		}
		if page.TotalBytes != len(text) {
			rt.Fatalf("total_bytes=%d, want %d", page.TotalBytes, len(text))
		}
		if page.Offset < 0 || page.NextOffset < page.Offset || page.NextOffset > len(text) {
			rt.Fatalf("invalid bounds [%d,%d) for total=%d", page.Offset, page.NextOffset, len(text))
		}
		if page.Data != text[page.Offset:page.NextOffset] {
			rt.Fatalf("data mismatch for [%d,%d)", page.Offset, page.NextOffset)
		}
		if !page.Complete && page.NextOffset <= page.Offset {
			rt.Fatalf("non-advancing incomplete page at offset=%d cap=%d: %+v", offset, maxBytes, page)
		}
		if page.Complete {
			fullWithMeta := marshalJSONBytePage(text, page.Offset, len(text), len(text), jsonBytePageMeta{
				notice: true, tool: label, key: key,
			})
			if len(fullWithMeta) <= maxBytes {
				if page.Tool != label || page.Key != key || page.Notice == "" {
					rt.Fatalf("complete page dropped metadata even though full envelope (%d bytes) fits cap %d: %+v", len(fullWithMeta), maxBytes, page)
				}
			}
		}
	})
}
