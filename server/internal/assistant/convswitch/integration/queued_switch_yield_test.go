package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func startServiceLoops(t *testing.T, r *relayRig) func() {
	t.Helper()
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(runCtx)
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func submitSwitchBatch(t *testing.T, r *relayRig, targetLauncher string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"conversation_ids": []string{"chat"},
		"machine_id":       "server",
		"launcher":         targetLauncher,
	})
	code, resp := r.call(t, http.MethodPost, "assistant/conversation-switches", string(body))
	if code != http.StatusOK {
		t.Fatalf("POST conversation-switches = %d %s", code, resp)
	}
	var report struct {
		BatchID string `json:"batch_id"`
	}
	if err := json.Unmarshal([]byte(resp), &report); err != nil || report.BatchID == "" {
		t.Fatalf("decode switch report: %s (%v)", resp, err)
	}
	return report.BatchID
}

func pollSwitchSettled(t *testing.T, r *relayRig, batchID string) string {
	t.Helper()
	code, resp := r.call(t, http.MethodGet, "assistant/conversation-switches/"+batchID, "")
	if code != http.StatusOK {
		t.Fatalf("GET conversation-switches/%s = %d %s", batchID, code, resp)
	}
	var report struct {
		Settled bool `json:"settled"`
		Items   []struct {
			Outcome string `json:"outcome"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(resp), &report); err != nil {
		t.Fatalf("decode switch status: %s (%v)", resp, err)
	}
	if report.Settled && len(report.Items) == 1 {
		return report.Items[0].Outcome
	}
	return ""
}

// End-to-end regression for #48812: when a busy conversation has both an untried queued relay and
// a queued explicit conversations_switch batch, going idle must let the switch win first (zero
// sends to the old segment) and immediately drain the yielded relay onto the new segment once the
// switch settles.
func TestQueuedSwitchBeatsUntriedRelayAndDrainsOntoNewSegment(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	r.hub.engines["codex"] = "codex"
	r.status(proto.StatusWorking)
	startServiceLoops(t, r)

	// 1. Queue an untried relay while chat is working.
	if res := r.relay(t, "queued while working"); res.IsError {
		t.Fatalf("conversation_send: %+v", res)
	}

	// 2. Submit an explicit switch batch (claude -> codex); while working, it queues.
	batchID := submitSwitchBatch(t, r, "codex")

	// 3. Turn ends: SessionsChanged runs drainRelays BEFORE convswitch.Wake().
	// The untried relay must yield to the queued switch, never launching a turn on old "active".
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusIdle)})

	// 4. Switch prepares, activates, and settles onto new "fresh" segment.
	r.settle(t, "queued switch settles without old-segment starvation", func() bool {
		return pollSwitchSettled(t, r, batchID) == "switched"
	})

	// Zero messages may have been delivered to the old "active" segment.
	if oldSent, _ := r.hub.sentTo("active"); len(oldSent) != 0 {
		t.Fatalf("untried relay starved queued switch by delivering to old segment: %+v", oldSent)
	}

	// 5. PendingBatchCleared wakes drain immediately after settlement (no 30s clock advance)
	// and delivers the yielded relay onto the new "fresh" segment.
	r.settle(t, "yielded relay drains onto new segment immediately after switch settles", func() bool {
		sent, _ := r.hub.sentTo("fresh")
		return len(sent) == 1 && strings.Contains(sent[0].Text, "queued while working")
	})
}

// Non-queue blocker (StatusBlocked) prevents a switch from starting; relayRow.Open must NOT yield
// while SwitchBlocked is true, avoiding mutual deadlock between the blocked switch and an
// unblocking relay message.
func TestNonQueueBlockerDoesNotDeadlockRelayWithQueuedSwitch(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	r.hub.engines["codex"] = "codex"
	r.status(proto.StatusWorking)

	if res := r.relay(t, "unblock message"); res.IsError {
		t.Fatalf("conversation_send: %+v", res)
	}
	batchID := submitSwitchBatch(t, r, "codex")

	// Transition to StatusBlocked (non-queue switch blocker where SuppressDirectSend is false).
	rows := r.status(proto.StatusBlocked)
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})

	// Relay must deliver to "active" instead of waiting forever behind the blocked switch.
	r.settle(t, "relay delivers despite pending switch when SwitchBlocked is true", func() bool {
		sent, _ := r.hub.sentTo("active")
		return len(sent) == 1 && strings.Contains(sent[0].Text, "unblock message")
	})
	if outcome := pollSwitchSettled(t, r, batchID); outcome != "" {
		t.Fatalf("switch unexpectedly settled while StatusBlocked: %q", outcome)
	}
}

// Cold-start restart with a pre-existing queued explicit switch and untried relay:
// Run warms durable pending state before background loops drain relays, so the switch still wins
// over the untried relay on the very first idle edge after restart.
func TestColdStartWarmPreventsRelayFromStarvingQueuedSwitchAfterRestart(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	r.hub.engines["codex"] = "codex"
	r.status(proto.StatusWorking)

	if res := r.relay(t, "survives restart"); res.IsError {
		t.Fatalf("conversation_send: %+v", res)
	}
	batchID := submitSwitchBatch(t, r, "codex")

	// Simulate manager restart: fresh Service with empty in-memory convswitchBook.
	r.start()
	startServiceLoops(t, r)
	// Wait for Run's startup Warm (or initial history loop Refresh) to observe the durable batch,
	// without any fixed sleep, then send the idle edge.
	r.settle(t, "cold-start Refresh/Warm observes durable queued batch", func() bool {
		return pollSwitchSettled(t, r, batchID) == ""
	})
	r.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusIdle)})

	r.settle(t, "queued switch settles after cold-start restart", func() bool {
		return pollSwitchSettled(t, r, batchID) == "switched"
	})
	if oldSent, _ := r.hub.sentTo("active"); len(oldSent) != 0 {
		t.Fatalf("cold-start relay starved switch on old segment: %+v", oldSent)
	}
	r.settle(t, "relay drains onto new segment after restart switch", func() bool {
		sent, _ := r.hub.sentTo("fresh")
		return len(sent) == 1 && strings.Contains(sent[0].Text, "survives restart")
	})
}
