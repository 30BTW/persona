package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGuardToolResultPreservesHeadTailAndErrors(t *testing.T) {
	full := "HEADER: report\n" +
		strings.Repeat("filler line 0123456789\n", 500) +
		"ERROR: upstream returned 503\n" +
		strings.Repeat("more filler 9876543210\n", 500) +
		"FINAL LINK: https://example.com/pr/77\n"

	res := proto.TextResult(full, false)
	guardToolResultWithLimit("kb_search", &res, 4096)
	if res.IsError {
		t.Fatal("ordinary text truncation changed a successful result to an error")
	}
	got := res.Content[0].Text
	if len(got) > 4096 || !utf8.ValidString(got) {
		t.Fatalf("guarded result exceeded limit or invalid UTF-8: len=%d valid=%v", len(got), utf8.ValidString(got))
	}
	for _, want := range []string{"HEADER: report", "kb_search truncated: kept head+tail", "ERROR: upstream returned 503", "FINAL LINK: https://example.com/pr/77"} {
		if !strings.Contains(got, want) {
			t.Fatalf("guarded result missing %q:\n%s", want, got)
		}
	}

	// Meta search tools keep valid JSON untouched.
	searchRes := proto.TextResult(full, false)
	guardToolResultWithLimit("persona_tools_search", &searchRes, 4096)
	if searchRes.Content[0].Text != full {
		t.Fatal("persona_tools_search must be exempt from text head+tail truncation")
	}
}

func TestGuardJSONPageByteBoundaries(t *testing.T) {
	t.Setenv("PERSONA_MCP_PLAIN", "")
	t.Setenv("PERSONA_MCP_MAX_RESULT_BYTES", "")
	const budget = 48 * 1024
	const start = `{"rows":[{"label":"` + "caf\u00e9" + `","value":"`
	const end = `"}],"next":"next-page"}`
	for _, size := range []int{budget - 1, budget, budget + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			full := start + strings.Repeat("a", size-len(start)-len(end)) + end
			res := proto.TextResult(full, false)
			guardToolResult("repositories_list", &res)
			got := res.Content[0].Text
			if size <= budget {
				if res.IsError || got != full || !json.Valid([]byte(got)) {
					t.Fatalf("changed a %d-byte page within budget", size)
				}
				return
			}
			if !res.IsError || len(got) > budget || strings.ContainsAny(got, "{}") || strings.Contains(got, "next-page") {
				t.Fatalf("expected a bounded error without page data, got %.240q", got)
			}
			for _, want := range []string{
				fmt.Sprintf("original %d bytes", size), fmt.Sprintf("compacted %d bytes", size),
				fmt.Sprintf("maximum %d bytes", budget), "Retry", "smaller limit",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
		})
	}
}

func TestGuardJSONPageCompactsNestedValuesLosslessly(t *testing.T) {
	t.Setenv("PERSONA_MCP_PLAIN", "")
	const depth = 32
	nested := strings.Repeat(`{"child":`, depth) + `{"value":1.2300,"text":"two  words"}` + strings.Repeat("}", depth)
	full := `{"rows":[` + nested + `,{"id":"last"}],"next":"next-page"}`
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(full), "", "  "); err != nil {
		t.Fatal(err)
	}
	res := proto.TextResult(pretty.String(), false)
	guardToolResultWithLimit("phone_photos_recent", &res, len(full))
	got := res.Content[0].Text
	var page struct {
		Rows []json.RawMessage
		Next string
	}
	if err := json.Unmarshal([]byte(got), &page); err != nil {
		t.Fatal(err)
	}
	if res.IsError || got != full || len(page.Rows) != 2 || page.Next != "next-page" {
		t.Fatalf("compaction changed the page: %.240q", got)
	}
}

func TestGuardJSONPageSharedTextBudget(t *testing.T) {
	t.Setenv("PERSONA_MCP_PLAIN", "")
	const note = "Saved snapshot."
	const page = `{"rows":["two  words"],"next":"next-page"}`
	const pretty = `{ "rows": ["two  words"], "next": "next-page" }`
	image := proto.Content{Type: "image", MimeType: "image/png", Data: strings.Repeat("A", 1024)}
	for _, tc := range []struct {
		name   string
		budget int
		want   string
	}{
		{"exact total stays unchanged", len(note) + len(pretty), pretty},
		{"one extra byte triggers compaction", len(note) + len(pretty) - 1, page},
		{"compacted total fits exactly", len(note) + len(page), page},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := proto.ToolResult{Content: []proto.Content{{Type: "text", Text: note}, image, {Text: pretty}}}
			guardToolResultWithLimit("repositories_list", &res, tc.budget)
			want := []proto.Content{{Type: "text", Text: note}, image, {Text: tc.want}}
			if res.IsError || !slices.Equal(res.Content, want) {
				t.Fatalf("unexpected result with a %d-byte text budget: %+v", tc.budget, res)
			}
		})
	}
}

func TestGuardJSONPageRejectsWholeResult(t *testing.T) {
	t.Setenv("PERSONA_MCP_PLAIN", "")
	const budget = 512
	const note = "Saved snapshot."
	const small = `{"rows":["record"],"next":"next-page"}`
	text := func(s string) proto.Content { return proto.Content{Type: "text", Text: s} }
	page := func(size int) string {
		return strings.Replace(small, "record", strings.Repeat("x", size-len(small))+"record", 1)
	}
	large := page(budget + 1)
	for _, tc := range []struct {
		name     string
		blocks   []proto.Content
		keepNote bool
		reason   string
	}{
		{"only the sum exceeds the limit", []proto.Content{text(note), text(page(budget - len(note) + 1))}, true, "compacted 513 bytes"},
		{"oversized source note", []proto.Content{text(strings.Repeat("[saved] ", budget)), text(small)}, false, "JSON page too large"},
		{"note leaves no room for error", []proto.Content{text(strings.Repeat("s", budget-1)), text(small)}, false, "JSON page too large"},
		{"oversized middle page", []proto.Content{text(small), text(large), text(small)}, false, "JSON page too large"},
		{"malformed middle page", []proto.Content{text(small), text(large[:budget]), text(small)}, false, "Invalid JSON"},
		{"plain text", []proto.Content{text(strings.Repeat("record ", budget))}, false, "Invalid JSON"},
		{"image and text", []proto.Content{{Type: "image", Data: "image-data"}, text(large)}, false, "JSON page too large"},
		{"implicit text", []proto.Content{{Text: large}}, false, "JSON page too large"},
		{"compacted page one byte over", []proto.Content{text("  " + large)}, false, "original 515 bytes, compacted 513 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := proto.ToolResult{Content: tc.blocks}
			guardToolResultWithLimit("repositories_list", &res, budget)
			blocks := res.Content
			if tc.keepNote {
				if len(blocks) != 2 || blocks[0] != text(note) {
					t.Fatalf("missing source note: %+v", blocks)
				}
				blocks = blocks[1:]
			}
			if !res.IsError || len(blocks) != 1 || blocks[0].Type != "text" {
				t.Fatalf("expected a single error after any source note: %+v", res)
			}
			total := 0
			for _, block := range res.Content {
				total += len(block.Text)
			}
			msg := blocks[0].Text
			if total > budget || !strings.Contains(msg, tc.reason) || !strings.Contains(msg, "maximum 512 bytes") ||
				!strings.Contains(msg, "smaller limit") || strings.ContainsAny(msg, `{}[]"`) ||
				strings.Contains(msg, "record") || strings.Contains(msg, "next-page") {
				t.Fatalf("unexpected %d-byte error: %.240q", total, msg)
			}
		})
	}
}

func TestGuardJSONPagePreservesErrorsAndPlainMode(t *testing.T) {
	t.Setenv("PERSONA_MCP_PLAIN", "")
	full := strings.Repeat("upstream failure ", minMCPMaxResultBytes)
	res := proto.ErrorResult("unavailable", full, 7)
	guardToolResultWithLimit("task_list", &res, minMCPMaxResultBytes)
	if !res.IsError || res.Content[0].Text != full || res.ErrorKind != "unavailable" || res.RetryAfter != 7 {
		t.Fatal("changed an upstream error")
	}
	res = proto.TextResult(`{"rows":[`+full, false)
	guardToolResultWithLimit("task_list", &res, minMCPMaxResultBytes)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "Invalid JSON") || strings.Contains(res.Content[0].Text, "upstream") {
		t.Fatal("leaked a malformed oversized page")
	}
	t.Setenv("PERSONA_MCP_PLAIN", "1")
	page := `{"rows":["` + full + `"]}`
	res = proto.TextResult(page, false)
	guardToolResultWithLimit("task_list", &res, minMCPMaxResultBytes)
	if res.IsError || res.Content[0].Text != page {
		t.Fatal("plain mode changed a page")
	}
}
