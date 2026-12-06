//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type durableLogicalMemStore struct {
	*memLogicalStore
	*memHistoryStore
}

func (m *durableLogicalMemStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	return m.memHistoryStore.Setting(ctx, key, dst)
}
func (m *durableLogicalMemStore) PutSetting(ctx context.Context, key string, v any) error {
	return m.memHistoryStore.PutSetting(ctx, key, v)
}

type errObserveLogicalStore struct {
	*trackingLogicalStore
	observeErr error
}

func (m *errObserveLogicalStore) ObserveConversationSource(ctx context.Context, machine, session, history string) error {
	_ = m.trackingLogicalStore.ObserveConversationSource(ctx, machine, session, history)
	return m.observeErr
}

func TestObserveReadSourceSkipsUnchangedAndToleratesSwitchBusy(t *testing.T) {
	f := newFakeHub().withMachine()
	seg := reloadSegment("seg-1", 1, "single-chat", "claude", "claude", "active")
	seg.SourceHistory = "h1"
	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "single-chat",
		History:   "logical-h1",
		Segments:  []conversationlog.Segment{seg},
	}

	makeStore := func(observeErr error) *errObserveLogicalStore {
		return &errObserveLogicalStore{
			trackingLogicalStore: &trackingLogicalStore{
				memLogicalStore: &memLogicalStore{
					Store: newMemHistoryStore(),
					convs: map[[2]string]*db.LogicalConversation{
						{"server", "single-chat"}: conv,
					},
				},
			},
			observeErr: observeErr,
		}
	}

	t.Run("skips ObserveConversationSource when source history is unchanged", func(t *testing.T) {
		st := makeStore(db.ErrConversationSwitchBusy)
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h1",
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
					{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "hello"},
				},
			}, nil
		})
		page, err := s.logicalHistoryPage(t.Context(), st, conv, historyParams{SessionID: "single-chat", Turns: 2})
		if err != nil {
			t.Fatalf("logicalHistoryPage failed: %v", err)
		}
		if len(page.Items) != 2 {
			t.Fatalf("got %d items, want 2", len(page.Items))
		}
		st.mu.Lock()
		called := len(st.observed)
		st.mu.Unlock()
		if called != 0 {
			t.Fatalf("expected 0 ObserveConversationSource calls for unchanged history, got %d", called)
		}
	})

	t.Run("treats ErrConversationSwitchBusy during read observation as non-fatal", func(t *testing.T) {
		st := makeStore(db.ErrConversationSwitchBusy)
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h2",
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
					{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "hello"},
				},
			}, nil
		})
		page, err := s.logicalHistoryPage(t.Context(), st, conv, historyParams{SessionID: "single-chat", Turns: 2})
		if err != nil {
			t.Fatalf("logicalHistoryPage should ignore ErrConversationSwitchBusy on read observation, got: %v", err)
		}
		if len(page.Items) != 2 {
			t.Fatalf("got %d items, want 2", len(page.Items))
		}
		st.mu.Lock()
		observed := append([]string(nil), st.observed...)
		st.mu.Unlock()
		if len(observed) != 1 || observed[0] != "h2" {
			t.Fatalf("expected one observation attempt for h2, got %v", observed)
		}
	})

	t.Run("propagates non-busy observation errors", func(t *testing.T) {
		boom := errors.New("db down")
		st := makeStore(boom)
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return map[string]any{
				"history":  "h2",
				"to_seq":   2,
				"has_more": false,
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"},
				},
			}, nil
		})
		_, err := s.logicalHistoryPage(t.Context(), st, conv, historyParams{SessionID: "single-chat", Turns: 2})
		if !errors.Is(err, boom) {
			t.Fatalf("expected db error %v, got %v", boom, err)
		}
	})
}

func TestRetiredFrozenSegmentServesDurableHistoryWithoutLiveRead(t *testing.T) {
	f := newFakeHub().withMachine()
	frozenEnd := 2
	seg1 := reloadSegment("seg-1", 1, "retired-chat", "claude", "claude", "retired")
	seg1.SourceHistory = "h1"
	seg1.Offset = 0
	seg1.FrozenEnd = &frozenEnd

	seg2 := reloadSegment("seg-2", 2, "active-chat", "codex", "codex", "active")
	seg2.SourceHistory = "h2"
	seg2.Offset = 2

	conv := &db.LogicalConversation{
		MachineID: "server",
		SessionID: "retired-chat",
		History:   "logical-h1",
		Segments:  []conversationlog.Segment{seg1, seg2},
	}

	histStore := newMemHistoryStore()
	if err := histStore.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID:  "server",
		SessionID:  "retired-chat",
		History:    "h1",
		Revision:   10, // older than node session Rev=99 (trailing post-freeze write)
		FromSeq:    0,
		ThroughSeq: 2,
		Tail:       true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "frozen question"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "frozen answer"},
		},
	}); err != nil {
		t.Fatalf("PutConversationPage: %v", err)
	}

	st := &durableLogicalMemStore{
		memLogicalStore: &memLogicalStore{
			Store: histStore,
			convs: map[[2]string]*db.LogicalConversation{
				{"server", "retired-chat"}: conv,
			},
		},
		memHistoryStore: histStore,
	}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	// Simulate post-freeze trailing bytes moving the physical session Rev ahead of Postgres.
	f.setSessions("server",
		proto.Session{SessionID: "retired-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 99},
		proto.Session{SessionID: "active-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 5},
	)
	s.history.mu.Lock()
	if s.history.changes == nil {
		s.history.changes = map[searchKey]uint64{}
	}
	s.history.changes[searchKey{"server", "retired-chat"}]++
	s.history.mu.Unlock() // also mark dirty

	var retiredNodeCalls atomic.Int32
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p historyParams
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "retired-chat" {
			retiredNodeCalls.Add(1)
			return nil, errors.New("should not read retired frozen segment from live node")
		}
		return map[string]any{
			"history":  "h2",
			"to_seq":   1,
			"has_more": false,
			"items": []proto.Item{
				{ID: "u2", Seq: 1, Role: "user", Kind: proto.KindText, Text: "active follow-up"},
			},
		}, nil
	})

	before := 3 // page strictly into the retired frozen segment
	page, err := s.logicalHistoryPage(t.Context(), st, conv, historyParams{SessionID: "retired-chat", Before: &before, Limit: 20})
	if err != nil {
		t.Fatalf("logicalHistoryPage failed: %v", err)
	}
	if retiredNodeCalls.Load() != 0 {
		t.Fatalf("expected 0 live node reads for retired frozen segment, got %d", retiredNodeCalls.Load())
	}
	if page.Partial {
		t.Fatalf("expected non-partial page from fully covered retired frozen segment, got %+v", page)
	}
	if len(page.Items) != 2 || page.Items[0].Text != "frozen question" || page.Items[1].Text != "frozen answer" {
		t.Fatalf("unexpected items from retired frozen segment: %+v", page.Items)
	}
}

func TestBeginLogicalSwitchRefusesUnhealthyTargetLauncher(t *testing.T) {
	f := newFakeHub().withMachine()
	seg := placeholderSegment("seg-1", 1, "server", "switch-chat", "codex", "active")
	seg.Launcher, seg.SourceHistory = "fake-source", "h-switch-1"
	st := &switchGateMemStore{
		Store: newMemHistoryStore(),
		conv: &db.LogicalConversation{
			MachineID: "server", SessionID: "switch-chat", Epoch: 1, History: "logical-switch", Revision: 1,
			Segments: []conversationlog.Segment{seg},
		},
	}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	f.mu.Lock()
	f.known["switch-chat"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "switch-chat", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Rev: 1})
	f.answerNode("assistant.segment.check", func(_ string, _ json.RawMessage) (any, error) {
		return segmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
	})

	now := time.Now().UTC()
	s.models().HealthState().Mu.Lock()
	s.models().HealthState().Loaded = true
	s.models().HealthState().Recs = map[string]*models.LauncherHealth{
		models.HealthKey("server", "broken-codex"): {
			Machine:   "server",
			Launcher:  "broken-codex",
			Agent:     "codex",
			State:     models.HealthFailing,
			Error:     "upstream 503 service unavailable",
			CheckedAt: now,
			Fails:     2,
		},
		models.HealthKey("server", "healthy-claude"): {
			Machine:   "server",
			Launcher:  "healthy-claude",
			Agent:     "claude",
			State:     models.HealthOK,
			CheckedAt: now,
		},
	}
	s.models().HealthState().Mu.Unlock()

	_, err := s.beginLogicalSwitch(t.Context(), "server", "switch-chat", logicalSwitchRequest{
		MachineID:     "server",
		Launcher:      "broken-codex",
		OperationID:   "op-unhealthy-1",
		ExpectedEpoch: 1,
	})
	if err == nil {
		t.Fatal("expected beginLogicalSwitch to refuse failing target launcher")
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("expected *rpc.Error, got %T: %v", err, err)
	}
	if re.Code != CodeBadRequest || !strings.Contains(string(re.Data), "launcher_unhealthy") {
		t.Fatalf("unexpected rpc error code/data: code=%q data=%s msg=%q", re.Code, re.Data, re.Message)
	}
	if !strings.Contains(re.Message, "broken-codex") || !strings.Contains(re.Message, "healthy-claude") {
		t.Fatalf("expected error message to name failing launcher and healthy alternative, got %q", re.Message)
	}
}

func TestRelayPermanentRPCErrorBackoffAndCap(t *testing.T) {
	cases := []struct {
		err      error
		wantCode string
		wantPerm bool
	}{
		{errors.New("codex: session abc is archived. Run `codex unarchive abc` to unarchive it first. (-32600)"), "conversation_archived", true},
		{errors.New("codex: no rollout found for thread id 019d (-32600)"), "rollout_missing", true},
		{errors.New("codex: Invalid Request (-32600)"), "permanent_rpc_error", true},
		{errors.New("temporary network reset"), "", false},
	}
	for _, tc := range cases {
		code, perm := relayPermanentRPCError(tc.err)
		if code != tc.wantCode || perm != tc.wantPerm {
			t.Fatalf("relayPermanentRPCError(%q) = (%q, %v), want (%q, %v)", tc.err, code, perm, tc.wantCode, tc.wantPerm)
		}
	}

	gap := relayRetryGap
	capRetries := relayPermanentMaxRetries
	relayRetryGap = 10 * time.Second
	relayPermanentMaxRetries = 3
	t.Cleanup(func() {
		relayRetryGap = gap
		relayPermanentMaxRetries = capRetries
	})

	s, f := newQuietService(t)
	f.mu.Lock()
	f.known["conv1"] = true
	f.known["target1"] = true
	f.mu.Unlock()

	sender := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	target := proto.Session{SessionID: "target1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", sender, target)

	var attempts atomic.Int32
	archivedErr := errors.New("codex: session 11111111-2222-3333-4444-555555555555 is archived. Run `codex unarchive 11111111-2222-3333-4444-555555555555` to unarchive it first. (-32600)")
	f.mu.Lock()
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		f.failAssistant = nil
		if p["session_id"] == "target1" {
			attempts.Add(1)
			f.failAssistant = archivedErr
		}
	}
	f.mu.Unlock()

	msg := relayMsg{From: "conv1", FromTitle: "Main", Tool: "conversation_send", Text: "hello archived", At: time.Now().UTC()}
	s.queueRelay("target1", msg)
	msgID := relayMsgID("target1", msg)
	ageFailure := func(age time.Duration) {
		past := time.Now().Add(-age)
		s.relays.mu.Lock()
		s.relays.failedAt["target1"] = past
		if per := s.relays.msgFailedAt["target1"]; per != nil {
			per[msgID] = past
		}
		s.relays.mu.Unlock()
	}

	// Attempt 1: fails with archived error, stays queued with 1x backoff (10s).
	drainSettled(t, s, target)
	if got := attempts.Load(); got != 1 {
		t.Fatalf("after attempt 1: attempts=%d, want 1", got)
	}
	if got := s.queuedFor("target1"); got != 1 {
		t.Fatalf("after attempt 1: queued=%d, want 1", got)
	}
	s.relays.mu.Lock()
	backoff1 := s.relays.msgBackoff["target1"][msgID]
	s.relays.mu.Unlock()
	if backoff1 != 10*time.Second {
		t.Fatalf("attempt 1 backoff = %s, want 10s", backoff1)
	}
	// Immediate re-drain must be held by 1x backoff.
	drainSettled(t, s, target)
	if got := attempts.Load(); got != 1 {
		t.Fatalf("early drain bypassed 1x backoff: attempts=%d, want 1", got)
	}

	// Advance past 1x backoff (11s > 10s) for attempt 2 (sets 2x backoff = 20s).
	ageFailure(11 * time.Second)
	drainSettled(t, s, target)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("after attempt 2: attempts=%d, want 2", got)
	}
	if got := s.queuedFor("target1"); got != 1 {
		t.Fatalf("after attempt 2: queued=%d, want 1", got)
	}
	s.relays.mu.Lock()
	backoff2 := s.relays.msgBackoff["target1"][msgID]
	s.relays.mu.Unlock()
	if backoff2 != 20*time.Second {
		t.Fatalf("attempt 2 backoff = %s, want 20s", backoff2)
	}
	// At 15s (> 10s base gap, < 20s 2x backoff), re-drain must still be held!
	ageFailure(15 * time.Second)
	drainSettled(t, s, target)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("drain at 15s bypassed 2x (20s) exponential backoff: attempts=%d, want 2", got)
	}

	// Advance past 2x backoff (21s > 20s) for attempt 3 -> permanently retired and sender notified.
	ageFailure(21 * time.Second)
	drainSettled(t, s, target)
	if got := attempts.Load(); got != 3 {
		t.Fatalf("after attempt 3: attempts=%d, want 3", got)
	}
	if got := s.queuedFor("target1"); got != 0 {
		t.Fatalf("after attempt 3 (max cap): queued=%d, want 0 (retired)", got)
	}
	// Confirm no further retries fire.
	drainSettled(t, s, target)
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected retries to stop permanently at 3, got %d", got)
	}
}
