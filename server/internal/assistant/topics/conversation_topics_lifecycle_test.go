package topics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type topicsLifecycleNilHost struct{ Host }

type topicsLifecycleHost struct {
	*platformtest.FakeBase
	topicsLifecycleNilHost

	mu             sync.Mutex
	runCtxOverride bool
	runCtx         context.Context
	auto           bool
	model          JSONModel
	items          []proto.Item
	spaceConvFn    func(context.Context, string, string, *string) (proto.Session, error)
	mux            *http.ServeMux
	eventCalls     atomic.Int32
}

func newTopicsLifecycleHost(t *testing.T, store platform.Store) *topicsLifecycleHost {
	t.Helper()
	base := platformtest.NewBase(t)
	base.SetStore(store)
	return &topicsLifecycleHost{
		FakeBase: base,
		auto:     true,
		mux:      http.NewServeMux(),
	}
}

func (h *topicsLifecycleHost) RunCtx() context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runCtxOverride {
		return h.runCtx
	}
	return h.FakeBase.RunCtx()
}

func (h *topicsLifecycleHost) SetRunCtx(ctx context.Context) {
	h.mu.Lock()
	h.runCtxOverride = true
	h.runCtx = ctx
	h.mu.Unlock()
}

func (h *topicsLifecycleHost) AutoOn(context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.auto
}

func (h *topicsLifecycleHost) SetAuto(v bool) {
	h.mu.Lock()
	h.auto = v
	h.mu.Unlock()
}

func (h *topicsLifecycleHost) KnowledgeModel() JSONModel {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.model
}

func (h *topicsLifecycleHost) Handle(pattern string, fn http.HandlerFunc) {
	h.mux.HandleFunc(pattern, fn)
}

func (h *topicsLifecycleHost) WithRequestDeviceMemo(ctx context.Context) context.Context { return ctx }
func (h *topicsLifecycleHost) RequestMachine(context.Context, string) string             { return "m1" }
func (h *topicsLifecycleHost) PhysicalAliases(machine string) []string                   { return []string{machine} }
func (h *topicsLifecycleHost) PhysicalSameMachine(a, b string) bool                      { return a == b }
func (h *topicsLifecycleHost) Persistent(context.Context, string, string) bool           { return true }
func (h *topicsLifecycleHost) ConversationLink(session, machine string) string {
	return "/c/" + machine + "/" + session
}
func (h *topicsLifecycleHost) LogicalConversationSpace(context.Context, *db.LogicalConversation) (string, bool) {
	return "", true
}
func (h *topicsLifecycleHost) TodoOpen(context.Context, string) bool { return false }
func (h *topicsLifecycleHost) TodoViews(context.Context, []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	return nil
}
func (h *topicsLifecycleHost) ConversationEvent(context.Context, string, any) {
	h.eventCalls.Add(1)
}
func (h *topicsLifecycleHost) LogicalFullItem(_ context.Context, _ *db.LogicalConversation, _ string, p durablehistory.Params) (json.RawMessage, error) {
	h.mu.Lock()
	items := append([]proto.Item(nil), h.items...)
	h.mu.Unlock()
	for _, it := range items {
		if it.ID == p.ItemID {
			return json.Marshal(it)
		}
	}
	return nil, errors.New("item not found")
}
func (h *topicsLifecycleHost) LogicalHistoryPage(_ context.Context, _ LogicalStore, _ *db.LogicalConversation, p durablehistory.Params) (durablehistory.Page, error) {
	h.mu.Lock()
	items := append([]proto.Item(nil), h.items...)
	h.mu.Unlock()
	after := 0
	if p.After != nil {
		after = *p.After
	}
	var out []proto.Item
	maxSeq := 0
	for _, it := range items {
		if p.From != nil && it.Seq < *p.From {
			continue
		}
		if p.Through != nil && it.Seq > *p.Through {
			continue
		}
		if p.After != nil && it.Seq <= after {
			continue
		}
		out = append(out, it)
		if it.Seq > maxSeq {
			maxSeq = it.Seq
		}
	}
	var toSeq *int
	if maxSeq > 0 {
		toSeq = &maxSeq
	}
	return durablehistory.Page{Items: out, ToSeq: toSeq}, nil
}
func (h *topicsLifecycleHost) SpaceConversationOnMachine(ctx context.Context, machine, id string, in *string) (proto.Session, error) {
	h.mu.Lock()
	fn := h.spaceConvFn
	h.mu.Unlock()
	if fn != nil {
		return fn(ctx, machine, id, in)
	}
	return proto.Session{}, errors.New("not listed")
}

type topicsLifecycleStore struct {
	platform.Store
	conversationTopicStore

	mu          sync.Mutex
	logical     *db.LogicalConversation
	snap        *db.AssistantConversationTopicSnapshot
	addedRows   []db.AssistantConversationTopicRow
	patchedRows []db.AssistantConversationTopicRow
}

func (s *topicsLifecycleStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logical == nil {
		return nil, nil
	}
	copied := *s.logical
	return &copied, nil
}

func (s *topicsLifecycleStore) AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap == nil {
		return nil, nil
	}
	copied := *s.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), s.snap.Topics...)
	return &copied, nil
}

func (s *topicsLifecycleStore) ApplyAssistantConversationTopicsAutomatic(_ context.Context, _ db.AssistantConversationTopicKey,
	expected int64, board db.AssistantConversationTopicBoardRow, topics []db.AssistantConversationTopicRow, _ ...string) (*db.AssistantConversationTopicSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap != nil && s.snap.Board.Version != expected {
		return nil, db.ErrAssistantConversationTopicVersion
	}
	board.Version = expected + 1
	if s.snap != nil && len(topics) == 0 && board.Freshness == "error" {
		topics = s.snap.Topics
	}
	s.snap = &db.AssistantConversationTopicSnapshot{
		Board:  board,
		Topics: append([]db.AssistantConversationTopicRow(nil), topics...),
	}
	copied := *s.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), s.snap.Topics...)
	return &copied, nil
}

func (s *topicsLifecycleStore) ApplyAssistantConversationTopicUserAdd(_ context.Context, key db.AssistantConversationTopicKey,
	expected int64, row db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addedRows = append(s.addedRows, row)
	var topics []db.AssistantConversationTopicRow
	if s.snap != nil {
		topics = append([]db.AssistantConversationTopicRow(nil), s.snap.Topics...)
	}
	topics = append(topics, row)
	s.snap = &db.AssistantConversationTopicSnapshot{
		Board: db.AssistantConversationTopicBoardRow{
			LogicalConversationID: key.LogicalConversationID,
			MachineID:             key.MachineID,
			Space:                 key.Space,
			Version:               expected + 1,
			Freshness:             "fresh",
		},
		Topics: topics,
	}
	copied := *s.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), s.snap.Topics...)
	return &copied, nil
}

func (s *topicsLifecycleStore) ApplyAssistantConversationTopicUserPatch(_ context.Context, key db.AssistantConversationTopicKey,
	expected int64, row db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.patchedRows = append(s.patchedRows, row)
	var topics []db.AssistantConversationTopicRow
	if s.snap != nil {
		for _, old := range s.snap.Topics {
			if old.ID == row.ID {
				topics = append(topics, row)
			} else {
				topics = append(topics, old)
			}
		}
	}
	s.snap = &db.AssistantConversationTopicSnapshot{
		Board: db.AssistantConversationTopicBoardRow{
			LogicalConversationID: key.LogicalConversationID,
			MachineID:             key.MachineID,
			Space:                 key.Space,
			Version:               expected + 1,
			Freshness:             "fresh",
		},
		Topics: topics,
	}
	copied := *s.snap
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), s.snap.Topics...)
	return &copied, nil
}

type topicsFuncModel struct {
	fn func(context.Context, ai.Request, any) error
}

func (m topicsFuncModel) JSONRequest(ctx context.Context, req ai.Request, out any) error {
	return m.fn(ctx, req, out)
}

func TestOrganizeNilModelAndConcurrentSetModel(t *testing.T) {
	t.Run("nil model fails cleanly without panicking", func(t *testing.T) {
		logical := &db.LogicalConversation{MachineID: "m1", SessionID: "conv-nil-model", History: "h1", Epoch: 1, ProjectionVersion: 1}
		store := &topicsLifecycleStore{logical: logical}
		h := newTopicsLifecycleHost(t, store)
		h.items = []proto.Item{{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Review release plan"}}
		c := New(h)
		c.conversationTopicWorkers.After = func(time.Duration, func()) *time.Timer { return nil }
		resolved := ConversationTopicResolved{
			Key:     db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-nil-model"},
			Logical: logical,
			Store:   store,
		}

		panicked := false
		var panicVal any
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicked = true
					panicVal = r
				}
			}()
			_ = c.Organize(t.Context(), resolved)
		}()
		if panicked {
			t.Fatalf("Organize panicked with nil model: %v", panicVal)
		}
		if store.snap == nil || store.snap.Board.Freshness != "error" || store.snap.Board.LastError != string(assistantwire.ConversationTopicModelError) {
			t.Fatalf("expected recorded model_error board when model is nil, got %+v", store.snap)
		}
	})

	t.Run("concurrent SetJSONModel and conversationTopicModel stay race-free", func(t *testing.T) {
		h := newTopicsLifecycleHost(t, nil)
		m1 := topicsFuncModel{fn: func(context.Context, ai.Request, any) error { return nil }}
		m2 := topicsFuncModel{fn: func(context.Context, ai.Request, any) error { return nil }}
		h.model = m1
		c := New(h)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 200 {
				if i%2 == 0 {
					c.SetJSONModel(m2)
				} else {
					c.SetJSONModel(nil)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				_ = c.conversationTopicModel()
			}
		}()
		wg.Wait()
	})
}

func TestWorkerLifecycleRunCtxAndTimerBounds(t *testing.T) {
	t.Run("canceling RunCtx cancels in-flight organization job promptly", func(t *testing.T) {
		logical := &db.LogicalConversation{MachineID: "m1", SessionID: "conv-cancel", History: "h1", Epoch: 1, ProjectionVersion: 1}
		store := &topicsLifecycleStore{logical: logical}
		h := newTopicsLifecycleHost(t, store)
		h.items = []proto.Item{{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Long running pass"}}
		runCtx, cancelRun := context.WithCancel(t.Context())
		defer cancelRun()
		h.SetRunCtx(runCtx)

		started := make(chan struct{})
		h.model = topicsFuncModel{fn: func(ctx context.Context, _ ai.Request, _ any) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}}
		c := New(h)
		c.conversationTopicWorkers.After = func(time.Duration, func()) *time.Timer { return nil }

		done := make(chan struct{})
		go func() {
			defer close(done)
			c.runConversationTopicJob(conversationTopicJob{machine: "m1", id: "conv-cancel", manual: true})
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("model call did not start")
		}
		cancelRun()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("in-flight organization job ignored RunCtx cancellation")
		}
	})

	t.Run("nil RunCtx does not panic in retry scheduling or worker loop", func(t *testing.T) {
		logical := &db.LogicalConversation{MachineID: "m1", SessionID: "conv-nil-runctx", History: "h1", Epoch: 1, ProjectionVersion: 1}
		store := &topicsLifecycleStore{logical: logical}
		h := newTopicsLifecycleHost(t, store)
		h.SetRunCtx(nil)
		h.SetAuto(false)
		c := New(h)

		panicked := false
		var panicVal any
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicked = true
					panicVal = r
				}
			}()
			key := db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-nil-runctx"}
			c.conversationTopicsRecordTransient(key, "sig")
			c.scheduleConversationTopicRetry(key, time.Hour)
			c.runConversationTopicJob(conversationTopicJob{machine: "m1", id: "conv-nil-runctx"})
		}()
		if panicked {
			t.Fatalf("nil RunCtx caused panic: %v", panicVal)
		}
	})

	t.Run("clear backoff does not leak timerGen and synchronous callback does not leak timers", func(t *testing.T) {
		h := newTopicsLifecycleHost(t, nil)
		c := New(h)
		for i := range 50 {
			c.conversationTopicsClearBackoff(db.AssistantConversationTopicKey{
				MachineID:             "m1",
				LogicalConversationID: fmt.Sprintf("conv-%02d", i),
			})
		}
		b := &c.conversationTopicWorkers
		b.Mu.Lock()
		genCount := len(b.timerGen)
		b.Mu.Unlock()
		if genCount != 0 {
			t.Fatalf("timerGen grew without active timers: len=%d, want 0", genCount)
		}

		// Simulate afterFn invoking its callback before returning a non-nil *time.Timer.
		key := db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-sync-timer"}
		h.SetAuto(false)
		b.Mu.Lock()
		b.Backoff = map[string]ConversationTopicBackoff{conversationTopicJobKey(key): {Failures: 1, Transient: true}}
		b.Running = map[string]bool{conversationTopicJobKey(key): true}
		b.manual = map[string]bool{conversationTopicJobKey(key): true}
		b.Mu.Unlock()

		dummyTimer := time.NewTimer(time.Hour)
		defer dummyTimer.Stop()
		b.After = func(_ time.Duration, fn func()) *time.Timer {
			fn()
			return dummyTimer
		}
		c.scheduleConversationTopicRetry(key, time.Millisecond)

		b.Mu.Lock()
		leakedTimers := len(b.timers)
		leakedGens := len(b.timerGen)
		b.Mu.Unlock()
		if leakedTimers != 0 || leakedGens != 0 {
			t.Fatalf("synchronous callback leaked timer state: timers=%d timerGen=%d", leakedTimers, leakedGens)
		}

		// Recording a transient failure must also stop any stale timer when max retries stop re-arming.
		staleTimer := time.NewTimer(time.Hour)
		defer staleTimer.Stop()
		jobKey := conversationTopicJobKey(key)
		b.Mu.Lock()
		b.timers = map[string]*time.Timer{jobKey: staleTimer}
		b.Mu.Unlock()
		c.conversationTopicsRecordTransientWithBounds(key, "sig-2", false, 0, conversationTopicNotReadyBackoffMax)
		b.Mu.Lock()
		remainingTimers := len(b.timers)
		b.Mu.Unlock()
		if remainingTimers != 0 {
			t.Fatalf("transient backoff record left stale timer behind: len=%d", remainingTimers)
		}
	})

	t.Run("conversationTopicsChanged skips scheduling when RunCtx is already canceled", func(t *testing.T) {
		h := newTopicsLifecycleHost(t, nil)
		runCtx, cancelRun := context.WithCancel(t.Context())
		cancelRun()
		h.SetRunCtx(runCtx)
		c := New(h)
		c.conversationTopicsChanged(db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-stopped"}, 2)
		c.conversationTopicEvents.mu.Lock()
		pending := len(c.conversationTopicEvents.pending)
		c.conversationTopicEvents.mu.Unlock()
		if pending != 0 {
			t.Fatalf("canceled RunCtx still queued notification event: pending=%d", pending)
		}
	})
}

func TestManualRefreshDoesNotAuthorizeSubsequentAutoPassWhenOff(t *testing.T) {
	logical := &db.LogicalConversation{MachineID: "m1", SessionID: "conv-manual-leak", History: "h1", Epoch: 1, ProjectionVersion: 1}
	store := &topicsLifecycleStore{logical: logical}
	h := newTopicsLifecycleHost(t, store)
	h.items = []proto.Item{{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Initial topic"}}
	h.SetAuto(false)

	pass1Started := make(chan struct{})
	releasePass1 := make(chan struct{})
	var calls atomic.Int32
	h.model = topicsFuncModel{fn: func(_ context.Context, _ ai.Request, out any) error {
		n := calls.Add(1)
		if n == 1 {
			close(pass1Started)
			<-releasePass1
		}
		res := out.(*ConversationTopicModelResult)
		res.Goal = "Track task"
		res.Topics = []ModelTopic{{ID: "t1", Title: "Initial topic", Status: "needs_action", SourceItemID: "m1"}}
		return nil
	}}

	c := New(h)
	key := db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-manual-leak"}
	jobKey := conversationTopicJobKey(key)
	c.conversationTopicWorkers.Running = map[string]bool{jobKey: true}
	c.conversationTopicWorkers.Dirty = map[string]bool{}
	c.conversationTopicWorkers.Force = map[string]bool{}
	c.conversationTopicWorkers.manual = map[string]bool{jobKey: true}

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.runConversationTopicJob(conversationTopicJob{machine: "m1", id: "conv-manual-leak", force: true, manual: true})
	}()

	select {
	case <-pass1Started:
	case <-time.After(2 * time.Second):
		t.Fatal("manual pass did not start")
	}

	// Simulate a new turn item and automatic dirty event arriving while the manual refresh is in flight and AutoOn is off.
	h.mu.Lock()
	h.items = append(h.items, proto.Item{ID: "item-2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Follow-up turn while auto is off"})
	h.mu.Unlock()
	c.conversationTopicsDirty(key)
	close(releasePass1)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not exit")
	}

	if got := calls.Load(); got != 1 {
		t.Fatalf("non-manual dirty follow-up ran while AutoOn was off: model calls = %d, want 1", got)
	}
}

func TestSendReceiptAndRouteTargetNormalization(t *testing.T) {
	t.Run("urgent interject receipt and parenthesized title receipt prove delivery", func(t *testing.T) {
		const targetFull = "conv-target-00001234"
		cases := []struct {
			name    string
			receipt string
		}{
			{
				name:    "urgent interject delivery",
				receipt: `Sent urgently to "Alpha" (` + targetFull + `) by interjecting into its running turn.`,
			},
			{
				name:    "title containing closing paren and period",
				receipt: "Sent to \u300cFix (v2). Deploy\u300d (" + targetFull + ").",
			},
			{
				name:    "title containing paren-period with archived suffix",
				receipt: "Sent to \u300cRelease (1.0). Plan\u300d (" + targetFull + "). It was archived; it is back in the list.",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				delivered, queued, gotID := parseConversationSendReceipt(proto.Item{Kind: proto.KindToolResult, Text: tc.receipt})
				if !delivered || queued || gotID != targetFull {
					t.Fatalf("parseConversationSendReceipt(%q) = (%v, %v, %q), want (true, false, %q)", tc.receipt, delivered, queued, gotID, targetFull)
				}

				h := newTopicsLifecycleHost(t, nil)
				h.spaceConvFn = func(context.Context, string, string, *string) (proto.Session, error) {
					return proto.Session{SessionID: targetFull}, nil
				}
				c := New(h)
				resolved := ConversationTopicResolved{Key: db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-src"}}
				items := []proto.Item{
					{ID: "item-send", Seq: 1, Kind: proto.KindToolUse, ToolUseID: "tu-1", ToolName: "conversation_send",
						ToolInput: json.RawMessage(`{"id":"conv-tar","text":"Please handle this"}`)},
					{ID: "item-res", Seq: 2, Kind: proto.KindToolResult, ToolUseID: "tu-1", Text: tc.receipt},
				}
				topic := db.AssistantConversationTopicRow{
					ID:                   "topic-1",
					Status:               "handed_off",
					TargetConversationID: targetFull,
					SourceItemID:         "item-send",
				}
				if proof := c.conversationTopicProofFromItems(t.Context(), resolved, nil, topic, items); proof != "delivered" {
					t.Fatalf("proof = %q, want delivered", proof)
				}
			})
		}
	})

	t.Run("POST and PATCH normalize archived prefix target via send receipt before persisting", func(t *testing.T) {
		const targetFull = "conv-target-00001234"
		logical := &db.LogicalConversation{MachineID: "m1", SessionID: "conv-route", History: "h1", Epoch: 1, ProjectionVersion: 1}
		store := &topicsLifecycleStore{logical: logical}
		h := newTopicsLifecycleHost(t, store)
		h.items = []proto.Item{
			{ID: "item-send", Seq: 1, Kind: proto.KindToolUse, ToolUseID: "tu-1", ToolName: "conversation_send",
				ToolInput: json.RawMessage(`{"id":"conv-tar","text":"Take over deployment"}`)},
			{ID: "item-res", Seq: 2, Kind: proto.KindToolResult, ToolUseID: "tu-1",
				Text: "Sent to \u300cTarget\u300d (" + targetFull + ")."},
		}
		// Target conversation is no longer in live session registry.
		h.spaceConvFn = func(context.Context, string, string, *string) (proto.Session, error) {
			return proto.Session{}, errors.New("not listed")
		}
		c := New(h)
		c.Routes()

		// POST /topics/items with 8-char prefix target.
		addBody := `{"id":"t-hand","title":"Handoff task","status":"handed_off","target_conversation_id":"conv-tar","source_item_id":"item-send","expected_version":0}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv-route/topics/items", bytes.NewBufferString(addBody))
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST status = %d body = %s", rec.Code, rec.Body.String())
		}
		if len(store.addedRows) != 1 || store.addedRows[0].TargetConversationID != targetFull {
			t.Fatalf("POST stored TargetConversationID = %q, want canonical %q", store.addedRows[0].TargetConversationID, targetFull)
		}

		// PATCH /topics/items/{item_id} with 8-char prefix target.
		patchBody := `{"expected_version":1,"status":"handed_off","target_conversation_id":"conv-tar","source_item_id":"item-send"}`
		req2 := httptest.NewRequest(http.MethodPatch, "/api/v1/assistant/conversations/conv-route/topics/items/t-hand", bytes.NewBufferString(patchBody))
		rec2 := httptest.NewRecorder()
		h.mux.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("PATCH status = %d body = %s", rec2.Code, rec2.Body.String())
		}
		if len(store.patchedRows) != 1 || store.patchedRows[0].TargetConversationID != targetFull {
			t.Fatalf("PATCH stored TargetConversationID = %q, want canonical %q", store.patchedRows[0].TargetConversationID, targetFull)
		}
	})
}

func TestOrganizeSuppressesRemovalsWhenSanitizeDropsProposal(t *testing.T) {
	logical := &db.LogicalConversation{MachineID: "m1", SessionID: "conv-merge-drop", History: "h1", Epoch: 1, ProjectionVersion: 1}
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	store := &topicsLifecycleStore{
		logical: logical,
		snap: &db.AssistantConversationTopicSnapshot{
			Board: db.AssistantConversationTopicBoardRow{
				LogicalConversationID: "conv-merge-drop",
				MachineID:             "m1",
				Version:               1,
				Freshness:             "stale",
				Goal:                  "Existing goal",
			},
			Topics: []db.AssistantConversationTopicRow{
				{LogicalConversationID: "conv-merge-drop", ID: "saved", Title: "Important existing topic", Status: "needs_action", SourceItemID: "item-0", UpdatedAt: now},
			},
		},
	}
	h := newTopicsLifecycleHost(t, store)
	h.items = []proto.Item{
		{ID: "item-1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Merge the saved topic into a consolidated item"},
		{ID: "item-2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Tracking follow-up work"},
	}
	h.model = topicsFuncModel{fn: func(_ context.Context, _ ai.Request, out any) error {
		res := out.(*ConversationTopicModelResult)
		res.Goal = "Updated goal"
		res.Topics = []ModelTopic{
			// Invalid merge destination dropped by Sanitize (unknown source_item_id).
			{ID: "merged", Title: "Consolidated topic", Status: "needs_action", SourceItemID: "m99"},
			// Valid sibling proposal so Sanitize succeeds with partial output.
			{ID: "other", Title: "Follow-up work", Status: "needs_action", SourceItemID: "m2"},
		}
		res.RemovedTopicIDs = []string{"saved"}
		return nil
	}}
	c := New(h)
	c.conversationTopicWorkers.After = func(time.Duration, func()) *time.Timer { return nil }
	resolved := ConversationTopicResolved{
		Key:     db.AssistantConversationTopicKey{MachineID: "m1", LogicalConversationID: "conv-merge-drop"},
		Logical: logical,
		Store:   store,
	}
	if err := c.Organize(t.Context(), resolved); err != nil {
		t.Fatalf("Organize failed: %v", err)
	}
	foundSaved := false
	for _, row := range store.snap.Topics {
		if row.ID == "saved" {
			foundSaved = true
		}
	}
	if !foundSaved {
		t.Fatalf("saved topic was deleted even though merge proposal was dropped during sanitization: %+v", store.snap.Topics)
	}
}

func TestReconcileTopicsProperties(t *testing.T) {
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	statuses := []string{"needs_action", "handed_off", "resolved"}
	evidences := []string{"none", "queued", "todo", "delivered"}

	rapid.Check(t, func(rt *rapid.T) {
		curN := rapid.IntRange(0, db.AssistantConversationTopicsMost+4).Draw(rt, "curN")
		current := make([]db.AssistantConversationTopicRow, 0, curN)
		curByID := make(map[string]db.AssistantConversationTopicRow, curN)
		for i := range curN {
			id := fmt.Sprintf("cur-%02d", i)
			status := rapid.SampledFrom(statuses).Draw(rt, fmt.Sprintf("cur_st_%d", i))
			res := ""
			if status == "resolved" {
				res = "done"
			}
			override := rapid.Bool().Draw(rt, fmt.Sprintf("cur_ov_%d", i))
			var delAt *time.Time
			if rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("cur_del_%d", i)) == 0 {
				ts := base.Add(time.Duration(i+1) * time.Minute)
				delAt = &ts
			}
			row := db.AssistantConversationTopicRow{
				LogicalConversationID: "conv-prop",
				ID:                    id,
				Title:                 fmt.Sprintf("Current topic %d", i),
				Status:                status,
				Resolution:            res,
				TodoID:                "todo_1",
				UserOverride:          override,
				DeletedAt:             delAt,
				UpdatedAt:             base.Add(time.Duration(i) * time.Second),
			}
			current = append(current, row)
			curByID[id] = row
		}

		propN := rapid.IntRange(0, db.AssistantConversationTopicsMost+2).Draw(rt, "propN")
		proposed := make([]db.AssistantConversationTopicRow, 0, propN)
		evidence := make(map[string]string, propN)
		usedProp := make(map[string]bool, propN)
		for i := range propN {
			var id string
			if curN > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("reuse_%d", i)) {
				id = fmt.Sprintf("cur-%02d", rapid.IntRange(0, curN-1).Draw(rt, fmt.Sprintf("reuse_idx_%d", i)))
			} else {
				id = fmt.Sprintf("new-%02d", i)
			}
			if usedProp[id] {
				continue
			}
			usedProp[id] = true
			status := rapid.SampledFrom(statuses).Draw(rt, fmt.Sprintf("prop_st_%d", i))
			res := ""
			if status == "resolved" {
				res = "resolved by model"
			}
			ev := rapid.SampledFrom(evidences).Draw(rt, fmt.Sprintf("prop_ev_%d", i))
			todoID, targetID := "", ""
			if rapid.Bool().Draw(rt, fmt.Sprintf("prop_todo_%d", i)) {
				todoID = "todo_2"
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("prop_tgt_%d", i)) {
				targetID = "conv-peer-00001234"
			}
			proposed = append(proposed, db.AssistantConversationTopicRow{
				LogicalConversationID: "conv-prop",
				ID:                    id,
				Title:                 fmt.Sprintf("Proposed %s", id),
				Status:                status,
				Resolution:            res,
				TodoID:                todoID,
				TargetConversationID:  targetID,
				UpdatedAt:             base.Add(time.Hour),
			})
			evidence[id] = ev
		}

		remN := rapid.IntRange(0, 6).Draw(rt, "remN")
		removed := make([]string, 0, remN)
		for i := range remN {
			if curN > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("rem_cur_%d", i)) {
				removed = append(removed, fmt.Sprintf("cur-%02d", rapid.IntRange(0, curN-1).Draw(rt, fmt.Sprintf("rem_idx_%d", i))))
			} else {
				removed = append(removed, fmt.Sprintf("missing-%d", i))
			}
		}

		got, err := reconcileConversationTopicsWithRemovals(current, proposed, removed, evidence)
		if err != nil {
			return
		}

		outByID := make(map[string]db.AssistantConversationTopicRow, len(got.Topics))
		liveCount := 0
		for _, row := range got.Topics {
			if _, dup := outByID[row.ID]; dup {
				rt.Fatalf("duplicate topic ID %q in reconcile output", row.ID)
			}
			outByID[row.ID] = row
			if row.DeletedAt == nil {
				liveCount++
			}
		}
		if liveCount > db.AssistantConversationTopicsMost {
			rt.Fatalf("live topic count %d exceeded limit %d", liveCount, db.AssistantConversationTopicsMost)
		}

		prunedSet := make(map[string]bool, len(got.pruned))
		for _, id := range got.pruned {
			prunedSet[id] = true
			old, existed := curByID[id]
			if !existed {
				rt.Fatalf("pruned non-existent topic %q", id)
			}
			if old.UserOverride || old.DeletedAt != nil {
				rt.Fatalf("pruned protected topic %q (override=%v deleted=%v)", id, old.UserOverride, old.DeletedAt != nil)
			}
			if _, stillPresent := outByID[id]; stillPresent {
				rt.Fatalf("pruned topic %q still present in output", id)
			}
		}

		for id, old := range curByID {
			if old.UserOverride || old.DeletedAt != nil {
				after, ok := outByID[id]
				if !ok {
					rt.Fatalf("protected topic %q vanished", id)
				}
				if after.Title != old.Title || after.Status != old.Status || after.Resolution != old.Resolution ||
					after.UserOverride != old.UserOverride || (after.DeletedAt == nil) != (old.DeletedAt == nil) {
					rt.Fatalf("protected topic %q modified: before=%+v after=%+v", id, old, after)
				}
			}
		}

		for _, cand := range proposed {
			if old, existed := curByID[cand.ID]; existed && (old.UserOverride || old.DeletedAt != nil) {
				continue
			}
			after, ok := outByID[cand.ID]
			if !ok {
				continue
			}
			if after.Status == "handed_off" {
				ev := evidence[cand.ID]
				verified := (ev == "todo" && after.TodoID != "") || (ev == "delivered" && after.TargetConversationID != "")
				if !verified {
					rt.Fatalf("unverified automatic handed_off survived: row=%+v evidence=%q", after, ev)
				}
			}
		}
	})
}
