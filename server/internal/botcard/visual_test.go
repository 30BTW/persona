package botcard

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDetectImageMIME(t *testing.T) {
	cases := []struct {
		name     string
		data     []byte
		wantMIME string
		wantExt  string
		wantOK   bool
	}{
		{"png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0}, "image/png", ".png", true},
		{"jpeg", []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0}, "image/jpeg", ".jpg", true},
		{"gif87", []byte("GIF87a\x01\x00"), "image/gif", ".gif", true},
		{"gif89", []byte("GIF89a\x01\x00"), "image/gif", ".gif", true},
		{"webp", []byte("RIFF\x24\x00\x00\x00WEBPVP8 "), "image/webp", ".webp", true},
		{"bmp", []byte("BM\x36\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00"), "image/bmp", ".bmp", true},
		{"bmp too short", []byte("B"), "", "", false},
		{"svg rejected", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), "", "", false},
		{"html rejected", []byte(`<html><body>hi</body></html>`), "", "", false},
		{"pdf rejected", []byte(`%PDF-1.7`), "", "", false},
		{"text rejected", []byte(`hello world`), "", "", false},
		{"empty rejected", nil, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mime, ext, ok := DetectImageMIME(tc.data)
			if ok != tc.wantOK || mime != tc.wantMIME || ext != tc.wantExt {
				t.Fatalf("DetectImageMIME = (%q, %q, %v), want (%q, %q, %v)", mime, ext, ok, tc.wantMIME, tc.wantExt, tc.wantOK)
			}
		})
	}
}

func TestValidImageKeyAndNormalizeVisualURL(t *testing.T) {
	validKeys := []string{"img_v2_abc123", "img_v3_0293_abcd-ef01"}
	for _, k := range validKeys {
		if !ValidImageKey(k) {
			t.Errorf("ValidImageKey(%q) = false, want true", k)
		}
	}
	badKeys := []string{"", "img_", "img_123", "file_v2_abc123", "img_v3_bad key", "img_v3_bad\nkey", "img_v3_bad](https://evil.test)", "img_" + strings.Repeat("a", 130)}
	for _, k := range badKeys {
		if ValidImageKey(k) {
			t.Errorf("ValidImageKey(%q) = true, want false", k)
		}
	}

	goodURLs := []struct {
		in   string
		want string
	}{
		{"https://preview.example.com/run/42?tab=ui", "https://preview.example.com/run/42?tab=ui"},
		{"http://localhost:3000/report", "http://localhost:3000/report"},
		{"https://preview.example.com/chart(v2)?q=1", "https://preview.example.com/chart%28v2%29?q=1"},
	}
	for _, tc := range goodURLs {
		got, ok := NormalizeVisualURL(tc.in)
		if !ok || got != tc.want {
			t.Errorf("NormalizeVisualURL(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}
	badURLs := []string{
		"",
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:image/png;base64,iVBORw0KGgo=",
		"file:///etc/passwd",
		"ftp://example.com/file.png",
		"https://example.com/a\r\nb",
		"https://example.com/a b",
		"https:///no-host",
		"https://example.com/" + strings.Repeat("a", maxOpenURLLen+10),
	}
	for _, u := range badURLs {
		if got, ok := NormalizeVisualURL(u); ok {
			t.Errorf("NormalizeVisualURL(%q) = (%q, true), want rejected", u, got)
		}
	}
}

func TestPanelElementsImageMetricRowsAndStripImages(t *testing.T) {
	c := NewCard("Decide: UI update", Orange, "UI update").Tag("To decide", Orange)
	c.Markdown("Approve new layout?")
	c.Buttons(
		Btn("Approve", Primary, map[string]any{"a": "accept"}),
		Overflow(map[string]any{"a": "accept"}, MenuItem{Label: "You decide", Value: map[string]any{"resp": "decide_yourself"}}),
	)
	hdrRow := MetricColumnsRow([]string{"Metric", "Before", "After"}, []int{2, 1, 1}, true)
	dataRow := MetricColumnsRow([]string{"LCP | [spoof](https://evil.test)\n`code`", "3.2s", "1.4s"}, []int{2, 1, 1}, false)
	img := ImageBlock("img_v3_0123456789", "Checkout screenshot (mobile)")
	if img == nil || hdrRow == nil || dataRow == nil {
		t.Fatalf("expected non-nil img and metric column rows")
	}
	// Attempting to nest a table or form inside PanelElements must be filtered out automatically.
	forbiddenTbl := TableBlock(
		[]TableColumn{NewTableColumn("metric", "Metric"), NewTableColumn("after", "After")},
		[]map[string]any{{"metric": "LCP", "after": "1.4s"}},
	)
	c.PanelElements("Visual evidence & details", false, forbiddenTbl, hdrRow, dataRow, img, ImageBlock("bad_key", "ignored"))

	raw := c.JSON()
	if err := ValidateOverflowActions(raw); err != nil {
		t.Fatalf("ValidateOverflowActions: %v", err)
	}
	if err := ValidateCardNesting(raw); err != nil {
		t.Fatalf("ValidateCardNesting: %v\n%s", err, raw)
	}
	if strings.Contains(raw, `"tag":"table"`) {
		t.Fatalf("PanelElements failed to filter forbidden nested table:\n%s", raw)
	}
	if strings.Contains(raw, "[spoof](https://evil.test)") {
		t.Fatalf("metric cell markdown link was not escaped:\n%s", raw)
	}
	if !strings.Contains(raw, "&#124;") || !strings.Contains(raw, "&#91;") || !strings.Contains(raw, "&#40;") || !strings.Contains(raw, "&#96;") {
		t.Fatalf("expected escaped markdown delimiters in metric cell:\n%s", raw)
	}

	// CountComponents must agree between in-memory Card and JSON round-trip.
	memCount := CountComponents(c.Body.Elements)
	var decoded struct {
		Body struct {
			Elements []any `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	jsonCount := CountComponents(decoded.Body.Elements)
	if memCount != jsonCount {
		t.Fatalf("CountComponents mismatch: in-memory=%d json=%d", memCount, jsonCount)
	}
	if jsonCount > MaxFeishuCardComponents {
		t.Fatalf("component count = %d, exceeds %d", jsonCount, MaxFeishuCardComponents)
	}

	// StripImages replaces img with safe notation markdown while preserving buttons and metric rows.
	stripped, changed := StripImages(raw)
	if !changed {
		t.Fatalf("expected StripImages changed=true")
	}
	if err := ValidateCardNesting(stripped); err != nil {
		t.Fatalf("StripImages produced invalid nesting: %v\n%s", err, stripped)
	}
	if strings.Contains(stripped, `"tag":"img"`) || strings.Contains(stripped, "img_v3_0123456789") {
		t.Fatalf("StripImages left img element behind:\n%s", stripped)
	}
	if !strings.Contains(stripped, "Checkout screenshot") || !strings.Contains(stripped, `"tag":"column_set"`) || !strings.Contains(stripped, `"tag":"button"`) {
		t.Fatalf("StripImages lost expected fallback alt, metric rows, or button:\n%s", stripped)
	}
	if _, changedAgain := StripImages(stripped); changedAgain {
		t.Fatalf("second StripImages should report changed=false")
	}
}

func TestValidateCardNestingAndStripImagesEmptyContainers(t *testing.T) {
	// Nested table inside collapsible_panel must fail ValidateCardNesting.
	badNestedTable := `{"schema":"2.0","body":{"elements":[{"tag":"collapsible_panel","expanded":false,"elements":[{"tag":"table","columns":[],"rows":[]}]}]}}`
	if err := ValidateCardNesting(badNestedTable); err == nil {
		t.Fatalf("expected ValidateCardNesting to reject table inside collapsible_panel")
	}

	// Nested form inside column_set must fail ValidateCardNesting.
	badNestedForm := `{"schema":"2.0","body":{"elements":[{"tag":"column_set","columns":[{"tag":"column","elements":[{"tag":"form","elements":[{"tag":"markdown","content":"x"}]}]}]}]}}`
	if err := ValidateCardNesting(badNestedForm); err == nil {
		t.Fatalf("expected ValidateCardNesting to reject form inside column_set")
	}

	// Top-level table (outside containers) is valid.
	topTableCard := NewCard("Top table", Blue, "Top table")
	topTableCard.Body.Elements = append(topTableCard.Body.Elements, TableBlock(
		[]TableColumn{NewTableColumn("metric", "Metric"), NewTableColumn("after", "After")},
		[]map[string]any{{"metric": "LCP", "after": "1.1s"}},
	))
	if err := ValidateCardNesting(topTableCard.JSON()); err != nil {
		t.Fatalf("top-level table should be valid: %v", err)
	}

	// StripImages on a collapsible_panel containing ONLY an alt-less img prunes the empty panel.
	panelOnlyAltless := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"Headline"},{"tag":"collapsible_panel","expanded":false,"elements":[{"tag":"img","img_key":"img_v3_altless_001"}]}]}}`
	stripped, changed := StripImages(panelOnlyAltless)
	if !changed {
		t.Fatalf("expected changed=true for panelOnlyAltless")
	}
	if strings.Contains(stripped, `"collapsible_panel"`) || strings.Contains(stripped, `"tag":"img"`) {
		t.Fatalf("empty collapsible_panel was not pruned:\n%s", stripped)
	}
	if err := ValidateCardNesting(stripped); err != nil {
		t.Fatalf("stripped panelOnlyAltless failed ValidateCardNesting: %v\n%s", err, stripped)
	}

	// StripImages on a column_set with one alt-less img column and one button column prunes only the empty column.
	mixedColSet := `{"schema":"2.0","body":{"elements":[{"tag":"column_set","columns":[{"tag":"column","elements":[{"tag":"img","img_key":"img_v3_altless_002"}]},{"tag":"column","elements":[{"tag":"button","text":{"tag":"plain_text","content":"Approve"}}]}]}]}}`
	strippedCol, changed := StripImages(mixedColSet)
	if !changed {
		t.Fatalf("expected changed=true for mixedColSet")
	}
	if strings.Contains(strippedCol, `"tag":"img"`) || !strings.Contains(strippedCol, `"Approve"`) {
		t.Fatalf("unexpected mixedColSet strip result:\n%s", strippedCol)
	}
	if err := ValidateCardNesting(strippedCol); err != nil {
		t.Fatalf("stripped mixedColSet failed ValidateCardNesting: %v\n%s", err, strippedCol)
	}

	// StripImages on a column_set containing ONLY an alt-less img prunes the entire column_set.
	onlyImgColSet := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"Headline"},{"tag":"column_set","columns":[{"tag":"column","elements":[{"tag":"img","img_key":"img_v3_altless_003"}]}]}]}}`
	strippedOnlyCol, changed := StripImages(onlyImgColSet)
	if !changed {
		t.Fatalf("expected changed=true for onlyImgColSet")
	}
	if strings.Contains(strippedOnlyCol, `"column_set"`) {
		t.Fatalf("empty column_set was not pruned:\n%s", strippedOnlyCol)
	}
	if err := ValidateCardNesting(strippedOnlyCol); err != nil {
		t.Fatalf("stripped onlyImgColSet failed ValidateCardNesting: %v\n%s", err, strippedOnlyCol)
	}

	// Card whose body contains ONLY an alt-less img returns changed=false so caller falls back cleanly.
	bodyOnlyImg := `{"schema":"2.0","body":{"elements":[{"tag":"img","img_key":"img_v3_altless_004"}]}}`
	if _, ok := StripImages(bodyOnlyImg); ok {
		t.Fatalf("expected StripImages to return changed=false when body would become empty")
	}
}

func TestStripImagesEmbeddedMarkdownAndTable(t *testing.T) {
	t.Run("strips markdown and lark_md elements div fields panel title and table lark_md cells", func(t *testing.T) {
		card := map[string]any{
			"schema": "2.0",
			"body": map[string]any{
				"elements": []any{
					map[string]any{
						"tag":     "markdown",
						"content": "Before ![Chart](img_v3_bad_1) and ![](img_v3_bad_2) plus <font color='grey'>![Quoted](img_v3_bad_q)</font>",
					},
					map[string]any{
						"tag":     "lark_md",
						"content": "Inline ref ![Diagram][dref] and ![][dref2]",
					},
					map[string]any{
						"tag":  "div",
						"text": map[string]any{"tag": "lark_md", "content": "Div text ![Shot](img_v3_div_1)"},
						"fields": []any{
							map[string]any{"is_short": true, "text": map[string]any{"tag": "markdown", "content": "Field ![Icon](img_v3_div_2)"}},
							map[string]any{"is_short": true, "text": map[string]any{"tag": "plain_text", "content": "Plain ![Keep](img_v3_plain)"}},
						},
					},
					map[string]any{
						"tag":      "collapsible_panel",
						"expanded": false,
						"header": map[string]any{
							"title": map[string]any{"tag": "markdown", "content": "Panel ![Header](img_v3_hdr_1)"},
						},
						"elements": []any{
							map[string]any{
								"tag": "interactive_container",
								"elements": []any{
									map[string]any{"tag": "markdown", "content": "Nested ![Inner](img_v3_inner_1)"},
								},
							},
						},
					},
					map[string]any{
						"tag": "note",
						"elements": []any{
							map[string]any{"tag": "lark_md", "content": "Note ![Badge](img_v3_note_1)"},
						},
					},
					map[string]any{
						"tag": "table",
						"columns": []any{
							map[string]any{"name": "md_col", "display_name": "Markdown", "data_type": "lark_md"},
							map[string]any{"name": "default_col", "display_name": "Default"},
							map[string]any{"name": "opt_col", "display_name": "Status", "data_type": "options"},
							map[string]any{"name": "text_col", "display_name": "Text", "data_type": "text"},
							map[string]any{"name": "num_col", "display_name": "Num", "data_type": "number"},
						},
						"rows": []any{
							map[string]any{
								"md_col":      "See ![CellA](img_v3_tbl_1) and ![](img_v3_tbl_2)",
								"default_col": "Default ![CellB](img_v3_tbl_3)",
								"opt_col":     []any{map[string]any{"text": "![OptTag](img_v3_opt)", "color": "green"}},
								"text_col":    "Literal ![TextCol](img_v3_text)",
								"num_col":     "![NumCol](img_v3_num)",
							},
						},
					},
				},
			},
		}
		rawBytes, err := json.Marshal(card)
		if err != nil {
			t.Fatalf("marshal card: %v", err)
		}
		raw := string(rawBytes)
		if err := ValidateCardNesting(raw); err != nil {
			t.Fatalf("input nesting invalid: %v", err)
		}

		stripped, changed := StripImages(raw)
		if !changed {
			t.Fatalf("expected changed=true")
		}
		if err := ValidateCardNesting(stripped); err != nil {
			t.Fatalf("stripped card failed ValidateCardNesting: %v\n%s", err, stripped)
		}

		// Stripped image keys must be gone from markdown/div/panel/note/table-lark_md.
		for _, bad := range []string{
			"img_v3_bad_1", "img_v3_bad_2", "img_v3_bad_q",
			"dref", "dref2",
			"img_v3_div_1", "img_v3_div_2",
			"img_v3_hdr_1", "img_v3_inner_1", "img_v3_note_1",
			"img_v3_tbl_1", "img_v3_tbl_2", "img_v3_tbl_3",
		} {
			if strings.Contains(stripped, bad) {
				t.Fatalf("expected %q to be stripped from card:\n%s", bad, stripped)
			}
		}

		// Safe fallbacks (alt text and [image]) must be present.
		for _, want := range []string{
			"Before Chart and [image] plus <font color='grey'>Quoted</font>",
			"Inline ref Diagram and [image]",
			"Div text Shot",
			"Field Icon",
			"Panel Header",
			"Nested Inner",
			"Note Badge",
			"See CellA and [image]",
			"Default CellB",
		} {
			if !strings.Contains(stripped, want) {
				t.Fatalf("expected %q in stripped card:\n%s", want, stripped)
			}
		}

		// Non-markdown fields (plain_text, options, text, number) must stay verbatim.
		for _, keep := range []string{
			"Plain ![Keep](img_v3_plain)",
			"![OptTag](img_v3_opt)",
			"Literal ![TextCol](img_v3_text)",
			"![NumCol](img_v3_num)",
		} {
			if !strings.Contains(stripped, keep) {
				t.Fatalf("expected non-markdown value %q to stay verbatim:\n%s", keep, stripped)
			}
		}

		// Strict idempotency on second call.
		if again, ok2 := StripImages(stripped); ok2 || again != stripped {
			t.Fatalf("second StripImages should be a no-op: ok2=%v\nfirst:  %s\nsecond: %s", ok2, stripped, again)
		}
	})

	t.Run("preserves fenced indented and inline code blocks and options columns without changes", func(t *testing.T) {
		mdWithCodeOnly := strings.Join([]string{
			"Check inline `![code](img_v3_inline)` and ``![double](img_v3_inline2)``.",
			"",
			"```md",
			"![fenced](img_v3_fenced)",
			"```",
			"",
			"~~~",
			"![tilde](img_v3_tilde)",
			"~~~",
			"",
			"    ![indented](img_v3_indented)",
		}, "\n")
		card := map[string]any{
			"schema": "2.0",
			"body": map[string]any{
				"elements": []any{
					map[string]any{"tag": "markdown", "content": mdWithCodeOnly},
					map[string]any{
						"tag": "table",
						"columns": []any{
							map[string]any{"name": "status", "display_name": "Status", "data_type": "options"},
							map[string]any{"name": "notes", "display_name": "Notes", "data_type": "lark_md"},
						},
						"rows": []any{
							map[string]any{
								"status": []any{map[string]any{"text": "![code](img_v3_opt)", "color": "blue"}},
								"notes":  "Use `![code](img_v3_cell_code)` here",
							},
						},
					},
				},
			},
		}
		rawBytes, err := json.Marshal(card)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		raw := string(rawBytes)
		out, changed := StripImages(raw)
		if changed || out != raw {
			t.Fatalf("expected changed=false when only code spans and options contain image syntax; got changed=%v\n%s", changed, out)
		}
	})

	t.Run("nested link carrier and adversarial carriers converge in one StripImages call", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want string
		}{
			{
				name: "image inside explicit link with alt",
				in:   "[![alt](img_v3_bad)](https://example.com)",
				want: "[alt](https://example.com)",
			},
			{
				name: "empty-alt image inside explicit link",
				in:   "[![](img_v3_bad)](https://example.com)",
				want: "[image](https://example.com)",
			},
			{
				name: "image inside reference link",
				in:   "[![alt](img_v3_bad)][ref]",
				want: "[alt][ref]",
			},
			{
				name: "adversarial leading bang before empty-alt image and trailing parens",
				in:   "!![](img_v3_1)(img_v3_2)",
				want: `\![image](img_v3_2)`,
			},
			{
				name: "adversarial leading bang before alt image and trailing parens",
				in:   "!![x](img_v3_1)(img_v3_2)",
				want: "!x(img_v3_2)",
			},
			{
				name: "adversarial bang alt immediately before explicit link preserves link",
				in:   "![!](img_v3_1)[click](https://example.com)",
				want: `\![click](https://example.com)`,
			},
			{
				name: "nested image inside image alt",
				in:   "![![inner](img_v3_1)](img_v3_2)",
				want: "inner",
			},
			{
				name: "multi-pass backtick-unbalancing adversarial carrier",
				in:   "![outer ![inner](a`b) ](img_v3_2)`",
				want: "outer inner`",
			},
			{
				name: "escapes markdown delimiters inside alt text",
				in:   `![my_arch [v2] *draft* <tag> a\|b](img_v3_bad)`,
				want: "my&#95;arch &#91;v2&#93; &#42;draft&#42; &#60;tag&#62; a&#124;b",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rawBytes, err := json.Marshal(map[string]any{
					"schema": "2.0",
					"body": map[string]any{
						"elements": []any{
							map[string]any{"tag": "markdown", "content": tc.in},
						},
					},
				})
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				stripped, changed := StripImages(string(rawBytes))
				if !changed {
					t.Fatalf("expected changed=true for %q", tc.in)
				}
				var decoded struct {
					Body struct {
						Elements []struct {
							Content string `json:"content"`
						} `json:"elements"`
					} `json:"body"`
				}
				if err := json.Unmarshal([]byte(stripped), &decoded); err != nil {
					t.Fatalf("unmarshal stripped: %v", err)
				}
				if len(decoded.Body.Elements) != 1 || decoded.Body.Elements[0].Content != tc.want {
					t.Fatalf("got content %q, want %q", decoded.Body.Elements[0].Content, tc.want)
				}
				if again, ok2 := StripImages(stripped); ok2 || again != stripped {
					t.Fatalf("not idempotent for %q: ok2=%v again=%s", tc.in, ok2, again)
				}
			})
		}
	})

	t.Run("plain card without images returns changed=false", func(t *testing.T) {
		c := NewCard("Plain", Blue, "Plain").
			Markdown("Just prose and a [link](https://example.com).").
			Note("Footer text")
		raw := c.JSON()
		if out, changed := StripImages(raw); changed || out != raw {
			t.Fatalf("expected changed=false on plain card, got changed=%v out=%s", changed, out)
		}
	})

	t.Run("legacy top-level elements card strips embedded markdown images", func(t *testing.T) {
		raw := `{"elements":[{"tag":"div","text":{"tag":"lark_md","content":"Legacy ![Pic](img_v3_legacy)"}}]}`
		stripped, changed := StripImages(raw)
		if !changed {
			t.Fatalf("expected changed=true for legacy card")
		}
		if strings.Contains(stripped, "img_v3_legacy") || !strings.Contains(stripped, "Legacy Pic") {
			t.Fatalf("unexpected legacy strip result: %s", stripped)
		}
		if again, ok2 := StripImages(stripped); ok2 || again != stripped {
			t.Fatalf("legacy card not idempotent: ok2=%v", ok2)
		}
	})
}
