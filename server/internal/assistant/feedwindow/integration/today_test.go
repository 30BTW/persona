package integration_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type todayHub struct {
	tailHub
	snapshot connector.SnapshotData
}

func (h *todayHub) AppCall(ctx context.Context, req assistant.AppCall) (json.RawMessage, error) {
	if req.AppID == assistantwire.AppConnectors && req.Method == assistantwire.ConnectorsSnapshots {
		return json.Marshal(map[string]any{"snapshots": []connector.SnapshotData{h.snapshot}})
	}
	return h.tailHub.AppCall(ctx, req)
}

func postToday(t *testing.T, service *assistant.Service, id string, made bool) (assistantwire.FeedItem, assistantwire.TodayBody) {
	t.Helper()
	w := httptest.NewRecorder()
	service.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/assistant/conversations/"+id+"/today", nil))
	if w.Code != 200 {
		t.Fatalf("today: %d %s", w.Code, w.Body)
	}
	var res struct {
		Item assistantwire.FeedItem `json:"item"`
		New  bool                   `json:"new"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &res))
	if res.New != made {
		t.Fatalf("today new=%v, want %v", res.New, made)
	}
	var body assistantwire.TodayBody
	must(t, json.Unmarshal(res.Item.Body, &body))
	return res.Item, body
}

func TestTodayCardRecoversStoredMissingCalendar(t *testing.T) {
	_, database := openTailService(t, chat)
	ctx := t.Context()
	must(t, database.PutSetting(ctx, "assistant", assistant.Settings{Main: chat, MachineID: machine, Zone: timezone.Named("Asia/Tokyo")}))
	loc, err := time.LoadLocation("Asia/Tokyo")
	must(t, err)
	now := time.Now().In(loc)
	date := now.Format(time.DateOnly)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	early := day.Add(time.Hour).UTC()
	next := day.AddDate(0, 0, 1).UTC()
	closed := now.Add(-time.Minute)
	for _, row := range []db.TodoRow{
		{ID: "form", Title: "Return form", DueDate: &day},
		{ID: "call", Title: "Call", DueAt: &early},
		{ID: "tomorrow", Title: "Tomorrow", DueAt: &next},
		{ID: "closed", Title: "Closed", DueDate: &day, DoneAt: &closed},
		{ID: "other", Title: "Side task", DueDate: &day, Origin: "side"},
		{ID: "undated", Title: "Undated"},
	} {
		row.CreatedAt, row.UpdatedAt = day.Add(-time.Hour), now
		must(t, database.CreateTodo(ctx, row))
	}
	raw, err := json.Marshal(map[string]any{"date": date, "newer_field": "kept"})
	must(t, err)
	must(t, database.AppendFeed(ctx, db.FeedRow{ID: "legacy-card", Kind: "today", Conversation: chat, At: day, Ref: date, Body: raw}))
	h := &todayHub{snapshot: connector.SnapshotData{Chats: &connector.SnapshotChats{AtMe: []connector.SnapshotChat{{Name: "Team"}}}}}
	store := repositorystore.New(database)
	service := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	if _, body := postToday(t, service, "side", true); len(body.DueToday) != 0 {
		t.Fatalf("side conversation saw personal deadlines: %+v", body)
	}
	it, b := postToday(t, service, chat, false)
	if b.Calendar != assistantwire.TodayCalendarUnavailable || len(b.AtMe) != 1 || it.ID != "legacy-card" ||
		len(b.DueToday) != 2 || b.DueToday[0].ID != "form" || !b.DueToday[0].At.IsZero() || b.DueToday[1].ID != "call" || !b.DueToday[1].At.Equal(early) {
		t.Fatalf("partial card: %+v", b)
	}
	h.snapshot = connector.SnapshotData{Meetings: []connector.SnapshotMeeting{{Title: "Planning", Start: now, End: now.Add(time.Hour)}}}
	_, b = postToday(t, service, chat, false)
	row, err := database.TodayFeed(ctx, []string{chat}, date)
	if err != nil || row == nil || row.ID != it.ID || !row.At.Equal(it.At) || row.CausalSeq != it.CausalSeq ||
		len(b.Meetings) != 1 || len(b.AtMe) != 1 || b.Calendar != assistantwire.TodayCalendarReady ||
		!strings.Contains(string(row.Body), "newer_field") || !strings.Contains(string(row.Body), "Planning") {
		t.Fatalf("recovered card: %+v row=%+v err=%v", b, row, err)
	}
	if changed, err := database.UpdateTodayFeed(ctx, it.ID, it.Body, raw, now); err != nil || changed {
		t.Fatalf("stale update: changed=%v err=%v", changed, err)
	}
}
