package briefingadapt

import (
	"cmp"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentionmode"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type attentionRow struct {
	Ref   string `json:"ref,omitempty"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// AttentionSummary is a read-only view. A decision takes its linked task's place even
// when outside its window. Mandatory board rows and their receipts stay untouched.
func AttentionSummary(a assistantwire.Attention, local time.Time, board []modapi.BriefBoardRow, open []modapi.BriefTodoProgress, view, filter string, limit int, refs bool) string {
	windows := attentionmode.DigestDepths(a, local)
	decisions := view == "decisions"
	if !decisions && len(windows) == 0 {
		return ""
	}
	byTodo := make(map[string]string, len(open))
	for _, t := range open {
		byTodo[t.ID] = t.Depth
	}
	groups := map[string][]attentionRow{}
	more := 0
	add := func(ref, kind, title, depth string) {
		if filter != "" && depth != filter || !decisions && !windows[depth] {
			return
		}
		if limit <= 0 {
			more++
			return
		}
		if depth == "" {
			depth = "unclassified"
		}
		if !refs {
			ref = ""
		}
		groups[depth] = append(groups[depth], attentionRow{ref, kind, clip(oneLine(title), 120)})
		limit--
	}
	linked := map[string]bool{}
	for _, card := range board {
		id := string(card.LinkedTodo)
		if id != "" {
			linked[id] = true
		}
		if card.Urgent && !decisions {
			continue
		}
		ref := card.ID
		if !card.Asked.IsZero() {
			ref = acceptance.CardKey(card.ID, card.Asked)
		}
		var override string
		if a.CardDepths != nil {
			override = (*a.CardDepths)[ref]
		}
		add(ref, "decision", card.Summary, cmp.Or(override, card.Depth, byTodo[id]))
	}
	if !decisions {
		candidates := make([]modapi.BriefTodoProgress, 0)
		for _, t := range open {
			if !linked[t.ID] && windows[t.Depth] {
				candidates = append(candidates, t)
			}
		}
		slices.SortFunc(candidates, func(x, y modapi.BriefTodoProgress) int {
			return cmp.Or(x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID, y.ID))
		})
		for _, t := range candidates {
			add(t.ID, "todo", t.Title, t.Depth)
		}
	}
	if len(groups) == 0 {
		return ""
	}
	data, _ := json.Marshal(struct {
		Attention map[string][]attentionRow `json:"attention"`
		More      int                       `json:"more,omitempty"`
	}{groups, more})
	return string(data)
}
