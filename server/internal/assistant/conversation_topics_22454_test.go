//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// conversationTopics22454Store is an in-memory conversationTopicStore that records every write and the context it
// was called with, so the #22454 regressions can run without Postgres.
type conversationTopics22454Store struct {
	logicalConversationStore

	mu            sync.Mutex
	logical       *db.LogicalConversation
	snap          *db.AssistantConversationTopicSnapshot
	applyCalls    int
	markCalls     int
	applyCtxs     []context.Context
	markCtxs      []context.Context
	applyBoards   []db.AssistantConversationTopicBoardRow
	markAt        []time.Time
	applyCallErr  []error
	applyDeadline []time.Time
	applyHasDead  []bool
}

func (f *conversationTopics22454Store) LogicalConversation(_ context.Context, _, _ string) (*db.LogicalConversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logical == nil {
		return nil, nil
	}
	copied := *f.logical
	return &copied, nil
}

func (f *conversationTopics22454Store) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

func (f *conversationTopics22454Store) AssistantConversationTopics(_ context.Context, _ db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snap == nil {
		return nil, nil
	}
	copied := *f.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), f.snap.Topics...)
	return &copied, nil
}

func (f *conversationTopics22454Store) ApplyAssistantConversationTopicsAutomatic(ctx context.Context, _ db.AssistantConversationTopicKey,
	expected int64, board db.AssistantConversationTopicBoardRow, topics []db.AssistantConversationTopicRow, _ ...string) (*db.AssistantConversationTopicSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applyCalls++
	f.applyCtxs = append(f.applyCtxs, ctx)
	f.applyBoards = append(f.applyBoards, board)
	// Record what the write context looked like at call time, before the caller's deferred cancel runs.
	f.applyCallErr = append(f.applyCallErr, ctx.Err())
	if deadline, ok := ctx.Deadline(); ok {
		f.applyHasDead = append(f.applyHasDead, true)
		f.applyDeadline = append(f.applyDeadline, deadline)
	} else {
		f.applyHasDead = append(f.applyHasDead, false)
		f.applyDeadline = append(f.applyDeadline, time.Time{})
	}
	// Mirror pgx: a write on an already-cancelled/deadline-exceeded context cannot commit.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.snap != nil && f.snap.Board.Version != expected {
		return nil, db.ErrAssistantConversationTopicVersion
	}
	board.Version = expected + 1
	f.snap = &db.AssistantConversationTopicSnapshot{
		Board:  board,
		Topics: append([]db.AssistantConversationTopicRow(nil), topics...),
	}
	copied := *f.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), f.snap.Topics...)
	return &copied, nil
}

func (f *conversationTopics22454Store) ApplyAssistantConversationTopicUserAdd(context.Context, db.AssistantConversationTopicKey, int64,
	db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

func (f *conversationTopics22454Store) ApplyAssistantConversationTopicUserPatch(context.Context, db.AssistantConversationTopicKey, int64,
	db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

func (f *conversationTopics22454Store) MarkAssistantConversationTopicsStale(ctx context.Context, _ db.AssistantConversationTopicKey,
	expected int64, at time.Time) (*db.AssistantConversationTopicSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.markCalls++
	f.markCtxs = append(f.markCtxs, ctx)
	f.markAt = append(f.markAt, at)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.snap == nil {
		return nil, db.ErrAssistantConversationTopicNotFound
	}
	if f.snap.Board.Version != expected {
		return nil, db.ErrAssistantConversationTopicVersion
	}
	// Mirror the fixed DB transition: stale and clear the diagnostic in the same write.
	board := f.snap.Board
	board.Freshness = "stale"
	board.LastError = ""
	board.UpdatedAt = at
	board.Version = expected + 1
	f.snap.Board = board
	copied := *f.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), f.snap.Topics...)
	return &copied, nil
}

type conversationTopics22454Harness struct {
	s             *Service
	store         *conversationTopics22454Store
	model         *conversationTopicIntegrationModel
	key           db.AssistantConversationTopicKey
	logical       *db.LogicalConversation
	capturedDelay time.Duration
}

func newConversationTopics22454Harness(t *testing.T) *conversationTopics22454Harness {
	t.Helper()
	hub := newFakeHub().withMachine()
	runtime := &historyRuntime{
		history: "h1",
		items: []proto.Item{
			{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Choose the release date"},
			{ID: "item-2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Confirm the release owner"},
		},
	}
	hub.answerNode(DeviceSessionItems, runtime.page)
	s := newStorelessService(t, hub)

	fixedNow := conversationTopicTestAt
	s.conversationTopicWorkers.now = func() time.Time { return fixedNow }
	model := &conversationTopicIntegrationModel{}
	s.conversationTopicJSON = model
	// Build the logical conversation from wire JSON (the same seam the existing topic model-wire tests use) so the
	// test does not construct the strict conversationlog.Segment value by literal.
	var logical db.LogicalConversation
	if err := json.Unmarshal([]byte(`{"machine_id":"server","session_id":"side-chat","history":"h1","epoch":1,"projection_version":1,"segments":[{"id":"seg-1","ordinal":1,"machine_id":"server","session_id":"side-chat","source_history":"h1","state":"active"}]}`), &logical); err != nil {
		t.Fatal(err)
	}
	store := &conversationTopics22454Store{logical: &logical}
	key := db.AssistantConversationTopicKey{MachineID: "server", Space: "", LogicalConversationID: "side-chat"}
	h := &conversationTopics22454Harness{s: s, store: store, model: model, key: key, logical: &logical}
	// Capture the scheduled delay without running a real timer or enqueuing another job.
	s.conversationTopicWorkers.after = func(d time.Duration, _ func()) *time.Timer {
		h.capturedDelay = d
		return nil
	}
	return h
}

func (h *conversationTopics22454Harness) resolved() conversationTopicResolved {
	return conversationTopicResolved{key: h.key, logical: h.logical, store: h.store}
}

func (h *conversationTopics22454Harness) book() *conversationTopicWorkerBook {
	return &h.s.conversationTopicWorkers
}

// TestConversationTopics22454PausedErrorDefersRetryAndNeverWritesBoard covers Fix A: a gate PausedError is a
// capacity deferral, not a model failure. It must not commit an error board (cold start or overwrite a healthy one)
// and must arm the transient retry with a delay that covers the pause Until and respects the transient cap.
func TestConversationTopics22454PausedErrorDefersRetryAndNeverWritesBoard(t *testing.T) {
	t.Run("cold start paused request creates no board and schedules a capped retry covering Until", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		pauseUntil := conversationTopicTestAt.Add(2 * time.Minute)
		h.model.errs = []error{&ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonBusy, Until: pauseUntil}}}

		continued, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), false)
		if err != nil {
			t.Fatalf("paused deferral returned an error: %v", err)
		}
		if continued {
			t.Fatal("paused deferral must not report a continuation pass")
		}
		if h.store.applyCalls != 0 {
			t.Fatalf("paused request made %d apply calls, want 0 (no failure board)", h.store.applyCalls)
		}
		if h.store.snap != nil {
			t.Fatalf("cold start wrote a board despite the pause: %+v", h.store.snap.Board)
		}
		if h.capturedDelay != 2*time.Minute {
			t.Fatalf("retry delay = %s, want %s", h.capturedDelay, 2*time.Minute)
		}
		h.book().mu.Lock()
		entry := h.book().backoff[conversationTopicJobKey(h.key)]
		h.book().mu.Unlock()
		if !entry.transient || entry.failures != 1 || !entry.until.Equal(pauseUntil) {
			t.Fatalf("transient backoff entry = %+v, want transient failures=1 until=%v", entry, pauseUntil)
		}
	})

	t.Run("paused request leaves an existing healthy board untouched and waits full 30m quota pause without burning retries", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		h.store.snap = &db.AssistantConversationTopicSnapshot{
			Board: db.AssistantConversationTopicBoardRow{
				LogicalConversationID: h.key.LogicalConversationID, MachineID: h.key.MachineID, Space: h.key.Space,
				Goal: "Keep the release goal", Version: 3, CoveredThroughItemID: "item-1", CoveredThroughSeq: 1,
				History: "h1", Epoch: 1, ProjectionVersion: 1, Freshness: "fresh", UpdatedAt: conversationTopicTestAt,
			},
			Topics: []db.AssistantConversationTopicRow{conversationTopicRow("topic-a", "Existing topic", "needs_action")},
		}
		quotaUntil := conversationTopicTestAt.Add(30 * time.Minute)
		h.model.errs = []error{&ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: quotaUntil}}}

		if _, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), false); err != nil {
			t.Fatalf("paused deferral returned an error: %v", err)
		}
		if h.store.applyCalls != 0 {
			t.Fatalf("paused request overwrote the healthy board with %d apply calls", h.store.applyCalls)
		}
		got := h.store.snap.Board
		if got.Freshness != "fresh" || got.Version != 3 || got.Goal != "Keep the release goal" {
			t.Fatalf("healthy board changed after the pause: %+v", got)
		}
		if len(h.store.snap.Topics) != 1 || h.store.snap.Topics[0].ID != "topic-a" {
			t.Fatalf("healthy topics changed after the pause: %+v", h.store.snap.Topics)
		}
		if h.capturedDelay != 30*time.Minute {
			t.Fatalf("quota pause delay = %s, want full %s", h.capturedDelay, 30*time.Minute)
		}
		h.book().mu.Lock()
		entry := h.book().backoff[conversationTopicJobKey(h.key)]
		h.book().mu.Unlock()
		if !entry.until.Equal(quotaUntil) {
			t.Fatalf("quota backoff until = %v, want %v", entry.until, quotaUntil)
		}
	})

	t.Run("pause after exhausted history-not-ready retries gets its own fresh retry budget", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		sig := conversationTopicFailureSignature(h.resolved(), nil)
		for i := 0; i < conversationTopicNotReadyMaxRetries; i++ {
			h.s.conversationTopicsRecordTransient(h.key, sig)
		}
		// Simulate the fifth scheduled retry firing (timer clears entry.until while keeping failures=5).
		h.book().mu.Lock()
		entryBefore := h.book().backoff[conversationTopicJobKey(h.key)]
		entryBefore.until = time.Time{}
		h.book().backoff[conversationTopicJobKey(h.key)] = entryBefore
		h.book().mu.Unlock()
		quotaUntil := conversationTopicTestAt.Add(30 * time.Minute)
		h.model.errs = []error{&ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: quotaUntil}}}
		if _, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), false); err != nil {
			t.Fatalf("paused deferral after history-not-ready returned error: %v", err)
		}
		if h.capturedDelay != 30*time.Minute {
			t.Fatalf("retry delay after history-not-ready = %s, want %s", h.capturedDelay, 30*time.Minute)
		}
		h.book().mu.Lock()
		entry := h.book().backoff[conversationTopicJobKey(h.key)]
		h.book().mu.Unlock()
		if !entry.transient || !entry.paused || entry.failures != 1 || !entry.until.Equal(quotaUntil) {
			t.Fatalf("paused backoff entry = %+v, want transient=true paused=true failures=1 until=%v", entry, quotaUntil)
		}
	})

	t.Run("extreme pause Until is capped at conversationTopicPausedBackoffMax", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		h.model.errs = []error{&ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: conversationTopicTestAt.Add(48 * time.Hour)}}}
		if _, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), false); err != nil {
			t.Fatalf("paused deferral returned an error: %v", err)
		}
		if h.capturedDelay != conversationTopicPausedBackoffMax {
			t.Fatalf("extreme pause delay = %s, want capped %s", h.capturedDelay, conversationTopicPausedBackoffMax)
		}
	})

	t.Run("gate admit timeout pause with Until now uses the base transient delay", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		// limit.go's notSent() returns a busy PausedError with Until=now when a request gave up waiting for a slot.
		h.model.errs = []error{&ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonBusy, Until: conversationTopicTestAt}}}

		if _, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), false); err != nil {
			t.Fatalf("gate pause deferral returned an error: %v", err)
		}
		if h.store.applyCalls != 0 {
			t.Fatalf("gate admit timeout committed a failure board: %d apply calls", h.store.applyCalls)
		}
		if h.capturedDelay != conversationTopicNotReadyBackoffBase {
			t.Fatalf("gate pause delay = %s, want base %s", h.capturedDelay, conversationTopicNotReadyBackoffBase)
		}
	})
}

// TestConversationTopics22454ExpiredFailureContextPersistsErrorBoard covers Fix B: when the organizer's deadline
// expires during the model call and the error is a real timeout, commitConversationTopicFailure must write the
// error board through a fresh detached context so the failure state still persists.
func TestConversationTopics22454ExpiredFailureContextPersistsErrorBoard(t *testing.T) {
	h := newConversationTopics22454Harness(t)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	h.model.fn = func(ai.Request) (conversationTopicModelResult, error) {
		<-ctx.Done()
		return conversationTopicModelResult{}, context.DeadlineExceeded
	}

	continued, err := h.s.organizeConversationTopicsWithOptions(ctx, h.resolved(), false)
	if err != nil {
		t.Fatalf("failure commit through the detached context returned an error: %v", err)
	}
	if continued {
		t.Fatal("the failure path must not report a continuation pass")
	}
	if h.store.applyCalls != 1 {
		t.Fatalf("apply calls = %d, want exactly one failure commit", h.store.applyCalls)
	}
	// The fake recorded the write context while the Apply call was in flight (before commitFailure's deferred
	// cancel). It must be a fresh, live context with the detached write budget, not the expired organizer ctx.
	if h.store.applyCallErr[0] != nil {
		t.Fatalf("failure write ran on an expired context at call time: %v", h.store.applyCallErr[0])
	}
	if !h.store.applyHasDead[0] {
		t.Fatal("detached write context has no deadline at call time")
	}
	if d := time.Until(h.store.applyDeadline[0]); d > 6*time.Second || d < time.Second {
		t.Fatalf("detached write deadline remaining = %s, want about %s", d, conversationTopicFailureWriteTimeout)
	}
	board := h.store.snap.Board
	if board.Freshness != "error" || board.LastError != string(assistantwire.ConversationTopicModelError) {
		t.Fatalf("persisted failure board = %+v, want freshness=error last_error=%q", board, assistantwire.ConversationTopicModelError)
	}
}

// TestConversationTopics22454ItemsEmptyFailedBoardKeepsErrorAndRetries covers Fix C2 in the extracted items
// snapshot handler: a never-successful empty error board stays error (MarkStale not called) while backoff is
// cleared and the running job is marked dirty; a content-bearing error board is marked stale with last_error cleared.
func TestConversationTopics22454ItemsEmptyFailedBoardKeepsErrorAndRetries(t *testing.T) {
	t.Run("never-successful empty error board is not marked stale but backoff clears and dirty is marked", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		key := h.key
		h.store.snap = &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{
			LogicalConversationID: key.LogicalConversationID, MachineID: key.MachineID, Space: key.Space,
			Freshness: "error", LastError: string(assistantwire.ConversationTopicModelError),
			CoveredThroughSeq: 0, Goal: "", Version: 1, UpdatedAt: conversationTopicTestAt,
			History: "h1", Epoch: 1, ProjectionVersion: 1,
		}}
		jobKey := conversationTopicJobKey(key)
		b := h.book()
		b.mu.Lock()
		b.running = map[string]bool{jobKey: true}
		b.dirty = map[string]bool{}
		b.backoff = map[string]conversationTopicBackoff{jobKey: {
			signature: "old-signature", failures: 3, until: time.Now().Add(time.Hour), transient: false,
		}}
		b.mu.Unlock()

		h.s.applyConversationTopicsItemsSnapshot(t.Context(), h.resolved(), h.store.snap)

		if h.store.markCalls != 0 {
			t.Fatalf("MarkAssistantConversationTopicsStale called %d times for the empty failed board, want 0", h.store.markCalls)
		}
		got := h.store.snap.Board
		if got.Freshness != "error" || got.LastError != string(assistantwire.ConversationTopicModelError) {
			t.Fatalf("empty failed board was disguised as stale: %+v", got)
		}
		b.mu.Lock()
		_, backoffStill := b.backoff[jobKey]
		dirty := b.dirty[jobKey]
		force := b.force[jobKey]
		running := b.running[jobKey]
		b.mu.Unlock()
		if backoffStill {
			t.Fatal("the topic backoff was not cleared for the empty failed board")
		}
		if !dirty || !force {
			t.Fatalf("running job dirty=%v force=%v, want both true so an in-flight failure backoff cannot swallow the follow-up pass", dirty, force)
		}
		if !running {
			t.Fatal("the items handler must not clear the running flag")
		}
	})

	t.Run("content-bearing error board is marked stale and its last_error is cleared", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		key := h.key
		h.store.snap = &db.AssistantConversationTopicSnapshot{
			Board: db.AssistantConversationTopicBoardRow{
				LogicalConversationID: key.LogicalConversationID, MachineID: key.MachineID, Space: key.Space,
				Goal: "Keep the release goal", Freshness: "error", LastError: string(assistantwire.ConversationTopicModelError),
				CoveredThroughItemID: "item-7", CoveredThroughSeq: 7, Version: 2, UpdatedAt: conversationTopicTestAt,
				History: "h1", Epoch: 1, ProjectionVersion: 1,
			},
			Topics: []db.AssistantConversationTopicRow{conversationTopicRow("topic-a", "Existing topic", "needs_action")},
		}
		jobKey := conversationTopicJobKey(key)
		b := h.book()
		b.mu.Lock()
		b.backoff = map[string]conversationTopicBackoff{jobKey: {signature: "old", failures: 1, until: time.Now().Add(time.Hour)}}
		b.mu.Unlock()

		h.s.applyConversationTopicsItemsSnapshot(t.Context(), h.resolved(), h.store.snap)

		if h.store.markCalls != 1 {
			t.Fatalf("MarkStale calls = %d, want 1 for a content-bearing board", h.store.markCalls)
		}
		got := h.store.snap.Board
		if got.Freshness != "stale" || got.LastError != "" || got.Version != 3 {
			t.Fatalf("content error board transition = %+v, want stale with empty last_error version 3", got)
		}
		if got.Goal != "Keep the release goal" || got.CoveredThroughSeq != 7 {
			t.Fatalf("MarkStale dropped board content: %+v", got)
		}
		b.mu.Lock()
		_, backoffStill := b.backoff[jobKey]
		b.mu.Unlock()
		if backoffStill {
			t.Fatal("backoff was not cleared for the content board")
		}
	})

	t.Run("legacy stale board with leftover last_error clears last_error once and then stays quiet", func(t *testing.T) {
		h := newConversationTopics22454Harness(t)
		key := h.key
		h.store.snap = &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{
			LogicalConversationID: key.LogicalConversationID, MachineID: key.MachineID, Space: key.Space,
			Freshness: "stale", LastError: string(assistantwire.ConversationTopicModelError),
			CoveredThroughSeq: 0, Goal: "", Version: 4, UpdatedAt: conversationTopicTestAt,
			History: "h1", Epoch: 1, ProjectionVersion: 1,
		}}

		h.s.applyConversationTopicsItemsSnapshot(t.Context(), h.resolved(), h.store.snap)
		if h.store.markCalls != 1 {
			t.Fatalf("MarkStale calls = %d, want 1 to clear residual last_error", h.store.markCalls)
		}
		if h.store.snap.Board.Freshness != "stale" || h.store.snap.Board.LastError != "" || h.store.snap.Board.Version != 5 {
			t.Fatalf("legacy stale cleanup result = %+v, want stale with empty last_error version 5", h.store.snap.Board)
		}

		// Subsequent item arrives on the now-clean stale board: no redundant write.
		h.s.applyConversationTopicsItemsSnapshot(t.Context(), h.resolved(), h.store.snap)
		if h.store.markCalls != 1 {
			t.Fatalf("MarkStale calls after cleanup = %d, want still 1", h.store.markCalls)
		}
	})
}

// TestConversationTopics22454EmptyFailedBoardPredicate pins the exact cold-start failure shape the route guard uses.
func TestConversationTopics22454EmptyFailedBoardPredicate(t *testing.T) {
	live := conversationTopicRow("topic-a", "Existing", "needs_action")
	tombstone := live
	deletedAt := conversationTopicTestAt.Add(time.Minute)
	tombstone.DeletedAt = &deletedAt
	emptyError := &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{
		Freshness: "error", CoveredThroughSeq: 0, Goal: "",
	}}
	cases := []struct {
		name     string
		snapshot *db.AssistantConversationTopicSnapshot
		want     bool
	}{
		{"nil", nil, false},
		{"empty error cold start", emptyError, true},
		{"error with goal", &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{Freshness: "error", CoveredThroughSeq: 0, Goal: "Plan"}}, false},
		{"error with covered seq", &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{Freshness: "error", CoveredThroughSeq: 3}}, false},
		{"stale empty with last error", &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{Freshness: "stale", LastError: "model_error"}}, false},
		{"error with a live topic", &db.AssistantConversationTopicSnapshot{Board: emptyError.Board, Topics: []db.AssistantConversationTopicRow{live}}, false},
		{"error with only tombstones", &db.AssistantConversationTopicSnapshot{Board: emptyError.Board, Topics: []db.AssistantConversationTopicRow{tombstone}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := conversationTopicsEmptyFailedBoard(tc.snapshot); got != tc.want {
				t.Fatalf("conversationTopicsEmptyFailedBoard = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestConversationTopics22454InFlightFailureStillRunsDirtyFollowUpOnEmptyErrorBoard verifies that when a new item
// arrives while an organization pass on an empty error board is in flight, the in-flight attempt's failure backoff
// cannot suppress the dirty follow-up pass (the follow-up runs with force=true and clears that stale backoff).
func TestConversationTopics22454InFlightFailureStillRunsDirtyFollowUpOnEmptyErrorBoard(t *testing.T) {
	h := newConversationTopics22454Harness(t)
	key := h.key
	h.store.snap = &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{
		LogicalConversationID: key.LogicalConversationID, MachineID: key.MachineID, Space: key.Space,
		Freshness: "error", LastError: string(assistantwire.ConversationTopicModelError),
		CoveredThroughSeq: 0, Goal: "", Version: 1, UpdatedAt: conversationTopicTestAt,
		History: "h1", Epoch: 1, ProjectionVersion: 1,
	}}
	jobKey := conversationTopicJobKey(key)
	b := h.book()
	b.mu.Lock()
	b.running = map[string]bool{jobKey: true}
	b.dirty = map[string]bool{}
	b.force = map[string]bool{}
	b.mu.Unlock()

	// Simulate an item arriving while pass 1 is in flight on the empty error board.
	h.s.applyConversationTopicsItemsSnapshot(t.Context(), h.resolved(), h.store.snap)

	// Pass 1 fails and commits a new error + backoff on version 1 -> 2.
	h.model.errs = []error{errors.New("transient model failure")}
	if _, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), false); err != nil {
		t.Fatalf("pass 1 failure commit returned error: %v", err)
	}
	if h.store.snap.Board.Version != 2 || h.store.snap.Board.Freshness != "error" {
		t.Fatalf("after pass 1 failure board = %+v, want version=2 error", h.store.snap.Board)
	}

	// Consume dirty + force just as runConversationTopicJob does, and run pass 2.
	b.mu.Lock()
	dirty := b.dirty[jobKey]
	force := b.force[jobKey]
	delete(b.dirty, jobKey)
	delete(b.force, jobKey)
	b.mu.Unlock()
	if !dirty || !force {
		t.Fatalf("after pass 1 dirty=%v force=%v, want both true", dirty, force)
	}

	h.model.errs = nil
	h.model.fn = func(ai.Request) (conversationTopicModelResult, error) {
		return conversationTopicModelResult{
			Goal: "Ship the release",
			Topics: []conversationTopicModelTopic{{
				Title: "Confirm the release owner", Status: "needs_action", SourceItemID: "m2",
			}},
		}, nil
	}
	if _, err := h.s.organizeConversationTopicsWithOptions(t.Context(), h.resolved(), force); err != nil {
		t.Fatalf("pass 2 failed: %v", err)
	}
	if h.store.snap.Board.Freshness != "fresh" || h.store.snap.Board.Goal != "Ship the release" || len(h.store.snap.Topics) != 1 {
		t.Fatalf("pass 2 did not overcome pass 1 backoff and organize new item: %+v", h.store.snap)
	}
}
