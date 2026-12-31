package briefingadapt

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
	"time"
)

func TestCardLinksBriefProjection(t *testing.T) {
	links := []proto.TodoCardLink{{Label: "Search", URL: "https://example.com/search"}, {Label: "API", URL: "https://example.com/api"}}
	r := &Runner{}
	body := r.Body(&modapi.BriefSnapshot{At: time.Now(), Accept: []modapi.BriefBoardRow{{ID: "task", Asked: time.Now()}}, Asks: map[string]modapi.BriefAsk{"task": {Links: links}}}, "Brief")
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if !strings.Contains(string(raw), link.Label) || !strings.Contains(string(raw), link.URL) {
			t.Fatalf("brief lost %+v: %s", link, raw)
		}
	}
	if len(body.Accept) != 1 || len(body.Accept[0].Links) != 2 {
		t.Fatalf("brief links lost: %+v", body.Accept)
	}
}

type stubBriefPrompts struct{ rendering }

func (stubBriefPrompts) BoardRowMarkdown(_ string, n int, r modapi.BriefBoardRow) string {
	s := "**" + r.ID + "**"
	if r.Link != "" {
		s += " · [Open](" + r.Link + ")"
	}
	return s
}
func (stubBriefPrompts) BoardRowPlain(_ string, _ int, r modapi.BriefBoardRow) string { return r.ID }
func (stubBriefPrompts) OpenStageBar(string, string) string                           { return "" }
func (stubBriefPrompts) Translate(_, key string, _ map[string]any) string             { return key }

func TestBriefingCardRecommendInAppRendersAppLinkOrGuidance(t *testing.T) {
	r := &Runner{prompts: stubBriefPrompts{}}
	now := time.Now().UTC()
	const todoURL = "https://hub.example/todos/task-1"

	inspectCard := func(t *testing.T, card any) (openButtons int, acceptCallbacks int, markdownLinks int) {
		t.Helper()
		raw, err := json.Marshal(card)
		if err != nil {
			t.Fatal(err)
		}
		var root any
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatal(err)
		}
		var walk func(any)
		walk = func(node any) {
			switch v := node.(type) {
			case map[string]any:
				if v["tag"] == "markdown" {
					if content, _ := v["content"].(string); strings.Contains(content, "]("+todoURL+")") {
						markdownLinks++
					}
				}
				if v["tag"] == "button" {
					behaviors, _ := v["behaviors"].([]any)
					for _, b := range behaviors {
						bm, _ := b.(map[string]any)
						if bm["type"] == "open_url" && bm["default_url"] == todoURL {
							openButtons++
						}
						if bm["type"] == "callback" {
							val, _ := bm["value"].(map[string]any)
							if val["a"] == "accept" {
								acceptCallbacks++
							}
						}
					}
				}
				for _, child := range v {
					walk(child)
				}
			case []any:
				for _, child := range v {
					walk(child)
				}
			}
		}
		walk(root)
		return
	}

	t.Run("RecommendInApp with public URL emits one open_url button and omits duplicate inline link", func(t *testing.T) {
		snap := &modapi.BriefSnapshot{
			Lang:   "en",
			At:     now,
			Web:    "https://hub.example",
			Accept: []modapi.BriefBoardRow{{ID: "task-1", Asked: now, Link: todoURL}},
			Asks: map[string]modapi.BriefAsk{
				"task-1": {Decide: true, Recommend: "Apply fix", RecommendText: "Recommended: Apply fix", RecommendInApp: true},
			},
		}
		pages, _, _ := r.RenderCards(snap, "Brief", "", "", "Open", "https://hub.example")
		if len(pages) == 0 || pages[0].Card == nil {
			t.Fatalf("expected rendered briefing card, got %+v", pages)
		}
		openBtns, callbacks, mdLinks := inspectCard(t, pages[0].Card)
		if openBtns != 1 || callbacks != 0 || mdLinks != 0 {
			t.Fatalf("openBtns=%d acceptCallbacks=%d mdLinks=%d, want 1, 0, 0", openBtns, callbacks, mdLinks)
		}
	})

	t.Run("RecommendInApp without public URL renders plain Persona app guidance and no buttons", func(t *testing.T) {
		snap := &modapi.BriefSnapshot{
			Lang:   "en",
			At:     now,
			Accept: []modapi.BriefBoardRow{{ID: "task-1", Asked: now}},
			Asks: map[string]modapi.BriefAsk{
				"task-1": {Decide: true, Recommend: "Apply fix", RecommendText: "Recommended: Apply fix", RecommendInApp: true},
			},
		}
		pages, _, _ := r.RenderCards(snap, "Brief", "", "", "Open", "")
		if len(pages) == 0 || pages[0].Card == nil {
			t.Fatalf("expected rendered briefing card, got %+v", pages)
		}
		openBtns, callbacks, mdLinks := inspectCard(t, pages[0].Card)
		if openBtns != 0 || callbacks != 0 || mdLinks != 0 {
			t.Fatalf("openBtns=%d acceptCallbacks=%d mdLinks=%d, want 0, 0, 0", openBtns, callbacks, mdLinks)
		}
		raw, _ := json.Marshal(pages[0].Card)
		if !strings.Contains(string(raw), "Persona app") {
			t.Fatalf("missing plain Persona app guidance: %s", raw)
		}
	})

	t.Run("non-writable recommendation keeps inline link and quick-accept callback", func(t *testing.T) {
		snap := &modapi.BriefSnapshot{
			Lang:   "en",
			At:     now,
			Web:    "https://hub.example",
			Accept: []modapi.BriefBoardRow{{ID: "task-1", Asked: now, Link: todoURL}},
			Asks: map[string]modapi.BriefAsk{
				"task-1": {Decide: true, Recommend: "Hold", RecommendText: "Recommended: Hold", RecommendInApp: false},
			},
		}
		pages, _, _ := r.RenderCards(snap, "Brief", "", "", "Open", "https://hub.example")
		openBtns, callbacks, mdLinks := inspectCard(t, pages[0].Card)
		if openBtns != 0 || callbacks != 1 || mdLinks != 1 {
			t.Fatalf("openBtns=%d acceptCallbacks=%d mdLinks=%d, want 0, 1, 1", openBtns, callbacks, mdLinks)
		}
	})
}
