package botcard

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// hasUnescapedProseMarkdownImage reports whether s contains any unescaped Markdown image
// (`![...](...)` or `![...][...]`) outside fenced/indented code blocks, reference link
// definitions, and inline code spans, including inside link labels and Feishu inline tags.
func hasUnescapedProseMarkdownImage(s string) bool {
	lines := strings.Split(s, "\n")
	tracker := newMarkdownBlockTracker()
	for _, line := range lines {
		if tracker.step(line) || strings.TrimSpace(line) == "" || isRefLinkDefLine(line) {
			continue
		}
		if spanHasUnescapedMarkdownImage(line) {
			return true
		}
	}
	return false
}

func spanHasUnescapedMarkdownImage(s string) bool {
	if !strings.Contains(s, "![") {
		return false
	}
	for i := 0; i < len(s); {
		if end, kind := nextNonProseSpan(s, i); kind != nonProseNone {
			span := s[i:end]
			switch kind {
			case nonProseImage:
				return true
			case nonProseExplicitLink, nonProseRefLink:
				if closeBracket := findClosingBracket(span, 0); closeBracket > 0 && spanHasUnescapedMarkdownImage(span[1:closeBracket]) {
					return true
				}
			case nonProseFeishuTag:
				if gt := strings.IndexByte(span, '>'); gt > 0 {
					if closeStart := strings.LastIndex(span, "</"); closeStart > gt && spanHasUnescapedMarkdownImage(span[gt+1:closeStart]) {
						return true
					}
				}
			}
			i = end
			continue
		}
		i++
	}
	return false
}

func cardHasAnyImageOrProseMarkdownImage(els []any) bool {
	for _, raw := range els {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if m["tag"] == "img" {
			return true
		}
		switch m["tag"] {
		case "markdown", "lark_md":
			if s, ok := m["content"].(string); ok && hasUnescapedProseMarkdownImage(s) {
				return true
			}
		case "div":
			if t, ok := m["text"].(map[string]any); ok && isMarkdownTag(t["tag"]) {
				if s, ok := t["content"].(string); ok && hasUnescapedProseMarkdownImage(s) {
					return true
				}
			}
			if fields, ok := m["fields"].([]any); ok {
				for _, rf := range fields {
					if f, ok := rf.(map[string]any); ok {
						if t, ok := f["text"].(map[string]any); ok && isMarkdownTag(t["tag"]) {
							if s, ok := t["content"].(string); ok && hasUnescapedProseMarkdownImage(s) {
								return true
							}
						}
					}
				}
			}
			if extra, ok := m["extra"].(map[string]any); ok && extra["tag"] == "img" {
				return true
			}
		case "table":
			cols, _ := m["columns"].([]any)
			rows, _ := m["rows"].([]any)
			mdCols := make(map[string]bool, len(cols))
			for _, rc := range cols {
				col, ok := rc.(map[string]any)
				if !ok {
					continue
				}
				name, _ := col["name"].(string)
				if name == "" {
					continue
				}
				rawDT, exists := col["data_type"]
				if !exists || rawDT == nil {
					mdCols[name] = true
					continue
				}
				if dt, ok := rawDT.(string); ok {
					dt = strings.TrimSpace(dt)
					if dt == "" || dt == "lark_md" {
						mdCols[name] = true
					}
				}
			}
			for _, rr := range rows {
				row, ok := rr.(map[string]any)
				if !ok {
					continue
				}
				for colName := range mdCols {
					if s, ok := row[colName].(string); ok && hasUnescapedProseMarkdownImage(s) {
						return true
					}
				}
			}
		case "column_set":
			cols, _ := m["columns"].([]any)
			for _, rc := range cols {
				if col, ok := rc.(map[string]any); ok {
					if sub, ok := col["elements"].([]any); ok && cardHasAnyImageOrProseMarkdownImage(sub) {
						return true
					}
				}
			}
		case "collapsible_panel":
			if hdr, ok := m["header"].(map[string]any); ok {
				if t, ok := hdr["title"].(map[string]any); ok && isMarkdownTag(t["tag"]) {
					if s, ok := t["content"].(string); ok && hasUnescapedProseMarkdownImage(s) {
						return true
					}
				}
			}
			if sub, ok := m["elements"].([]any); ok && cardHasAnyImageOrProseMarkdownImage(sub) {
				return true
			}
		case "form", "interactive_container", "note":
			if sub, ok := m["elements"].([]any); ok && cardHasAnyImageOrProseMarkdownImage(sub) {
				return true
			}
		}
	}
	return false
}

func TestStripMarkdownImagesFixedPointRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{
			"", "!", "!!", `\!`, `\\!`, `\`, `\\`, "see ", "text ",
		}).Draw(rt, "prefix")
		carrier := rapid.SampledFrom([]string{
			"![Chart](img_v3_0123_abc)",
			"![](img_v3_0123_empty)",
			"![   ](img_v3_spaces)",
			"![!](img_v3_bang)",
			"![alt!](img_v3_altbang)",
			`![my_arch [v2] *draft* <tag> a\|b](img_v3_special)`,
			"![![inner](img_v3_in)](img_v3_out)",
			"![![](img_v3_in2)](img_v3_out2)",
			"[![badge](img_v3_badge)](https://example.com/ci)",
			"[![](img_v3_badge2)](https://example.com/ci)",
			"[![refbadge](img_v3_refbadge)][ci]",
			"![refalt][imgref]",
			"![][imgref]",
			"![ext](https://example.com/a.png)",
			"![local](/tmp/shot.png)",
			"<font color='grey'>![quoted](img_v3_quote)</font>",
			"![outer ![inner](a`b) ](img_v3_bt)`",
		}).Draw(rt, "carrier")
		suffix := rapid.SampledFrom([]string{
			"",
			" tail",
			"(img_v3_tail)",
			"[link](https://example.com)",
			"![](img_v3_next)",
			"![next](img_v3_next2)",
			"![next](img_v3_next3)(img_v3_after)",
		}).Draw(rt, "suffix")

		proseLine := prefix + carrier + suffix

		fenceCh := rapid.SampledFrom([]string{"`", "~"}).Draw(rt, "fenceCh")
		fence := strings.Repeat(fenceCh, rapid.IntRange(3, 4).Draw(rt, "fenceLen"))
		fencedBlock := strings.Join([]string{
			fence + "md",
			"![fenced](img_v3_fenced)",
			"!![](img_v3_fenced2)(img_v3_fenced3)",
			fence,
		}, "\n")

		indentedLine := "    ![indented](img_v3_indented)"

		inlineCode := rapid.SampledFrom([]string{
			"`![inline](img_v3_inline)`",
			"``![inline2](img_v3_inline2)``",
		}).Draw(rt, "inlineCode")

		doc := strings.Join([]string{
			proseLine,
			"",
			fencedBlock,
			"",
			indentedLine,
			"",
			"keep " + inlineCode + " and " + proseLine,
		}, "\n")

		once := stripMarkdownImagesFixedPoint(doc)
		twice := stripMarkdownImagesFixedPoint(once)
		if twice != once {
			rt.Fatalf("stripMarkdownImagesFixedPoint not idempotent:\ninput:\n%s\nfirst:\n%s\nsecond:\n%s", doc, once, twice)
		}
		if hasUnescapedProseMarkdownImage(once) {
			rt.Fatalf("stripMarkdownImagesFixedPoint left unescaped prose markdown image:\ninput:\n%s\noutput:\n%s", doc, once)
		}
		if !strings.Contains(once, fencedBlock) {
			rt.Fatalf("fenced code block altered:\nwant:\n%s\nin:\n%s", fencedBlock, once)
		}
		if !strings.Contains(once, indentedLine) {
			rt.Fatalf("indented code block altered:\nwant:\n%s\nin:\n%s", indentedLine, once)
		}
		if !strings.Contains(once, inlineCode) {
			rt.Fatalf("inline code span altered:\nwant:\n%s\nin:\n%s", inlineCode, once)
		}
	})
}

func TestStripImagesCard2PropertyRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seq := 0
		nextTok := func(prefix string) string {
			seq++
			return prefix + "_" + string(rune('a'+(seq%26))) + "_" + string(rune('0'+(seq%10)))
		}

		// Record exact preserved fragments that must survive stripping unchanged.
		var preservedStrings []string

		genProseWithCode := func(record bool) string {
			hasImg := rapid.Bool().Draw(rt, "hasProseImg")
			codeTok := "`![code_" + nextTok("c") + "](img_v3_code_" + nextTok("k") + ")`"
			fenceTok := "```md\n![fence_" + nextTok("f") + "](img_v3_fence_" + nextTok("k") + ")\n```"
			if record {
				preservedStrings = append(preservedStrings, codeTok)
			}
			if !hasImg {
				return "Safe text " + codeTok
			}
			if record {
				preservedStrings = append(preservedStrings, fenceTok)
			}
			snippet := rapid.SampledFrom([]string{
				"![Alt](img_v3_bad_" + nextTok("i") + ")",
				"![](img_v3_empty_" + nextTok("i") + ")",
				"[![Badge](img_v3_link_" + nextTok("i") + ")](https://example.com/doc)",
				"!![](img_v3_adv1_" + nextTok("i") + ")(img_v3_adv2_" + nextTok("i") + ")",
				"![!](img_v3_bang_" + nextTok("i") + ")[ok](https://example.com)",
				"<font color='grey'>![Note](img_v3_font_" + nextTok("i") + ")</font>",
				"![Ref][r_" + nextTok("r") + "]",
			}).Draw(rt, "imgSnippet")
			return "Intro " + snippet + " " + codeTok + "\n\n" + fenceTok
		}

		genLeaf := func() map[string]any {
			switch rapid.IntRange(0, 4).Draw(rt, "leafKind") {
			case 0: // img element (with or without alt)
				el := map[string]any{
					"tag":     "img",
					"img_key": "img_v3_elem_" + nextTok("e"),
				}
				switch rapid.IntRange(0, 2).Draw(rt, "imgAltKind") {
				case 1:
					el["alt"] = map[string]any{"tag": "plain_text", "content": "Caption " + nextTok("cap")}
				case 2:
					el["alt"] = map[string]any{"tag": "plain_text", "content": "![nested](img_v3_alt_" + nextTok("a") + ")"}
				}
				return el
			case 1: // markdown element
				return map[string]any{"tag": "markdown", "content": genProseWithCode(true)}
			case 2: // lark_md element
				return map[string]any{"tag": "lark_md", "content": genProseWithCode(true)}
			case 3: // div element with text + fields
				plainTok := "Plain ![keep_" + nextTok("p") + "](img_v3_plain_" + nextTok("k") + ")"
				preservedStrings = append(preservedStrings, plainTok)
				textTag := rapid.SampledFrom([]string{"lark_md", "markdown"}).Draw(rt, "divTextTag")
				return map[string]any{
					"tag":  "div",
					"text": map[string]any{"tag": textTag, "content": genProseWithCode(true)},
					"fields": []any{
						map[string]any{"is_short": true, "text": map[string]any{"tag": "lark_md", "content": genProseWithCode(true)}},
						map[string]any{"is_short": true, "text": map[string]any{"tag": "plain_text", "content": plainTok}},
					},
				}
			default: // callback button (always survives)
				return map[string]any{
					"tag":       "button",
					"text":      map[string]any{"tag": "plain_text", "content": "Act " + nextTok("b")},
					"behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"id": nextTok("v")}}},
				}
			}
		}

		genTable := func() map[string]any {
			optVal := "![opt_" + nextTok("o") + "](img_v3_opt_" + nextTok("k") + ")"
			txtVal := "![txt_" + nextTok("t") + "](img_v3_txt_" + nextTok("k") + ")"
			preservedStrings = append(preservedStrings, optVal, txtVal)
			return map[string]any{
				"tag": "table",
				"columns": []any{
					map[string]any{"name": "md_col", "display_name": "MD", "data_type": "lark_md"},
					map[string]any{"name": "def_col", "display_name": "Default"},
					map[string]any{"name": "opt_col", "display_name": "Options", "data_type": "options"},
					map[string]any{"name": "txt_col", "display_name": "Text", "data_type": "text"},
				},
				"rows": []any{
					map[string]any{
						"md_col":  genProseWithCode(true),
						"def_col": genProseWithCode(true),
						"opt_col": []any{map[string]any{"text": optVal, "color": "blue"}},
						"txt_col": txtVal,
					},
				},
			}
		}

		var genElements func(depth int, parent string) []any
		genElements = func(depth int, parent string) []any {
			n := rapid.IntRange(1, 3).Draw(rt, "nEls")
			out := make([]any, 0, n)
			for range n {
				maxKind := 6
				if depth >= 2 {
					maxKind = 0
				}
				kind := rapid.IntRange(0, maxKind).Draw(rt, "elKind")
				// Obey Card 2.0 nesting rules so every generated input passes ValidateCardNesting.
				if parent != "" && (kind == 2 || kind == 3 || kind == 5) {
					kind = 0
				}
				if parent == "column_set" && kind == 1 {
					kind = 0
				}
				switch kind {
				case 0:
					out = append(out, genLeaf())
				case 1: // column_set
					nCols := rapid.IntRange(1, 2).Draw(rt, "nCols")
					cols := make([]any, 0, nCols)
					for range nCols {
						cols = append(cols, map[string]any{
							"tag":      "column",
							"elements": genElements(depth+1, "column_set"),
						})
					}
					out = append(out, map[string]any{"tag": "column_set", "columns": cols})
				case 2: // collapsible_panel
					titleTag := rapid.SampledFrom([]string{"markdown", "lark_md", "plain_text"}).Draw(rt, "panelTitleTag")
					// Do not record title tokens in preservedStrings when the panel itself may be
					// pruned because all of its child elements are alt-less img nodes.
					var titleContent string
					if titleTag == "plain_text" {
						titleContent = "Title ![plain_" + nextTok("pt") + "](img_v3_pt_" + nextTok("k") + ")"
					} else {
						titleContent = genProseWithCode(false)
					}
					out = append(out, map[string]any{
						"tag":      "collapsible_panel",
						"expanded": false,
						"header": map[string]any{
							"title": map[string]any{"tag": titleTag, "content": titleContent},
						},
						"elements": genElements(depth+1, "collapsible_panel"),
					})
				case 3: // form
					out = append(out, map[string]any{
						"tag":      "form",
						"name":     nextTok("form"),
						"elements": genElements(depth+1, "form"),
					})
				case 4: // interactive_container
					out = append(out, map[string]any{
						"tag":      "interactive_container",
						"elements": genElements(depth+1, "interactive_container"),
					})
				case 5: // top-level table
					out = append(out, genTable())
				case 6: // note
					out = append(out, map[string]any{
						"tag":      "note",
						"elements": genElements(depth+1, "note"),
					})
				}
			}
			return out
		}

		rootEls := genElements(0, "")
		// Always append one non-image anchor element so the body never empties completely unless tested separately.
		if rapid.Bool().Draw(rt, "withAnchor") {
			rootEls = append(rootEls, map[string]any{"tag": "markdown", "content": "Anchor " + nextTok("anc")})
		}

		rawBytes, err := json.Marshal(map[string]any{
			"schema": "2.0",
			"body":   map[string]any{"elements": rootEls},
		})
		if err != nil {
			rt.Fatalf("marshal card: %v", err)
		}
		raw := string(rawBytes)
		if err := ValidateCardNesting(raw); err != nil {
			rt.Fatalf("generated input violates ValidateCardNesting: %v", err)
		}

		hadImages := cardHasAnyImageOrProseMarkdownImage(rootEls)
		stripped, changed := StripImages(raw)

		if !changed {
			if stripped != raw {
				rt.Fatalf("changed=false returned modified payload")
			}
			if !hadImages {
				return
			}
			// Only legal reason changed==false when hadImages==true is when stripping would empty body.elements.
			var checkDoc map[string]any
			if err := json.Unmarshal([]byte(raw), &checkDoc); err != nil {
				rt.Fatalf("unmarshal checkDoc: %v", err)
			}
			els := checkDoc["body"].(map[string]any)["elements"].([]any)
			nextEls, _ := stripImagesInElements(els)
			if len(nextEls) != 0 {
				rt.Fatalf("StripImages returned changed=false even though card had images and surviving elements:\n%s", raw)
			}
			return
		}

		// 1. Validity: ValidateCardNesting must pass on the stripped card.
		if err := ValidateCardNesting(stripped); err != nil {
			rt.Fatalf("stripped card failed ValidateCardNesting: %v\nraw=%s\nstripped=%s", err, raw, stripped)
		}

		// 2. Completeness: zero tag=="img" nodes and zero unescaped prose markdown images.
		var outDoc map[string]any
		if err := json.Unmarshal([]byte(stripped), &outDoc); err != nil {
			rt.Fatalf("stripped JSON invalid: %v", err)
		}
		outEls := outDoc["body"].(map[string]any)["elements"].([]any)
		if len(outEls) == 0 {
			rt.Fatalf("StripImages returned changed=true with empty body.elements: %s", stripped)
		}
		if cardHasAnyImageOrProseMarkdownImage(outEls) {
			rt.Fatalf("stripped card still contains image element or prose markdown image:\nraw=%s\nstripped=%s", raw, stripped)
		}

		// 3. Preservation: inline/fenced code spans, plain_text fields, and table options/text columns survive intact.
		for _, want := range preservedStrings {
			wantJSON, err := json.Marshal(want)
			if err != nil {
				rt.Fatalf("marshal preserved string: %v", err)
			}
			// Strip surrounding quotes to match inside JSON string values too.
			inner := string(wantJSON[1 : len(wantJSON)-1])
			if !strings.Contains(stripped, inner) {
				rt.Fatalf("preserved token %q lost after StripImages:\nraw=%s\nstripped=%s", want, raw, stripped)
			}
		}

		// 4. Strict Idempotency: second StripImages must return changed=false and identical JSON.
		if again, ok2 := StripImages(stripped); ok2 || again != stripped {
			rt.Fatalf("StripImages is not idempotent: ok2=%v\nfirst:  %s\nsecond: %s", ok2, stripped, again)
		}
	})
}
