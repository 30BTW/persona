package botcard

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestStripLinkButtonsDropsEmptiedContainersAndHandlesInteractiveContainer(t *testing.T) {
	t.Run("drops collapsible_panel emptied by link removal", func(t *testing.T) {
		raw := `{"schema":"2.0","body":{"elements":[` +
			`{"tag":"markdown","content":"Summary"},` +
			`{"tag":"collapsible_panel","expanded":false,"elements":[` +
			`{"tag":"column_set","columns":[{"tag":"column","elements":[` +
			`{"tag":"button","text":{"tag":"plain_text","content":"Open"},"behaviors":[{"type":"open_url","default_url":"https://example.invalid/doc"}]}` +
			`]}]}]}` +
			`]}}`
		if err := ValidateCardNesting(raw); err != nil {
			t.Fatalf("input nesting invalid: %v", err)
		}
		stripped, ok := StripLinkButtons(raw)
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false, want true")
		}
		if err := ValidateCardNesting(stripped); err != nil {
			t.Fatalf("stripped card failed ValidateCardNesting: %v\ncard=%s", err, stripped)
		}
		if strings.Contains(stripped, "collapsible_panel") || strings.Contains(stripped, "open_url") {
			t.Fatalf("expected emptied collapsible_panel and open_url to be removed: %s", stripped)
		}
		if !strings.Contains(stripped, "Summary") {
			t.Fatalf("expected prose markdown to survive: %s", stripped)
		}
	})

	t.Run("drops form emptied by link removal", func(t *testing.T) {
		raw := `{"schema":"2.0","body":{"elements":[` +
			`{"tag":"markdown","content":"Header note"},` +
			`{"tag":"form","name":"f1","elements":[` +
			`{"tag":"button","text":{"tag":"plain_text","content":"External"},"url":"https://example.invalid/form"}` +
			`]}` +
			`]}}`
		if err := ValidateCardNesting(raw); err != nil {
			t.Fatalf("input nesting invalid: %v", err)
		}
		stripped, ok := StripLinkButtons(raw)
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false, want true")
		}
		if err := ValidateCardNesting(stripped); err != nil {
			t.Fatalf("stripped card failed ValidateCardNesting: %v\ncard=%s", err, stripped)
		}
		if strings.Contains(stripped, `"tag":"form"`) || strings.Contains(stripped, "https://example.invalid/form") {
			t.Fatalf("expected emptied form and open_url button to be removed: %s", stripped)
		}
	})

	t.Run("strips open_url button nested inside interactive_container and drops when emptied", func(t *testing.T) {
		raw := `{"schema":"2.0","body":{"elements":[` +
			`{"tag":"markdown","content":"Body text"},` +
			`{"tag":"interactive_container","elements":[` +
			`{"tag":"button","text":{"tag":"plain_text","content":"Docs"},"behaviors":[{"type":"open_url","default_url":"https://example.invalid/docs"}]}` +
			`]},` +
			`{"tag":"interactive_container","elements":[` +
			`{"tag":"markdown","content":"Keep me"},` +
			`{"tag":"button","text":{"tag":"plain_text","content":"More"},"multi_url":{"url":"https://example.invalid/more"}}` +
			`]}` +
			`]}}`
		if err := ValidateCardNesting(raw); err != nil {
			t.Fatalf("input nesting invalid: %v", err)
		}
		stripped, ok := StripLinkButtons(raw)
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false, want true")
		}
		if err := ValidateCardNesting(stripped); err != nil {
			t.Fatalf("stripped card failed ValidateCardNesting: %v\ncard=%s", err, stripped)
		}
		if strings.Contains(stripped, "open_url") || strings.Contains(stripped, "multi_url") {
			t.Fatalf("open_url button inside interactive_container survived: %s", stripped)
		}
		if !strings.Contains(stripped, "Keep me") {
			t.Fatalf("non-link child inside interactive_container was lost: %s", stripped)
		}
	})

	t.Run("strips LinkRow interactive_container open_url behavior while preserving prose", func(t *testing.T) {
		c := NewCard("Board", Blue, "Board").
			LinkRow("https://example.invalid/item/42", "**Task 42** · Waiting")
		raw := c.JSON()
		if err := ValidateCardNesting(raw); err != nil {
			t.Fatalf("input nesting invalid: %v", err)
		}
		stripped, ok := StripLinkButtons(raw)
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false for LinkRow card, want true")
		}
		if err := ValidateCardNesting(stripped); err != nil {
			t.Fatalf("stripped LinkRow card failed ValidateCardNesting: %v\ncard=%s", err, stripped)
		}
		if strings.Contains(stripped, "open_url") || strings.Contains(stripped, "example.invalid") {
			t.Fatalf("LinkRow open_url behavior survived stripping: %s", stripped)
		}
		if !strings.Contains(stripped, "Task 42") {
			t.Fatalf("LinkRow prose content was lost: %s", stripped)
		}
		if again, ok2 := StripLinkButtons(stripped); ok2 || again != stripped {
			t.Fatalf("second StripLinkButtons on LinkRow card was not a no-op: ok=%v", ok2)
		}
	})

	t.Run("preserves callback behavior on interactive_container when removing open_url behavior", func(t *testing.T) {
		raw := `{"schema":"2.0","body":{"elements":[` +
			`{"tag":"interactive_container","behaviors":[` +
			`{"type":"callback","value":{"a":"open","id":"1"}},` +
			`{"type":"open_url","default_url":"https://example.invalid/1"}` +
			`],"elements":[{"tag":"markdown","content":"Row 1"}]}` +
			`]}}`
		stripped, ok := StripLinkButtons(raw)
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false, want true")
		}
		if err := ValidateCardNesting(stripped); err != nil {
			t.Fatalf("stripped card failed ValidateCardNesting: %v", err)
		}
		if strings.Contains(stripped, "open_url") {
			t.Fatalf("open_url behavior remained: %s", stripped)
		}
		if !strings.Contains(stripped, `"type":"callback"`) || !strings.Contains(stripped, "Row 1") {
			t.Fatalf("callback behavior or content lost: %s", stripped)
		}
	})

	t.Run("returns false when stripping removes all top-level body elements", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
		}{
			{
				name: "single link row button",
				raw:  NewCard("Only Link", Blue, "Only Link").Link("Open", "https://example.invalid/only").JSON(),
			},
			{
				name: "collapsible panel with only link button",
				raw: `{"schema":"2.0","body":{"elements":[` +
					`{"tag":"collapsible_panel","expanded":false,"elements":[` +
					`{"tag":"button","text":{"tag":"plain_text","content":"Open"},"behaviors":[{"type":"open_url","default_url":"https://example.invalid/p"}]}` +
					`]}]}}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				out, ok := StripLinkButtons(tc.raw)
				if ok || out != tc.raw {
					t.Fatalf("StripLinkButtons(%s) = (ok=%v, out=%s), want (false, unchanged)", tc.name, ok, out)
				}
			})
		}
	})
}

func cardHasOpenURL(els []any) bool {
	for _, raw := range els {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if isOpenURLButton(m) {
			return true
		}
		if behs, ok := m["behaviors"].([]any); ok {
			for _, rb := range behs {
				if b, ok := rb.(map[string]any); ok && b["type"] == "open_url" {
					return true
				}
			}
		}
		switch m["tag"] {
		case "column_set":
			cols, _ := m["columns"].([]any)
			for _, rc := range cols {
				if col, ok := rc.(map[string]any); ok {
					if sub, ok := col["elements"].([]any); ok && cardHasOpenURL(sub) {
						return true
					}
				}
			}
		case "collapsible_panel", "form", "interactive_container":
			if sub, ok := m["elements"].([]any); ok && cardHasOpenURL(sub) {
				return true
			}
		}
	}
	return false
}

func collectCardMarkers(els []any, out *[]string) {
	for _, raw := range els {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch m["tag"] {
		case "markdown":
			if s, ok := m["content"].(string); ok {
				*out = append(*out, "md:"+s)
			}
		case "button":
			if !isOpenURLButton(m) {
				if txt, ok := m["text"].(map[string]any); ok {
					if s, ok := txt["content"].(string); ok {
						*out = append(*out, "cb:"+s)
					}
				}
			}
		case "column_set":
			cols, _ := m["columns"].([]any)
			for _, rc := range cols {
				if col, ok := rc.(map[string]any); ok {
					if sub, ok := col["elements"].([]any); ok {
						collectCardMarkers(sub, out)
					}
				}
			}
		case "collapsible_panel", "form", "interactive_container":
			if sub, ok := m["elements"].([]any); ok {
				collectCardMarkers(sub, out)
			}
		}
	}
}

func TestStripLinkButtonsPropertyValidNestingAndPreservation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seq := 0
		nextID := func(prefix string) string {
			seq++
			return prefix + "_" + string(rune('a'+(seq%26))) + "_" + string(rune('0'+(seq%10)))
		}

		genLeaf := func() map[string]any {
			switch rapid.IntRange(0, 4).Draw(rt, "leafKind") {
			case 0:
				return map[string]any{"tag": "markdown", "content": nextID("md")}
			case 1:
				return map[string]any{
					"tag":       "button",
					"text":      map[string]any{"tag": "plain_text", "content": nextID("cb")},
					"behaviors": []any{map[string]any{"type": "callback", "value": map[string]any{"id": nextID("v")}}},
				}
			case 2:
				return map[string]any{
					"tag":       "button",
					"text":      map[string]any{"tag": "plain_text", "content": nextID("lnk")},
					"behaviors": []any{map[string]any{"type": "open_url", "default_url": "https://example.invalid/" + nextID("u")}},
				}
			case 3:
				return map[string]any{
					"tag":  "button",
					"text": map[string]any{"tag": "plain_text", "content": nextID("url")},
					"url":  "https://example.invalid/" + nextID("u"),
				}
			default:
				return map[string]any{
					"tag":       "button",
					"text":      map[string]any{"tag": "plain_text", "content": nextID("murl")},
					"multi_url": map[string]any{"url": "https://example.invalid/" + nextID("u")},
				}
			}
		}

		var genElements func(depth int, parent string) []any
		genElements = func(depth int, parent string) []any {
			n := rapid.IntRange(1, 3).Draw(rt, "nEls")
			out := make([]any, 0, n)
			for range n {
				maxKind := 4
				if depth >= 2 {
					maxKind = 0
				}
				kind := rapid.IntRange(0, maxKind).Draw(rt, "elKind")
				// Respect Feishu Card 2.0 nesting rules so every generated input passes ValidateCardNesting.
				if parent != "" && (kind == 2 || kind == 3) {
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
					out = append(out, map[string]any{
						"tag":      "collapsible_panel",
						"expanded": false,
						"elements": genElements(depth+1, "collapsible_panel"),
					})
				case 3: // form
					out = append(out, map[string]any{
						"tag":      "form",
						"name":     nextID("form"),
						"elements": genElements(depth+1, "form"),
					})
				case 4: // interactive_container
					el := map[string]any{
						"tag":      "interactive_container",
						"elements": genElements(depth+1, "interactive_container"),
					}
					switch rapid.IntRange(0, 3).Draw(rt, "icBehavior") {
					case 1:
						el["behaviors"] = []any{map[string]any{"type": "open_url", "default_url": "https://example.invalid/" + nextID("row")}}
					case 2:
						el["behaviors"] = []any{map[string]any{"type": "callback", "value": map[string]any{"a": nextID("act")}}}
					case 3:
						el["behaviors"] = []any{
							map[string]any{"type": "callback", "value": map[string]any{"a": nextID("act")}},
							map[string]any{"type": "open_url", "default_url": "https://example.invalid/" + nextID("row")},
						}
					}
					out = append(out, el)
				}
			}
			return out
		}

		rootEls := genElements(0, "")
		rawBytes, err := json.Marshal(map[string]any{
			"schema": "2.0",
			"body":   map[string]any{"elements": rootEls},
		})
		if err != nil {
			rt.Fatalf("marshal generated card: %v", err)
		}
		raw := string(rawBytes)
		if err := ValidateCardNesting(raw); err != nil {
			rt.Fatalf("generated input violates ValidateCardNesting: %v", err)
		}

		var wantMarkers []string
		collectCardMarkers(rootEls, &wantMarkers)
		hadOpenURL := cardHasOpenURL(rootEls)

		stripped, ok := StripLinkButtons(raw)
		if !hadOpenURL || len(wantMarkers) == 0 {
			if ok || stripped != raw {
				rt.Fatalf("expected (raw, false) when hadOpenURL=%v len(wantMarkers)=%d, got ok=%v stripped=%s", hadOpenURL, len(wantMarkers), ok, stripped)
			}
			return
		}
		if !ok {
			rt.Fatalf("expected ok=true when card has open_url and surviving content; raw=%s", raw)
		}
		if err := ValidateCardNesting(stripped); err != nil {
			rt.Fatalf("stripped card violates ValidateCardNesting: %v\nraw=%s\nstripped=%s", err, raw, stripped)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(stripped), &doc); err != nil {
			rt.Fatalf("stripped JSON invalid: %v", err)
		}
		body, _ := doc["body"].(map[string]any)
		gotEls, _ := body["elements"].([]any)
		if len(gotEls) == 0 {
			rt.Fatalf("StripLinkButtons returned ok=true with empty body.elements: %s", stripped)
		}
		if cardHasOpenURL(gotEls) {
			rt.Fatalf("open_url survived StripLinkButtons:\nraw=%s\nstripped=%s", raw, stripped)
		}
		var gotMarkers []string
		collectCardMarkers(gotEls, &gotMarkers)
		if len(gotMarkers) != len(wantMarkers) {
			rt.Fatalf("non-link elements changed: got %v want %v", gotMarkers, wantMarkers)
		}
		for i := range wantMarkers {
			if gotMarkers[i] != wantMarkers[i] {
				rt.Fatalf("marker[%d] = %q, want %q", i, gotMarkers[i], wantMarkers[i])
			}
		}
		if again, ok2 := StripLinkButtons(stripped); ok2 || again != stripped {
			rt.Fatalf("StripLinkButtons is not idempotent: ok2=%v", ok2)
		}
	})
}
