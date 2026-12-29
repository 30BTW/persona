package feed

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TodayHost supplies conversation-local facts and the main chat's personal deadlines.
type TodayHost interface {
	platform.Base
	// TodayConversations returns the main conversation first, then the former
	// mains to read, and whether conversation is the current main. The date
	// key is already held when it is called.
	TodayConversations(ctx context.Context, conversation string) ([]string, bool)
	ReadTodayFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error)
	AppendToday(context.Context, string, assistantwire.TodayBody, time.Time) (assistantwire.FeedItem, error)
	PublishToday(context.Context, assistantwire.FeedItem)
	TodayLocal(context.Context, string, time.Time) assistantwire.TodayBody
	TodayDue(context.Context, string, time.Time) ([]assistantwire.TodayTask, error)
}

// dayLock is one date or calendar key and how many holders or waiters it has.
type dayLock struct {
	mu sync.Mutex
	n  int
}

// takeDay acquires key's lock, waiting when wait is true. A non-waiting call
// fails immediately while another holder exists. The days table mutex is
// released before the key's own lock is taken.
func (m *Memory) takeDay(key string, wait bool) func() {
	m.daysMu.Lock()
	if m.days == nil {
		m.days = map[string]*dayLock{}
	}
	l := m.days[key]
	if l != nil && !wait {
		m.daysMu.Unlock()
		return nil
	}
	if l == nil {
		l = &dayLock{}
		m.days[key] = l
	}
	l.n++
	m.daysMu.Unlock()
	l.mu.Lock()
	return func() {
		m.daysMu.Lock()
		defer m.daysMu.Unlock()
		current := m.days[key]
		current.mu.Unlock()
		if current.n--; current.n == 0 {
			delete(m.days, key)
		}
	}
}

// EnsureToday runs under the owner's date key, which is taken before reading the
// main and former-main conversations. A former main retains its original snapshot.
func (m *Memory) EnsureToday(ctx context.Context, h TodayHost, conversation string, now time.Time) (assistantwire.FeedItem, bool, error) {
	date := now.Format(time.DateOnly)
	release := m.takeDay(date, true)
	defer release()
	conversations, main := h.TodayConversations(ctx, conversation)
	day := feedwindow.DayStart(now)
	item, err := findToday(ctx, h, conversations, date, day)
	if err != nil || item.ID != "" && (!main || item.Conversation != conversation) {
		return item, false, err
	}
	fresh := item.ID == ""
	var body assistantwire.TodayBody
	if fresh {
		body = h.TodayLocal(ctx, conversation, now)
	} else if err := json.Unmarshal(item.Body, &body); err != nil || body.Date != date {
		return item, false, err
	}
	previous := body
	if !main {
		applyTodaySnapshot(&body, ReadConnectors(ctx, h, now.Location().String(), 3*time.Second), now)
	} else {
		if due, err := h.TodayDue(ctx, conversation, now); err == nil {
			slices.SortFunc(due, func(a, b assistantwire.TodayTask) int {
				if c := a.At.Compare(b.At); c != 0 {
					return c
				}
				return strings.Compare(string(a.ID), string(b.ID))
			})
			body.DueToday = due
		}
		if body.Calendar != assistantwire.TodayCalendarReady && len(body.Meetings) == 0 {
			m.readTodayCalendar(h, conversation, &body, now)
		}
	}
	if fresh {
		it, err := h.AppendToday(ctx, conversation, body, day)
		return it, true, err
	}
	if previous.Calendar == body.Calendar && slices.Equal(previous.Meetings, body.Meetings) &&
		slices.Equal(previous.DueToday, body.DueToday) && slices.Equal(previous.AtMe, body.AtMe) && previous.Unread == body.Unread {
		return item, false, nil
	}
	it, err := m.updateToday(ctx, h, item, body)
	return it, false, err
}

// TodayDeadline leaves the time absent for an all-day deadline.
func TodayDeadline(id wireids.TodoID, title string, dueAt *time.Time, loc *time.Location) assistantwire.TodayTask {
	row := assistantwire.TodayTask{ID: id, Title: title}
	if dueAt != nil {
		row.At = dueAt.In(loc)
	}
	return row
}

// ClosedReceipts keeps one final receipt per task, omitting tasks that are still open.
func ClosedReceipts(done []assistantwire.FeedItem, loc *time.Location, lookup func(string) (*time.Time, bool)) []assistantwire.TodayTask {
	type receiptBody struct {
		Title string `json:"title"`
		State string `json:"state"`
	}
	var rows []assistantwire.TodayTask
	// A task gets a receipt per stretch of work: it is listed once, by its latest one (done, not cut off after).
	var order []string
	latest, at := map[string]receiptBody{}, map[string]time.Time{}
	for _, it := range done {
		if it.Kind != feedReceipt {
			continue
		}
		var rb receiptBody
		if json.Unmarshal(it.Body, &rb) != nil {
			continue
		}
		if _, seen := latest[it.Ref]; !seen {
			order = append(order, it.Ref)
		}
		latest[it.Ref], at[it.Ref] = rb, it.At
	}
	for _, id := range order {
		rb := latest[id]
		if rb.State != "done" {
			continue
		}
		// A done receipt is the end of a stretch of work, not of the task: one still open is not done (#6153).
		// One gone from the list stands on its receipt, its time too (#25119).
		if closed, ok := lookup(id); ok && closed == nil {
			continue
		} else if ok {
			at[id] = *closed
		}
		rows = append(rows, assistantwire.TodayTask{ID: wireids.TodoID(id), Title: rb.Title, At: at[id].In(loc)})
	}
	return rows
}

func findToday(ctx context.Context, h TodayHost, conversations []string, date string, day time.Time) (assistantwire.FeedItem, error) {
	if st, ok := h.Store().(interface {
		TodayFeed(context.Context, []string, string) (*db.FeedRow, error)
	}); ok {
		row, err := st.TodayFeed(ctx, conversations, date)
		if err != nil || row == nil {
			return assistantwire.FeedItem{}, err
		}
		return feedwindow.FeedItemOfRow(*row), nil
	}
	for _, id := range conversations {
		items, err := h.ReadTodayFeed(ctx, id, day.Add(-time.Second))
		if err != nil {
			return assistantwire.FeedItem{}, err
		}
		for _, it := range items {
			if it.Kind == feedToday && it.Ref == date {
				return it, nil
			}
		}
	}
	return assistantwire.FeedItem{}, nil
}

func applyTodaySnapshot(body *assistantwire.TodayBody, live []connector.SnapshotData, now time.Time) {
	body.Calendar = ""
	if cal := livesnapshot.Calendar(live, now); cal != nil {
		body.Calendar = assistantwire.TodayCalendarReady
		for _, e := range cal.Events {
			body.Meetings = append(body.Meetings, assistantwire.TodayMeeting{Start: e.Start, End: e.End, Title: e.Title})
		}
	} else if live == nil || len(live) > 0 {
		body.Calendar = assistantwire.TodayCalendarUnavailable
	}
	if chats := livesnapshot.Chats(live); chats != nil {
		body.AtMe = nil
		for _, c := range chats.AtMe {
			body.AtMe = append(body.AtMe, assistantwire.TodayChat{Name: c.Name, Unread: c.Unread, Preview: c.Preview})
		}
		body.Unread = len(chats.Other)
	}
}

// Called under the date key. A slow provider gets one bounded read shared by
// concurrent opens. The local card can render while that read is still running.
// The calendar key is taken without waiting: a busy calendar read keeps the old
// one running and this open does not queue.
func (m *Memory) readTodayCalendar(h TodayHost, conversation string, body *assistantwire.TodayBody, now time.Time) {
	date := body.Date
	key := "calendar:" + date + ":" + conversation
	releaseCalendar := m.takeDay(key, false)
	if releaseCalendar == nil {
		return
	}
	started := time.Now()
	result := make(chan []connector.SnapshotData, 1)
	go func() {
		result <- ReadConnectors(h.RunCtx(), h, now.Location().String(), 15*time.Second)
	}()
	select {
	case live := <-result:
		// Fast path: release the calendar key before applying the snapshot.
		releaseCalendar()
		applyTodaySnapshot(body, live, now)
	case <-time.After(time.Second):
		body.Calendar = assistantwire.TodayCalendarReading
		go func() {
			// Release the date key first, then the calendar key, on exit.
			defer releaseCalendar()
			live := <-result
			releaseDate := m.takeDay(date, true)
			defer releaseDate()
			ctx, cancel := context.WithTimeout(h.RunCtx(), 3*time.Second)
			defer cancel()
			item, err := findToday(ctx, h, []string{conversation}, date, feedwindow.DayStart(now))
			var current assistantwire.TodayBody
			if err != nil || item.ID == "" || json.Unmarshal(item.Body, &current) != nil ||
				current.Calendar != assistantwire.TodayCalendarReading {
				return
			}
			at := now.Add(time.Since(started))
			if at.Format(time.DateOnly) != date {
				live = nil
			}
			applyTodaySnapshot(&current, live, at)
			if _, err := m.updateToday(ctx, h, item, current); err != nil {
				h.Logf("assistant: update Today calendar: %v", err)
			}
		}()
	}
}

// Update the original card, keeping its position and any fields from a newer writer.
func (m *Memory) updateToday(ctx context.Context, h TodayHost, item assistantwire.FeedItem, body assistantwire.TodayBody) (assistantwire.FeedItem, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(item.Body, &fields); err != nil {
		return item, err
	}
	for _, name := range []string{"calendar", "meetings", "due_today", "at_me", "unread"} {
		delete(fields, name)
	}
	data, err := json.Marshal(body)
	if err != nil {
		return item, err
	}
	if err = json.Unmarshal(data, &fields); err != nil {
		return item, err
	}
	updated := item
	updated.Body, err = json.Marshal(fields)
	if err != nil {
		return item, err
	}
	if st := h.Store(); st != nil {
		store, ok := st.(interface {
			UpdateTodayFeed(context.Context, string, json.RawMessage, json.RawMessage, time.Time) (bool, error)
		})
		if !ok {
			return item, nil
		}
		if changed, err := store.UpdateTodayFeed(ctx, item.ID, item.Body, updated.Body, time.Now()); err != nil || !changed {
			return item, err
		}
	} else if !m.replaceToday(item, updated) {
		return item, nil
	}
	h.PublishToday(ctx, updated)
	return updated, nil
}

// replaceToday overwrites the same card in place only when its body is still
// the one the update was built from. It never inserts a missing card.
func (m *Memory) replaceToday(before, after assistantwire.FeedItem) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, item := range m.items[before.Conversation] {
		if item.ID == before.ID && slices.Equal(item.Body, before.Body) {
			m.items[before.Conversation][i] = copyBody(after)
			return true
		}
	}
	return false
}

// ReadConnectors shares a single request for today's meetings and unread chats.
func ReadConnectors(ctx context.Context, h platform.Base, zone string, budget time.Duration) []connector.SnapshotData {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var res struct {
		Snapshots []connector.SnapshotData `json:"snapshots"`
	}
	if err := h.AppCall(ctx, assistantwire.AppConnectors, assistantwire.ConnectorsSnapshots, map[string]any{"tz": zone}, &res); err != nil {
		return nil
	}
	return res.Snapshots
}
