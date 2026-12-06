package lark

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQuestionCardShowsBoundedContextViewFallbackBeforeOptions(t *testing.T) {
	fallback := "[Review](https://example.com) " + strings.Repeat("x", maxContextFallbackRunes) + " hidden-tail"
	view, err := json.Marshal(map[string]any{"fallback": fallback, "sections": []any{map[string]any{
		"items": []any{map[string]any{"type": "text", "text": "Visual-only text"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{Kind: proto.IxQuestion, ContextView: wire.ContextViewJSON(view),
		Questions: []proto.Question{{Question: "Proceed?", Options: []proto.QuestionOption{{Label: "Wait"}}}}}
	for _, multiSelect := range []bool{false, true} {
		ix.Questions[0].MultiSelect = multiSelect
		body := interactionCard(i18n.En, ix, assistantwire.AskView{}).JSON()
		summary, option := strings.Index(body, "#91;Review"), strings.Index(body, "Wait")
		if summary < 0 || option <= summary || strings.Contains(body, "[Review]") || strings.Contains(body, "hidden-tail") || strings.Contains(body, "Visual-only text") {
			t.Fatalf("multiSelect=%v: fallback was absent, unescaped, unbounded or after the options: %s", multiSelect, body)
		}
	}
}

// A blocked screen of any size stays a card with its answer buttons: the laid-out screen and the folded raw panel
// together cannot push it past what Feishu takes (safeCard would drop the card for a "too long" one instead).
func TestScreenCardStaysWithinFeishuLimit(t *testing.T) {
	screens := map[string]string{
		"u2028": "A" + strings.Repeat(" ", 2400) + "Z",
		"cjk":   strings.Repeat("中", 2400),
		"hash":  strings.Repeat("#", 2400),
		"rules": strings.Repeat(strings.Repeat("-", 16)+"\n", 2400),
		"long":  strings.Repeat("word ", 100000),
	}
	l := i18n.En
	for name, scr := range screens {
		ix := proto.Interaction{ID: "ix_" + name, Kind: proto.IxScreen, Screen: scr}
		c := interactionCard(l, ix, assistantwire.AskView{Agent: "a", Machine: "box"})

		var card map[string]any
		if err := json.Unmarshal([]byte(c.JSON()), &card); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := len(c.JSON()); n > maxCardJSONBytes {
			t.Fatalf("%s: card is %d bytes, over %d (safeCard would drop it)", name, n, maxCardJSONBytes)
		}
		body := c.JSON()
		for _, want := range []string{"enter", "esc", "screen_text"} { // Enter, Esc, and the typed-answer form
			if !strings.Contains(body, want) {
				t.Fatalf("%s: the card lost its %q control: %s", name, want, body[:min(len(body), 200)])
			}
		}
	}
}

// A parsed dialog card keeps its question, options and form — the screen layout must not swallow it.
func TestDialogCardKeepsItsContent(t *testing.T) {
	ix := proto.Interaction{ID: "ix_d", Kind: proto.IxScreen, Secret: false,
		Dialog: &dialogwire.Dialog{Detail: "git status", Question: "Run?",
			Options: []dialogwire.Option{{Key: "1", Label: "Yes"}}}}
	c := interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "a", Machine: "box"})
	body := c.JSON()
	for _, want := range []string{"git status", "Run?", "Yes", "screen_text"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dialog card lost %q", want)
		}
	}
}

// A screen whose raw panel alone is huge, plus a URL that eats the room, still keeps its buttons.
func TestScreenCardHugeRawKeepsButtons(t *testing.T) {
	ix := proto.Interaction{ID: "ix_r", Kind: proto.IxScreen, Screen: strings.Repeat("\u2028", 2500)}
	v := assistantwire.AskView{Agent: "a", Machine: "box", OpenLabel: "Open", OpenURL: "https://example.com/" + strings.Repeat("a", 2500)}
	c := interactionCard(i18n.En, ix, v)
	if n := len(c.JSON()); n > maxCardJSONBytes {
		t.Fatalf("card is %d bytes", n)
	}
	for _, want := range []string{"enter", "esc", "screen_text"} {
		if !strings.Contains(c.JSON(), want) {
			t.Fatalf("huge-raw card lost %q", want)
		}
	}
}
