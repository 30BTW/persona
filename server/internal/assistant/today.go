package assistant

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The "Today" card at the top of the day in an assistant conversation, and the kinds of tasks the user lets start
// without asking (docs/assistant/unified-entry.md "Chat structure", decision 1).

type (
	todayBody    = assistantwire.TodayBody
	todayTask    = assistantwire.TodayTask
	todayMeeting = assistantwire.TodayMeeting
	todayChat    = assistantwire.TodayChat
	todayFailed  = assistantwire.TodayFailed
)

const todayFailedMax = 8

const feedToday = "today" // ref: the user's date; body: todayBody

// ensureToday returns the card for the user's day. A former main's card keeps its original conversation.
func (s *Service) ensureToday(ctx context.Context, conversation string) (FeedItem, bool, error) {
	return s.ensureTodayAt(ctx, conversation, time.Now().In(s.location(ctx)))
}

func (s *Service) ensureTodayAt(ctx context.Context, conversation string, now time.Time) (FeedItem, bool, error) {
	date := now.Format("2006-01-02")
	// Let an in-flight read of the previous main finish before checking its feed.
	s.tasks.todayLocks.acquire(date)
	defer s.tasks.todayLocks.release(date)
	conversations := []string{conversation}
	cfg := s.settings(ctx)
	main := cfg.Main == conversation && conversation != ""
	if main {
		for _, f := range cfg.Former {
			if f.SessionID != "" && f.SessionID != conversation {
				conversations = append(conversations, f.SessionID)
			}
		}
	}
	return feed.EnsureToday(ctx, todayHost{s, s}, conversations, main, now)
}

type todayHost struct {
	platform.Base
	s *Service
}

func (h todayHost) LockToday(key string, wait bool) func() {
	if !h.s.tasks.todayLocks.take(key, wait) {
		return nil
	}
	return func() { h.s.tasks.todayLocks.release(key) }
}

func (h todayHost) ReadTodayFeed(ctx context.Context, id string, since time.Time) ([]FeedItem, error) {
	if h.s.conversationIDAvailable(ctx, id) != nil {
		return nil, nil
	}
	return h.s.rawFeed(ctx, id, since)
}

func (h todayHost) AppendToday(ctx context.Context, id string, body todayBody, at time.Time) (FeedItem, error) {
	return h.s.appendFeedAt(ctx, id, feedToday, body.Date, body, at)
}

func (h todayHost) PublishToday(ctx context.Context, item FeedItem) {
	h.s.broadcastFeedItem(ctx, item.Conversation, item)
}

func (h todayHost) ReplaceKeptToday(before, after FeedItem) bool {
	h.s.tasks.mu.Lock()
	defer h.s.tasks.mu.Unlock()
	items := h.s.tasks.feed[before.Conversation]
	for i, item := range items {
		if item.ID == before.ID && slices.Equal(item.Body, before.Body) {
			items[i] = after
			return true
		}
	}
	return false
}

func (h todayHost) TodayLocal(ctx context.Context, conversation string, now time.Time) todayBody {
	s := h.s
	body := todayBody{Date: now.Format(dayLayout)}
	since := dayStart(now).Add(-6 * time.Hour)
	if done, err := s.feedItems(ctx, conversation, since); err == nil {
		body.Done = feed.ClosedReceipts(done, now.Location(), func(id string) (*time.Time, bool) {
			t, ok, err := s.todo(ctx, id)
			return t.DoneAt, err == nil && ok
		})
	}
	if s.ensureTodosLoaded(ctx) == nil {
		mine := s.todosWhere(ctx, conversation, func(t *Todo) bool { return t.Origin == conversation && t.DoneAt == nil })
		slices.SortFunc(mine, func(a, b Todo) int { return a.CreatedAt.Compare(b.CreatedAt) })
		lists := machineSessions{}
		for _, t := range mine {
			if t.Supervision.state(t) == reviewPending {
				body.PendingReview = append(body.PendingReview, todayTask{ID: wireids.TodoID(t.ID), Title: t.Title, At: taskapp.ReviewSince(t.Supervision.PendingSince, t.Supervision.UpdatedAt).In(now.Location())})
				continue
			}
			switch agents := s.taskAgentsIn(ctx, t, lists); taskState(t, agents) {
			case "needs_you", "interrupted":
				body.Waiting = append(body.Waiting, todayTask{ID: wireids.TodoID(t.ID), Title: t.Title, At: taskapp.WaitingSince(agents, now).In(now.Location())})
			case "working", "waiting": // waiting on its background work or a wake-up is still under way (#3274)
				body.Working++
			}
		}
	}
	body.Failed, body.FailedTotal = s.todayFailures(ctx, conversation, since, now.Location())
	return body
}

// Only the main chat gets the owner's personal deadlines. They have no task origin,
// and a due date alone does not schedule a notification.
func (h todayHost) TodayDue(ctx context.Context, conversation string, now time.Time) ([]todayTask, error) {
	s := h.s
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	date := now.Format(dayLayout)
	rows, err := s.todos.read(records.ForLiveWork(ctx), nil, func(t *Todo) bool {
		if t.DoneAt != nil || t.Origin != "" || t.DueDate == "" && t.DueAt == nil || isAskTodo(t.ID) || t.isConcern() ||
			t.ConversationID != "" && t.ConversationID != conversation || workspaceHasTaskWork(*t, false) {
			return false
		}
		return t.DueDate == date || t.DueAt != nil && t.DueAt.In(now.Location()).Format(dayLayout) == date
	})
	if err != nil {
		return nil, err
	}
	var due []todayTask
	for _, t := range rows {
		if s.todoPolicyBlocked(ctx, "", t, true) {
			continue
		}
		due = append(due, feed.TodayDeadline(wireids.TodoID(t.ID), t.Title, t.DueAt, now.Location()))
	}
	return due, nil
}

func dayStart(now time.Time) time.Time { return feedwindow.DayStart(now) }

// todayFailures is what did not go through since since (#4124), newest first: the conversation's tasks whose agent did
// not start (conversation "*": any conversation's), and the scheduled runs that failed or were skipped. It also returns
// how many there were in all.
func (s *Service) todayFailures(ctx context.Context, conversation string, since time.Time, loc *time.Location) ([]todayFailed, int) {
	var out []todayFailed
	for _, t := range s.todosWhere(ctx, conversation, func(t *Todo) bool { return t.DoneAt != nil && t.StartError != "" && !t.DoneAt.Before(since) }) {
		out = append(out, todayFailed{Kind: assistantwire.TodayFailureKindTask, ID: assistantwire.TodayFailureID(t.ID), Title: t.Title, At: t.DoneAt.In(loc),
			Why: clip(oneLine(t.StartError), 60)})
	}
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		for _, r := range sc.MissedRuns(since) {
			out = append(out, todayFailed{Kind: assistantwire.TodayFailureKindRoutine, ID: assistantwire.TodayFailureID(r.RefID), Ref: r.ID, Title: clip(r.Title, 60),
				At: r.At.In(loc), Why: clip(oneLine(r.Error), 60), Skipped: r.Status == schedule.RunSkipped})
		}
		sc.Mu.Unlock()
	}
	slices.SortStableFunc(out, func(a, b todayFailed) int { return b.At.Compare(a.At) })
	return out[:min(len(out), todayFailedMax)], len(out)
}

// todayFinished is the tasks that were closed since since without a failed start, newest first (conversation "*": any
// conversation's): the finished side of todayFailures, read from the tasks themselves.
func (s *Service) todayFinished(ctx context.Context, conversation string, since time.Time, loc *time.Location) []todayDone {
	var out []todayDone
	for _, t := range s.todosWhere(ctx, conversation, func(t *Todo) bool { return t.DoneAt != nil && t.StartError == "" && !t.DoneAt.Before(since) }) {
		out = append(out, todayDone{ID: t.ID, Title: t.Title, At: t.DoneAt.In(loc)})
	}
	slices.SortStableFunc(out, func(a, b todayDone) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// todayDone is one task closed in the window todayFinished looks at.
type todayDone struct {
	ID    string
	Title string
	At    time.Time
}

// ---- kinds that start without asking ----

// trustKind is a remembered kind of task (trustKey), as the settings page lists it.
type trustKind struct {
	Key       string `json:"key"`
	Machine   string `json:"machine"`
	Cwd       string `json:"cwd"`
	Readonly  bool   `json:"readonly"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
}

func (s *Service) trustList(ctx context.Context) ([]trustKind, error) {
	have, err := s.trustedKindsErr(ctx)
	if err != nil {
		return nil, err
	}
	out := []trustKind{}
	for k := range have {
		parts := strings.Split(k, "|")
		if len(parts) < 3 {
			continue
		}
		if len(parts) == 3 {
			out = append(out, trustKind{Key: k, Machine: parts[0], Cwd: parts[1], Readonly: parts[2] == "read"})
			continue
		}
		// A legacy machine ID or a directory can contain '|'. Neither side of the separator is recoverable from the
		// key alone. A path-escaped identifier retains the whole key in older clients' lastPathComponent titles;
		// it is not a resolved directory.
		mode := parts[len(parts)-1]
		if mode == "read" || mode == "edit" {
			out = append(out, trustKind{Key: k, Cwd: url.PathEscape(k), Readonly: mode == "read", Ambiguous: true})
		}
	}
	slices.SortFunc(out, func(a, b trustKind) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// forgetTrust stops a kind from starting without asking; false when it was not remembered. A failed read is an
// error, never an empty list written back.
func (s *Service) forgetTrust(ctx context.Context, key string) (bool, error) {
	st := s.store()
	if st == nil {
		return false, errors.New("no store")
	}
	s.tasks.trustMu.Lock()
	defer s.tasks.trustMu.Unlock()
	have, err := s.trustedKindsErr(ctx)
	if err != nil {
		return false, err
	}
	if !have[key] {
		return false, nil
	}
	delete(have, key)
	keys := make([]string, 0, len(have))
	for k := range have {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return true, st.PutSetting(ctx, trustSetting, keys)
}

func (s *Service) todayRoutes() {
	s.handle("POST /api/v1/assistant/conversations/{id}/today", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change conversations"))
			return
		}
		it, made, err := s.ensureToday(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		s.writeConversationJSON(r.Context(), w, it.Conversation, map[string]any{"item": it, "new": made})
	})
	s.handle("GET /api/v1/task-trust", func(w http.ResponseWriter, r *http.Request) {
		kinds, err := s.trustList(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"kinds": kinds})
	})
	s.handle("DELETE /api/v1/task-trust", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change settings"))
			return
		}
		ok, err := s.forgetTrust(r.Context(), r.URL.Query().Get("key"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("not remembered"))
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}
