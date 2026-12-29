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

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

type calendarHost struct {
	platformtest.FakeBase
	memory    Memory
	updates   int
	asks      int
	active    int
	maxActive int
	readMu    sync.Mutex
	delay     time.Duration
	meetings  []connector.SnapshotMeeting
}

func (h *calendarHost) TodayConversations(context.Context, string) ([]string, bool) {
	return []string{"main"}, true
}

func (h *calendarHost) ReadTodayFeed(_ context.Context, conversation string, _ time.Time) ([]assistantwire.FeedItem, error) {
	h.memory.mu.Lock()
	defer h.memory.mu.Unlock()
	var out []assistantwire.FeedItem
	for _, it := range h.memory.items[conversation] {
		out = append(out, copyBody(it))
	}
	return out, nil
}

func (h *calendarHost) AppendToday(_ context.Context, id string, b assistantwire.TodayBody, at time.Time) (assistantwire.FeedItem, error) {
	data, err := json.Marshal(b)
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	it := assistantwire.FeedItem{ID: "first", Kind: feedToday, Conversation: id, At: at, Ref: b.Date, Body: data}
	h.memory.Append(it, false)
	return it, nil
}

func (h *calendarHost) PublishToday(context.Context, assistantwire.FeedItem) { h.updates++ }

func (h *calendarHost) TodayLocal(_ context.Context, _ string, now time.Time) assistantwire.TodayBody {
	return assistantwire.TodayBody{Date: now.Format(time.DateOnly)}
}

func (h *calendarHost) TodayDue(context.Context, string, time.Time) ([]assistantwire.TodayTask, error) {
	return []assistantwire.TodayTask{{ID: "due", Title: "Return books"}}, nil
}

func (h *calendarHost) AppCall(ctx context.Context, _, _ string, _, out any) error {
	h.readMu.Lock()
	h.asks++
	h.active++
	if h.active > h.maxActive {
		h.maxActive = h.active
	}
	h.readMu.Unlock()
	defer func() {
		h.readMu.Lock()
		h.active--
		h.readMu.Unlock()
	}()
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
	it, fresh, err := h.memory.EnsureToday(t.Context(), h, "main", time.Now().UTC())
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
		first, ok := h.memory.Find("first")
		if !ok {
			t.Fatal("first card missing")
		}
		at := first.At
		h.open(t, false)
		<-time.After(h.delay)
		synctest.Wait()
		if b = h.open(t, false); b.Calendar != assistantwire.TodayCalendarReady || len(b.Meetings) != 1 || len(b.DueToday) != 1 ||
			h.updates != 1 || h.memory.firstTimeChanged(at) || h.asks != 1 {
			t.Fatalf("late result: %+v updates=%d asks=%d", b, h.updates, h.asks)
		}
	})
}

// firstTimeChanged reports whether the stored first card moved from at or is missing.
func (m *Memory) firstTimeChanged(at time.Time) bool {
	it, ok := m.Find("first")
	return !ok || !it.At.Equal(at)
}

func TestTodayTimeoutThenConfirmedEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &calendarHost{delay: time.Minute}
		h.open(t, true)
		<-time.After(16 * time.Second)
		synctest.Wait()
		current, ok := h.memory.Find("first")
		if !ok || !strings.Contains(string(current.Body), `"calendar":"unavailable"`) {
			t.Fatalf("timed out: %+v", current)
		}
		h.delay = 0
		h.meetings = []connector.SnapshotMeeting{}
		b := h.open(t, false)
		if b.Calendar != assistantwire.TodayCalendarReady || len(b.Meetings) != 0 || h.asks != 2 {
			t.Fatalf("confirmed empty: %+v reads=%d", b, h.asks)
		}
	})
}

func TestTodayReleasesDateAndCalendar(t *testing.T) {
	// Longer than the one-second fast-read window, so the slow path keeps the
	// calendar key until its bounded read returns. An explicit empty meeting
	// list makes the calendar ready (zero events), not unavailable, so a second
	// opener that arrives after the read cannot legitimately start another one.
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	h := &calendarHost{delay: 1500 * time.Millisecond, meetings: []connector.SnapshotMeeting{}}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := h.memory.EnsureToday(context.Background(), h, "main", now)
			if err != nil {
				t.Errorf("open: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	// The slow reader finishes after the open calls returned and releases the
	// date then calendar keys. Wait until the table is empty.
	deadline := time.Now().Add(10 * time.Second)
	for h.dayCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll until the slow reader releases the date keys
	}
	if n := h.dayCount(); n != 0 {
		t.Fatalf("%d date or calendar keys kept after opens, want none", n)
	}
	if h.asks > 1 || h.maxActive > 1 {
		t.Fatalf("calendar read repeated: asks=%d maxConcurrent=%d", h.asks, h.maxActive)
	}
}

// dayCount reports the live date/calendar key count under its table lock.
func (h *calendarHost) dayCount() int {
	h.memory.daysMu.Lock()
	defer h.memory.daysMu.Unlock()
	return len(h.memory.days)
}

func TestTodayRejectsReplacedBody(t *testing.T) {
	ctx := t.Context()
	h := &calendarHost{}
	day := time.Now().UTC()
	h.AppendToday(ctx, "main", assistantwire.TodayBody{Date: day.Format(time.DateOnly)}, feedwindow.DayStart(day))
	before, ok := h.memory.Find("first")
	if !ok {
		t.Fatal("today card not stored")
	}
	first := assistantwire.TodayBody{Date: before.Ref, Calendar: assistantwire.TodayCalendarReady, Meetings: []assistantwire.TodayMeeting{{Title: "one"}}}
	second := assistantwire.TodayBody{Date: before.Ref, Calendar: assistantwire.TodayCalendarReady, Meetings: []assistantwire.TodayMeeting{{Title: "two"}}}
	if _, err := h.memory.updateToday(ctx, h, before, first); err != nil {
		t.Fatal(err)
	}
	if h.updates != 1 {
		t.Fatalf("first update published %d times, want 1", h.updates)
	}
	if _, err := h.memory.updateToday(ctx, h, before, second); err != nil {
		t.Fatal(err)
	}
	if h.updates != 1 {
		t.Fatalf("late calendar overwrote card: updates=%d, want 1", h.updates)
	}
	current, ok := h.memory.Find("first")
	if !ok || !strings.Contains(string(current.Body), `"one"`) {
		t.Fatalf("card body = %s, want the first update kept", current.Body)
	}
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
