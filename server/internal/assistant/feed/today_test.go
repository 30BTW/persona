package feed

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

type calendarHost struct {
	platformtest.FakeBase
	reading  sync.Mutex
	day      sync.Mutex
	card     assistantwire.FeedItem
	updates  int
	asks     int
	delay    time.Duration
	meetings []connector.SnapshotMeeting
}

func (h *calendarHost) LockToday(_ string, wait bool) func() {
	if wait {
		h.day.Lock()
		return h.day.Unlock
	}
	if !h.reading.TryLock() {
		return nil
	}
	return h.reading.Unlock
}

func (h *calendarHost) ReadTodayFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) {
	return []assistantwire.FeedItem{h.card}, nil
}

func (h *calendarHost) AppendToday(_ context.Context, id string, b assistantwire.TodayBody, at time.Time) (assistantwire.FeedItem, error) {
	data, err := json.Marshal(b)
	h.card = assistantwire.FeedItem{ID: "first", Kind: feedToday, Conversation: id, At: at, Ref: b.Date, Body: data}
	return h.card, err
}

func (h *calendarHost) ReplaceKeptToday(before, after assistantwire.FeedItem) bool {
	if !slices.Equal(h.card.Body, before.Body) {
		return false
	}
	h.card = after
	return true
}

func (h *calendarHost) PublishToday(context.Context, assistantwire.FeedItem) { h.updates++ }

func (h *calendarHost) TodayLocal(_ context.Context, _ string, now time.Time) assistantwire.TodayBody {
	return assistantwire.TodayBody{Date: now.Format(time.DateOnly)}
}

func (h *calendarHost) TodayDue(context.Context, string, time.Time) ([]assistantwire.TodayTask, error) {
	return []assistantwire.TodayTask{{ID: "due", Title: "Return books"}}, nil
}

func (h *calendarHost) AppCall(ctx context.Context, _, _ string, _, out any) error {
	h.asks++
	select {
	case <-time.After(h.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	raw, err := json.Marshal(map[string]any{"snapshots": []connector.SnapshotData{{Meetings: h.meetings}}})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (h *calendarHost) open(t *testing.T, made bool) assistantwire.TodayBody {
	t.Helper()
	defer h.LockToday("day", true)()
	it, fresh, err := EnsureToday(t.Context(), h, []string{"main"}, true, time.Now().UTC())
	if err != nil || fresh != made || it.ID != "first" {
		t.Fatalf("open: %+v fresh=%v err=%v", it, fresh, err)
	}
	var b assistantwire.TodayBody
	if err := json.Unmarshal(it.Body, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTodaySlowCalendarCompletesInPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		h := &calendarHost{delay: 7 * time.Second, meetings: []connector.SnapshotMeeting{{Title: "Planning", Start: now, End: now.Add(time.Hour)}}}
		b := h.open(t, true)
		if b.Calendar != assistantwire.TodayCalendarReading || time.Since(now) > time.Second || len(b.DueToday) != 1 {
			t.Fatalf("first response after %s: %+v", time.Since(now), b)
		}
		at := h.card.At
		h.open(t, false)
		<-time.After(h.delay)
		synctest.Wait()
		if b = h.open(t, false); b.Calendar != assistantwire.TodayCalendarReady || len(b.Meetings) != 1 || len(b.DueToday) != 1 ||
			h.updates != 1 || !h.card.At.Equal(at) || h.asks != 1 {
			t.Fatalf("late result: %+v updates=%d asks=%d", b, h.updates, h.asks)
		}
	})
}

func TestTodayTimeoutThenConfirmedEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &calendarHost{delay: time.Minute}
		h.open(t, true)
		<-time.After(16 * time.Second)
		synctest.Wait()
		if !strings.Contains(string(h.card.Body), `"calendar":"unavailable"`) {
			t.Fatalf("timed out: %s", h.card.Body)
		}
		h.delay = 0
		h.meetings = []connector.SnapshotMeeting{}
		b := h.open(t, false)
		if b.Calendar != assistantwire.TodayCalendarReady || len(b.Meetings) != 0 || h.asks != 2 {
			t.Fatalf("confirmed empty: %+v reads=%d", b, h.asks)
		}
	})
}

func TestTodayDueFollowsExtensionVisibility(t *testing.T) {
	f := extFeedDigestFilter{todoShown: func(id string) bool { return id == "shown" }}
	body := assistantwire.TodayBody{DueToday: []assistantwire.TodayTask{{ID: "shown", Title: "Return books"}, {ID: "hidden", Title: "Private deadline"}}}
	var ids []string
	f.collectTodayTodos(body, &ids)
	if !slices.Equal(ids, []string{"shown", "hidden"}) {
		t.Fatalf("visibility inputs: %v", ids)
	}
	raw, ok := f.filterTodayBody(body)
	if !ok || strings.Contains(string(raw), "Private") || !strings.Contains(string(raw), "Return books") {
		t.Fatalf("extension sees %s", raw)
	}
}
