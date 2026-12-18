package botcard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func rawMsg(s string) *json.RawMessage {
	r := json.RawMessage(s)
	return &r
}

func TestViewFeishuSkipsHiddenAndBound(t *testing.T) {
	// A section hidden by a literal false is dropped.
	v := &wire.View{
		Fallback: "f",
		Sections: []wire.Section{{
			Visible: rawMsg("false"),
			Items:   []wire.Component{{Type: wire.ComponentMetric, Label: "a", Value: "1"}},
		}},
	}
	if els := ViewFeishuElements(v); len(els) != 0 {
		t.Fatalf("hidden section must be skipped, got %v", els)
	}

	// An expression-bound visibility cannot be evaluated: skip.
	v = &wire.View{
		Fallback: "f",
		Sections: []wire.Section{{Items: []wire.Component{{
			Type:    wire.ComponentMetric,
			Label:   "a",
			Value:   "1",
			Visible: rawMsg(`{"$expr":["gt",1,0]}`),
		}}}},
	}
	if els := ViewFeishuElements(v); len(els) != 0 {
		t.Fatalf("expr visibility must be skipped, got %v", els)
	}

	// A stat whose value is an $expr binding is not rendered as a fake dash.
	v = &wire.View{
		Fallback: "f",
		Sections: []wire.Section{{Items: []wire.Component{{
			Type: wire.ComponentStatGrid,
			Stats: []wire.Stat{{
				Label:    "动态",
				Value:    "",
				Bindings: wire.ExprBindings{"value": json.RawMessage(`{"$expr":["add",1,2]}`)},
			}},
		}}}},
	}
	if c := ViewFeishuCard(v); c != nil {
		t.Fatalf("bound stat grid must be skipped, got %s", c.JSON())
	}

	// A component with a bind reference is skipped.
	v = &wire.View{
		Fallback: "f",
		Sections: []wire.Section{{Items: []wire.Component{{
			Type: wire.ComponentText, Text: "x", Bind: "model.title",
		}}}},
	}
	if els := ViewFeishuElements(v); len(els) != 0 {
		t.Fatalf("bound component must be skipped, got %v", els)
	}
}

func TestViewFeishuTitleOnlyUnsupportedSectionOmitsTitle(t *testing.T) {
	v := parseTestView(t, `{"fallback":"f","sections":[{"title":"图","items":[{"type":"html","html":"<b>x</b>"}]}]}`)
	if els := ViewFeishuElements(v); len(els) != 0 {
		t.Fatalf("title-only unsupported section must produce nothing, got %v", els)
	}
}

func TestViewFeishuChartFidelity(t *testing.T) {
	base := func(extra string) string {
		return `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"line","series":[` + extra + `]}]}]}`
	}
	// dual axis
	raw := base(`{"points":[{"label":"a","value":1}],"axis":"right"}`)
	if c := ViewFeishuCard(parseTestView(t, raw)); c != nil {
		t.Fatalf("dual-axis chart must be skipped: %s", c.JSON())
	}
	// mixed series kinds
	raw = `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"line","series":[
		{"name":"a","kind":"line","points":[{"label":"a","value":1}]},
		{"name":"b","kind":"bar","points":[{"label":"a","value":2}]}]}]}]}`
	if c := ViewFeishuCard(parseTestView(t, raw)); c != nil {
		t.Fatalf("mixed-kind chart must be skipped: %s", c.JSON())
	}
	// missing point (gap) must not be connected
	raw = base(`{"points":[{"label":"a","value":1},{"label":"b","value":0,"missing":true},{"label":"c","value":3}]}`)
	if c := ViewFeishuCard(parseTestView(t, raw)); c != nil {
		t.Fatalf("gapped chart must be skipped: %s", c.JSON())
	}
	// reference line not representable by ChartBlock
	raw = `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"line","reference_lines":[{"value":5}],"series":[{"points":[{"label":"a","value":1}]}]}]}]}`
	if c := ViewFeishuCard(parseTestView(t, raw)); c != nil {
		t.Fatalf("reference-line chart must be skipped: %s", c.JSON())
	}
	// a plain faithful chart still compiles and carries the unit in a caption.
	raw = `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"bar","unit":"%","series":[{"points":[{"label":"a","value":1}]}]}]}]}`
	c := ViewFeishuCard(parseTestView(t, raw))
	if c == nil || !strings.Contains(c.JSON(), `"tag":"chart"`) || !strings.Contains(c.JSON(), "单位：%") {
		t.Fatalf("faithful chart with unit missing: %v", c)
	}
}

func TestPersonaViewPartsBlockRulesAndEscaping(t *testing.T) {
	view := func(n int) string {
		return "```persona-view\n{\"title\":\"v\",\"fallback\":\"fb" + string(rune('a'+n)) +
			"\",\"sections\":[{\"items\":[{\"type\":\"metric\",\"label\":\"k\",\"value\":\"" + string(rune('0'+n)) + "\"}]}]}\n```"
	}
	var md strings.Builder
	for i := 0; i < 4; i++ {
		md.WriteString("答案\n" + view(i) + "\n")
	}
	parts := PersonaViewParts(md.String())
	if len(parts) != PersonaViewPartsMax {
		t.Fatalf("four blocks must yield %d parts, got %d", PersonaViewPartsMax, len(parts))
	}

	// unclosed fence is not compiled even if its JSON is complete
	unclosed := "```persona-view\n" + `{"fallback":"fb","sections":[{"items":[{"type":"metric","label":"k","value":"1"}]}]}`
	if parts := PersonaViewParts(unclosed); len(parts) != 0 {
		t.Fatalf("unclosed fence must be skipped, got %d", len(parts))
	}

	// fallback is escaped for the markdown degradation path
	inject := "```persona-view\n" +
		`{"fallback":"<at id=all> & <script>x</script>","sections":[{"items":[{"type":"metric","label":"k","value":"1"}]}]}` + "\n```"
	parts = PersonaViewParts(inject)
	if len(parts) != 1 {
		t.Fatalf("expected one part, got %d", len(parts))
	}
	if strings.Contains(parts[0].Text, "<at") || strings.Contains(parts[0].Text, "<script>") {
		t.Fatalf("fallback not escaped: %q", parts[0].Text)
	}
}

func TestAnswerFallbackTextTail(t *testing.T) {
	if got := AnswerFallbackText("body", false, true, "cut", "foot"); got != "body" {
		t.Fatalf("non-last must be unchanged: %q", got)
	}
	got := AnswerFallbackText("body", true, true, "cut", "foot")
	if !strings.Contains(got, "body") || !strings.Contains(got, "cut") || !strings.Contains(got, "foot") {
		t.Fatalf("last fallback missing tail: %q", got)
	}
}
