package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type timeoutCleanupHub struct {
	*autoAgentHub
	cardMu sync.Mutex
	cards  map[string]proto.Interaction
}

func newTimeoutCleanupHub(cfg assistantwire.InboxConfig) *timeoutCleanupHub {
	return &timeoutCleanupHub{
		autoAgentHub: newAutoAgentHub(cfg),
		cards:        map[string]proto.Interaction{},
	}
}

func (h *timeoutCleanupHub) Tell(event string, params any) error {
	if event != assistantwire.EventFleetInteraction {
		return h.autoAgentHub.Tell(event, params)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil
	}
	var fi assistantwire.FleetInteraction
	if json.Unmarshal(raw, &fi) == nil && fi.Interaction.ID != "" {
		h.cardMu.Lock()
		h.cards[fi.Interaction.ID] = fi.Interaction
		h.cardMu.Unlock()
	}
	return nil
}

func (h *timeoutCleanupHub) hasCard(id string) bool {
	h.cardMu.Lock()
	defer h.cardMu.Unlock()
	_, ok := h.cards[id]
	return ok
}

type failingInboxPutStore struct {
	*autoAgentMemStore
	failPut atomic.Bool
}

func (f *failingInboxPutStore) PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
	if f.failPut.Load() {
		return errors.New("simulated inbox store write failure")
	}
	return f.autoAgentMemStore.PutInboxItem(ctx, id, data, updatedAt, doneAt)
}

func newTimeoutTestService(t *testing.T, st assistant.Store, hub *timeoutCleanupHub) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: &autoAgentFleetDevices{hub: hub.autoAgentHub},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	code, out := callPolicyHTTP(t, s, http.MethodGet, "/api/v1/inbox", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox = %d: %v", code, out)
	}
	return s
}

func TestServiceInboxTimeoutCleansUpBlockedTwinAndPreservesRetry(t *testing.T) {
	t.Run("timeout rejects pending card, interrupts Assistant twin, and Retry reuses session cleanly", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		started := now.Add(-20 * time.Minute)
		seedGenericDMItem(t, st, "example:chat:timeout-1", "chat:timeout-1", "Please check this request", now, func(row map[string]any) {
			row["handling"] = map[string]any{
				"owner":      "assistant",
				"state":      record.HandlingLooking,
				"machine_id": "server",
				"session_id": "twin-timeout-1",
			}
			row["agent"] = map[string]any{
				"state":           record.AgentRunning,
				"machine_id":      "server",
				"session_id":      "twin-timeout-1",
				"of":              "m1",
				"processing_turn": "turn-timeout-1",
				"started_at":      started,
			}
		})
		hub := newTimeoutCleanupHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{
				Enabled:        true,
				TimeoutMinutes: 15,
			},
		})
		// Real Inbox AI twin sessions have Assistant: true and sit in StatusBlocked with a pending card.
		hub.setSession("server", proto.Session{
			SessionID:           "twin-timeout-1",
			MachineID:           "server",
			Assistant:           true,
			Status:              proto.StatusBlocked,
			PendingInteractions: 1,
			UpdatedAt:           started,
		})
		s := newTimeoutTestService(t, st, hub)

		// Register a live pending approval card blocking twin-timeout-1 via interaction.create.
		cardCtx, cancelCard := context.WithCancel(context.Background())
		defer cancelCard()
		type nodeCardRes struct {
			res     proto.Resolution
			handled bool
			err     error
		}
		cardDone := make(chan nodeCardRes, 1)
		go func() {
			params, _ := json.Marshal(map[string]any{
				"interaction": proto.Interaction{
					ID:        "ix-timeout-blocked-1",
					MachineID: "server",
					SessionID: "twin-timeout-1",
					Kind:      proto.IxPermission,
					ToolName:  "read_file",
					ToolInput: json.RawMessage(`{"path":"/workspace/other/notes.md"}`),
					CreatedAt: now,
					ExpiresAt: now.Add(5 * time.Minute),
				},
			})
			reply, handled, err := s.NodeRequest(cardCtx, "server", "interaction.create", params)
			res, _ := reply.(proto.Resolution)
			cardDone <- nodeCardRes{res: res, handled: handled, err: err}
		}()
		waitUntil(t, "pending card registered", func() bool {
			return hub.hasCard("ix-timeout-blocked-1")
		})

		// Run an inbox collection pass -> handPass -> sweepInboxAgents times out the 20m-old turn.
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}

		// 1. Item transitions to HandlingFailed while keeping its twin session binding intact.
		waitUntil(t, "item marked HandlingFailed", func() bool {
			it := getItemState(t, s, "example:chat:timeout-1")
			h, _ := it["handling"].(map[string]any)
			return h != nil && h["state"] == record.HandlingFailed
		})

		// 2. Residual pending approval card is rejected fail-closed with inbox_turn_timeout (never auto-approved!).
		select {
		case got := <-cardDone:
			if got.err != nil || !got.handled {
				t.Fatalf("pending card NodeRequest failed: handled=%v err=%v", got.handled, got.err)
			}
			if got.res.Allow == nil || *got.res.Allow {
				t.Fatalf("SECURITY VIOLATION: timeout cleanup must fail closed with Allow=false, got %+v", got.res)
			}
			if got.res.Reason != "inbox_turn_timeout" || got.res.AnsweredBy != proto.AnsweredByAssistant {
				t.Fatalf("pending card expected inbox_turn_timeout by assistant, got %+v", got.res)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for residual pending card to be rejected on inbox timeout")
		}

		// 3. Soft interrupt (session.interrupt) is sent even though sess.Assistant == true.
		waitForInterrupt(t, hub.interruptDone, "twin-timeout-1")

		// 4. User clicks Retry -> must reuse the SAME twin-timeout-1 session without spawning a new one!
		code, out := callPolicyHTTP(t, s, http.MethodPost, "/api/v1/inbox/example:chat:timeout-1/retry", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("POST /retry = %d: %v", code, out)
		}
		retrySend := waitForChan(t, hub.sendDone, "retry delivery to existing twin session")
		if sid, _ := retrySend["session_id"].(string); sid != "twin-timeout-1" {
			t.Fatalf("retry sent to session %q, want reused twin-timeout-1", sid)
		}
		if hub.startCount() != 0 {
			t.Fatalf("retry must reuse existing twin session, startCount=%d", hub.startCount())
		}

		// 5. A new approval card raised during the retried turn must NOT be suppressed as a closed session!
		type nodeRes struct {
			res     proto.Resolution
			handled bool
			err     error
		}
		retryCardDone := make(chan nodeRes, 1)
		go func() {
			params, _ := json.Marshal(map[string]any{
				"interaction": proto.Interaction{
					ID:        "ix-after-retry-1",
					Kind:      proto.IxPermission,
					MachineID: "server",
					SessionID: "twin-timeout-1",
					ToolName:  "read_file",
					ToolInput: json.RawMessage(`{"path":"/workspace/other/after-retry.md"}`),
					CreatedAt: time.Now().UTC(),
					ExpiresAt: time.Now().Add(5 * time.Minute).UTC(),
				},
			})
			reply, handled, err := s.NodeRequest(cardCtx, "server", "interaction.create", params)
			res, _ := reply.(proto.Resolution)
			retryCardDone <- nodeRes{res: res, handled: handled, err: err}
		}()
		// The card must register and announce normally instead of being immediately auto-denied by inboxClosedSessionInteraction.
		waitUntil(t, "post-retry permission card announced (not suppressed)", func() bool {
			return hub.hasCard("ix-after-retry-1")
		})
		select {
		case early := <-retryCardDone:
			t.Fatalf("post-retry card was unexpectedly auto-resolved/suppressed: %+v", early)
		case <-time.After(100 * time.Millisecond):
		}
		// Cleanly release the pending NodeRequest waiter.
		cancelCard()
		<-retryCardDone
	})

	t.Run("preserves existing Suggestion and FromWaiting branches without interrupting session", func(t *testing.T) {
		st := newAutoAgentMemStore()
		now := time.Now().UTC()
		started := now.Add(-20 * time.Minute)
		seedGenericDMItem(t, st, "example:chat:sug-keep", "chat:sug-keep", "Keep standing suggestion", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": record.HandlingLooking, "machine_id": "server", "session_id": "twin-sug-keep"}
			row["agent"] = map[string]any{"state": record.AgentRunning, "machine_id": "server", "session_id": "twin-sug-keep", "of": "m1", "processing_turn": "turn-sug", "started_at": started}
			row["suggestion"] = map[string]any{"version": 1, "kind": "reply", "text": "Existing draft"}
		})
		seedGenericDMItem(t, st, "example:chat:wait-keep", "chat:wait-keep", "Return to waiting", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": record.HandlingLooking, "machine_id": "server", "session_id": "twin-wait-keep"}
			row["agent"] = map[string]any{"state": record.AgentRunning, "machine_id": "server", "session_id": "twin-wait-keep", "of": "m1", "processing_turn": "turn-wait", "back": record.HandlingWaiting, "started_at": started}
		})
		hub := newTimeoutCleanupHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{Enabled: true, TimeoutMinutes: 15},
		})
		hub.setSession("server", proto.Session{SessionID: "twin-sug-keep", MachineID: "server", Assistant: true, Status: proto.StatusWorking, UpdatedAt: started})
		hub.setSession("server", proto.Session{SessionID: "twin-wait-keep", MachineID: "server", Assistant: true, Status: proto.StatusWorking, UpdatedAt: started})
		s := newTimeoutTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "preserved branches settled", func() bool {
			h1, _ := getItemState(t, s, "example:chat:sug-keep")["handling"].(map[string]any)
			h2, _ := getItemState(t, s, "example:chat:wait-keep")["handling"].(map[string]any)
			return h1 != nil && h1["state"] == record.HandlingDone && h2 != nil && h2["state"] == record.HandlingWaiting
		})
		select {
		case sid := <-hub.interruptDone:
			t.Fatalf("unexpected interrupt on preserved branch session %q", sid)
		case <-time.After(150 * time.Millisecond):
		}
	})

	t.Run("store persistence failure rolls back timeout and skips cleanup", func(t *testing.T) {
		base := newAutoAgentMemStore()
		failStore := &failingInboxPutStore{autoAgentMemStore: base}
		now := time.Now().UTC()
		started := now.Add(-20 * time.Minute)
		seedGenericDMItem(t, base, "example:chat:rollback-1", "chat:rollback-1", "Store down during sweep", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": record.HandlingLooking, "machine_id": "server", "session_id": "twin-rollback-1"}
			row["agent"] = map[string]any{"state": record.AgentRunning, "machine_id": "server", "session_id": "twin-rollback-1", "of": "m1", "processing_turn": "turn-rb", "started_at": started}
		})
		hub := newTimeoutCleanupHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{Enabled: true, TimeoutMinutes: 15},
		})
		hub.setSession("server", proto.Session{SessionID: "twin-rollback-1", MachineID: "server", Assistant: true, Status: proto.StatusBlocked, PendingInteractions: 1, UpdatedAt: started})
		s := newTimeoutTestService(t, failStore, hub)

		failStore.failPut.Store(true)
		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		select {
		case sid := <-hub.interruptDone:
			t.Fatalf("rolled-back timeout must not interrupt session %q", sid)
		case <-time.After(150 * time.Millisecond):
		}
		h, _ := getItemState(t, s, "example:chat:rollback-1")["handling"].(map[string]any)
		if h == nil || h["state"] != record.HandlingLooking {
			t.Fatalf("rolled-back item should remain HandlingLooking, got %+v", h)
		}
	})

	t.Run("never interrupts protected Main or BackgroundSupervisor session", func(t *testing.T) {
		st := newAutoAgentMemStore()
		if err := st.PutSetting(context.Background(), "assistant", map[string]any{
			"main":                  "conv-main",
			"background_supervisor": "conv-bg",
			"machine_id":            "server",
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		started := now.Add(-20 * time.Minute)
		seedGenericDMItem(t, st, "example:chat:protected-1", "chat:protected-1", "Protected session test", now, func(row map[string]any) {
			row["handling"] = map[string]any{"owner": "assistant", "state": record.HandlingLooking, "machine_id": "server", "session_id": "conv-main"}
			row["agent"] = map[string]any{"state": record.AgentRunning, "machine_id": "server", "session_id": "conv-main", "of": "m1", "processing_turn": "turn-prot", "started_at": started}
		})
		hub := newTimeoutCleanupHub(assistantwire.InboxConfig{
			Agent: assistantwire.InboxAgentConfig{Enabled: true, TimeoutMinutes: 15},
		})
		hub.setSession("server", proto.Session{SessionID: "conv-main", MachineID: "server", Assistant: true, Status: proto.StatusBlocked, PendingInteractions: 1, UpdatedAt: started})
		s := newTimeoutTestService(t, st, hub)

		if err := s.InboxCollected(t.Context(), assistantwire.InboxRound{}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "protected item marked HandlingFailed", func() bool {
			h, _ := getItemState(t, s, "example:chat:protected-1")["handling"].(map[string]any)
			return h != nil && h["state"] == record.HandlingFailed
		})
		select {
		case sid := <-hub.interruptDone:
			t.Fatalf("protected supervisor session %q must never be interrupted", sid)
		case <-time.After(150 * time.Millisecond):
		}
	})
}
