package briefingadapt

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestAttentionMorningAndMain(t *testing.T) {
	h := newFakeHost(t)
	h.tasks.loc = time.FixedZone("local", 3600)
	now := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	h.todos.open = []modapi.BriefTodoProgress{
		{ID: "a", Title: "Review budget", Depth: "deep"},
		{ID: "b", Title: "Confirm date", Depth: "quick"},
		{ID: "c", Title: "Legacy"},
		{ID: "d", Title: "Duplicate", Depth: "quick"},
		{ID: "e", Title: "Urgent task", Depth: "quick"},
	}
	h.tasks.board = []modapi.BriefBoardRow{
		{ID: "first", LinkedTodo: "d", Summary: "Choose date", Blocking: true},
		{ID: "second", LinkedTodo: "e", Summary: "Immediate", Urgent: true, Blocking: true},
		{ID: "third", Summary: "Read proposal", Depth: "deep", Blocking: true},
	}
	r := newRunner(h)
	snapshot := func(at time.Time) *modapi.BriefSnapshot { return r.FactsAt(context.Background(), at, "morning") }
	if snapshot(now).AttentionDigest != "" {
		t.Fatal("digest enabled by default")
	}
	h.todos.attention.Windows = &assistantwire.DigestWindows{
		{Start: "09:00", End: "09:30", Depth: "quick"},
		{Start: "09:30", End: "10:00", Depth: "deep"},
	}
	f := snapshot(now)
	text := r.ModelText(f)
	if len(f.Waiting) != 3 || !strings.Contains(text, "Choose date") || !strings.Contains(text, "Confirm date") || strings.Contains(text, "Duplicate") || strings.Contains(text, "Urgent task") || strings.Contains(text, "Review budget") || strings.Contains(text, "Legacy") || strings.Contains(text, "Immediate") || strings.Contains(text, "ref") {
		t.Fatal(text)
	}
	local := now.In(h.tasks.loc)
	main := AttentionSummary(h.todos.attention, local, h.tasks.board, h.todos.open, "digest", "", RowsMax, false)
	if main != f.AttentionDigest {
		t.Fatalf("different snapshots: %s / %s", main, f.AttentionDigest)
	}
	deep := snapshot(now.Add(30 * time.Minute)).AttentionDigest
	if !strings.Contains(deep, "Read proposal") || !strings.Contains(deep, "Review budget") || strings.Contains(deep, "Choose date") {
		t.Fatal(deep)
	}
	if snapshot(now.Add(time.Hour)).AttentionDigest != "" {
		t.Fatal("end is exclusive")
	}
	cards := AttentionSummary(h.todos.attention, local, h.tasks.board, h.todos.open, "decisions", "deep", 1, true)
	if !strings.Contains(cards, "third") || strings.Contains(cards, "first") {
		t.Fatal(cards)
	}
	h.todos.attention.CardDepths = &assistantwire.CardDepths{"third": "quick"}
	if adjusted := snapshot(now).AttentionDigest; !strings.Contains(adjusted, "Read proposal") {
		t.Fatal(adjusted)
	}
	h.todos.attention.CardDepths = nil
	limited := AttentionSummary(h.todos.attention, local, h.tasks.board, h.todos.open, "digest", "quick", 1, true)
	if !strings.Contains(limited, `"more":1`) || !strings.Contains(limited, "first") {
		t.Fatal(limited)
	}
}

func TestCardDepthOverrideIsRoundScoped(t *testing.T) {
	at := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	board := []modapi.BriefBoardRow{{ID: "item", Asked: at, Depth: "deep", Summary: "Review draft"}}
	a := assistantwire.Attention{}
	list := func() string { return AttentionSummary(a, at, board, nil, "decisions", "", 1, true) }
	var result struct {
		Attention map[string][]attentionRow `json:"attention"`
	}
	if err := json.Unmarshal([]byte(list()), &result); err != nil || len(result.Attention["deep"]) != 1 {
		t.Fatalf("original: %v %v", result, err)
	}
	ref := result.Attention["deep"][0].Ref
	a.CardDepths = &assistantwire.CardDepths{ref: "quick"}
	if !strings.Contains(list(), `"quick"`) {
		t.Fatal("override missing")
	}
	board[0].Asked = at.Add(time.Minute)
	if !strings.Contains(list(), `"deep"`) {
		t.Fatal("override applied to a later round")
	}
}

func TestScheduledAttentionPreventsQuietSkip(t *testing.T) {
	h := newFakeHost(t)
	h.todos.attention.Windows = &assistantwire.DigestWindows{{Start: "08:00", End: "09:00", Depth: "quick"}}
	h.todos.open = []modapi.BriefTodoProgress{{ID: "choice", Title: "Choose date", Depth: "quick"}}
	r := newRunner(h)
	now := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	text, skipped := r.StartUnlessQuiet(context.Background(), modapi.BriefTaskInfo{ID: "morning", Facts: true}, now, func() bool { return true })
	if skipped || !strings.Contains(text, "Choose date") {
		t.Fatalf("skipped=%v text=%s", skipped, text)
	}
}
