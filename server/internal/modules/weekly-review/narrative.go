package weeklyreview

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The review's narrative (docs/assistant/weekly-review.md "Highlights, next steps and scripts"): from the pages the
// server built and the week's digests, the owner's model writes the highlights, what to do first next week and what
// Persona says over each page. The pages' numbers and items stay as built; an answer that does not read leaves the
// review as the numbers alone.

const (
	narrativeTimeout = 3 * time.Minute
	narrativeTokens  = 2500
	highlightsMax    = 6
	nextMax          = 5
	itemTextMax      = 400
	scriptMax        = 1500
)

// narrative is the model's answer.
type narrative struct {
	Highlights []narrativeItem   `json:"highlights"`
	Next       []narrativeItem   `json:"next"`
	Scripts    map[string]string `json:"scripts"`
}

type narrativeItem struct {
	Text   string `json:"text"`
	Detail string `json:"detail"`
}

// narrativeInput is what the model reads: the pages without the rhythm grid, and the days' points.
type narrativeInput struct {
	Pages   []narrativePage `json:"pages"`
	Digests []narrativeDay  `json:"digests"`
}

type narrativePage struct {
	Kind     string            `json:"kind"`
	Title    string            `json:"title"`
	Lead     string            `json:"lead,omitempty"`
	Items    []narrativeLine   `json:"items,omitempty"`
	More     int               `json:"more,omitempty"`
	Measures []narrativeNumber `json:"measures,omitempty"`
}

type narrativeLine struct {
	Text    string `json:"text"`
	Detail  string `json:"detail,omitempty"`
	Project string `json:"project,omitempty"`
}

type narrativeNumber struct {
	Label string `json:"label"`
	Value int    `json:"value"`
}

type narrativeDay struct {
	Date   string `json:"date"`
	Points string `json:"points"`
}

// narrate adds the highlights and next pages and every page's script, or answers pages as they are when the model
// cannot be asked or its answer does not read.
func (s *service) narrate(ctx context.Context, l i18n.Lang, pages []assistantwire.WeeklyReviewPage, days []digest) []assistantwire.WeeklyReviewPage {
	in := narrativeInput{Pages: make([]narrativePage, 0, len(pages)), Digests: []narrativeDay{}}
	for _, p := range pages {
		np := narrativePage{Kind: string(p.Kind), Title: p.Title, Lead: p.Lead, More: p.More}
		for _, it := range p.Items {
			np.Items = append(np.Items, narrativeLine{Text: it.Text, Detail: it.Detail, Project: it.Project})
		}
		for _, m := range p.Measures {
			np.Measures = append(np.Measures, narrativeNumber{Label: m.Label, Value: m.Value})
		}
		in.Pages = append(in.Pages, np)
	}
	for _, d := range days {
		if d.Text != "" {
			in.Digests = append(in.Digests, narrativeDay{Date: d.Date, Points: d.Text})
		}
	}
	user, _ := json.Marshal(in) // strings and numbers only: never fails
	cctx, cancel := context.WithTimeout(ctx, narrativeTimeout)
	defer cancel()
	answer, err := s.port.Summarize(cctx, prompts.RenderWeeklyReviewNarrative(prompts.WeeklyReviewPrompt{Language: languageName(l), Assistant: s.port.AssistantName(ctx)}), string(user), narrativeTokens)
	if err != nil {
		s.logf("narrative: %v", err)
		return pages
	}
	n, ok := readNarrative(answer)
	if !ok {
		s.logf("narrative: the model's answer is not the JSON asked for (%d bytes)", len(answer))
		return pages
	}
	return withNarrative(l, pages, n)
}

// readNarrative reads the model's JSON, tolerating a code fence or words around it.
func readNarrative(answer string) (narrative, bool) {
	var n narrative
	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if start < 0 || end <= start || json.Unmarshal([]byte(answer[start:end+1]), &n) != nil {
		return narrative{}, false
	}
	return n, len(n.Highlights)+len(n.Next)+len(n.Scripts) > 0
}

// withNarrative puts the highlights after the summary and the next steps before the sources, and each page's script
// on it.
func withNarrative(l i18n.Lang, pages []assistantwire.WeeklyReviewPage, n narrative) []assistantwire.WeeklyReviewPage {
	t := func(key string) string { return i18n.T(l, "weekly-review."+key) }
	listed := func(kind assistantwire.WeeklyReviewPageKind, title string, items []narrativeItem, most int) (assistantwire.WeeklyReviewPage, bool) {
		p := assistantwire.WeeklyReviewPage{Kind: kind, Title: title}
		for _, it := range items {
			text := clip(strings.TrimSpace(it.Text), itemTextMax)
			if text == "" {
				continue
			}
			if len(p.Items) == most {
				break
			}
			p.Items = append(p.Items, assistantwire.WeeklyReviewItem{Text: text, Detail: clip(strings.TrimSpace(it.Detail), itemTextMax)})
		}
		return p, len(p.Items) > 0
	}
	highlights, hasHighlights := listed(assistantwire.WeeklyReviewPageKindHighlights, t("page_highlights"), n.Highlights, highlightsMax)
	next, hasNext := listed(assistantwire.WeeklyReviewPageKindNext, t("page_next"), n.Next, nextMax)
	out := make([]assistantwire.WeeklyReviewPage, 0, len(pages)+2)
	for _, p := range pages {
		if p.Kind == assistantwire.WeeklyReviewPageKindSources && hasNext {
			out = append(out, next)
		}
		out = append(out, p)
		if p.Kind == assistantwire.WeeklyReviewPageKindSummary && hasHighlights {
			out = append(out, highlights)
		}
	}
	for i := range out {
		out[i].Script = clip(strings.TrimSpace(n.Scripts[string(out[i].Kind)]), scriptMax)
	}
	return out
}
