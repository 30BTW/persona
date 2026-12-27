package agytranscripttest_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyDirectReadReconcilesBackgroundAndCancelledInPlaceUpdates(t *testing.T) {
	at := time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }

	t.Run("cold reconnect after restart reconciles earlier-turn background completion", func(t *testing.T) {
		const (
			parentID = "44444444-5555-4666-8777-888888888851"
			subID    = "eeeeeeee-5555-4666-8777-888888888851"
		)
		turn1And2 := []string{
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Start build."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(time.Second) + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"make build"}}]}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + ts(2*time.Second) + `","content":"Tool is running as a background task with task id: ` + subID + `/task-1"}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(3*time.Second) + `","content":"Build running in background."}`,
			`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(4*time.Second) + `","content":"Check docs."}`,
			`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(5*time.Second) + `","content":"Docs look good."}`,
		}
		f1 := newDirectAgyFixture(t, parentID)
		subSID, _ := f1.attachSubagent(subID, turn1And2...)
		var before struct {
			History string       `json:"history"`
			ToSeq   int          `json:"to_seq"`
			Items   []proto.Item `json:"items"`
		}
		if err := f1.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &before); err != nil {
			t.Fatalf("session.items before restart: %v", err)
		}

		// Simulate a cold restart where the earlier-turn background step finished while
		// offline and the new node has no in-memory StepHashes baseline.
		bgDone := `{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + ts(2*time.Second) + `","content":"Build succeeded"}`
		f2 := newDirectAgyFixture(t, parentID)
		subSID2, _ := f2.attachSubagent(subID, append(append([]string(nil), turn1And2...), bgDone)...)
		var watchRes struct{}
		if err := f2.call("session.watch", map[string]any{
			"session_id": subSID2,
			"since_seq":  before.ToSeq,
			"history":    before.History,
		}, &watchRes); err != nil {
			t.Fatalf("session.watch after restart: %v", err)
		}
		t.Cleanup(func() {
			var out struct{}
			_ = f2.call("session.unwatch", map[string]any{"session_id": subSID2}, &out)
		})

		deadline := time.After(3 * time.Second)
		var resetHistory string
		for resetHistory == "" {
			select {
			case ev := <-f2.events:
				if ev.method != "session.items" {
					continue
				}
				var push struct {
					SessionID string `json:"session_id"`
					History   string `json:"history"`
				}
				if json.Unmarshal(ev.params, &push) == nil && push.SessionID == subSID2 && push.History != "" && push.History != before.History {
					resetHistory = push.History
				}
			case <-deadline:
				t.Fatalf("cold reconnect watch did not reset history after earlier-turn background completion (before=%q)", before.History)
			}
		}

		var after struct {
			History string       `json:"history"`
			Items   []proto.Item `json:"items"`
		}
		if err := f2.call("session.items", map[string]any{"session_id": subSID2, "limit": 50}, &after); err != nil {
			t.Fatalf("session.items after restart: %v", err)
		}
		if after.History != resetHistory {
			t.Fatalf("reloaded history = %q, want %q", after.History, resetHistory)
		}
		if itemIndex(after.Items, func(it proto.Item) bool {
			return it.Kind == proto.KindToolResult && strings.Contains(it.Text, "Build succeeded")
		}) < 0 {
			t.Fatalf("reloaded items missing completed background output: %+v", after.Items)
		}
	})

	t.Run("cancelled earlier RUNNING planner response resets watcher to drop stale text", func(t *testing.T) {
		const (
			parentID = "44444444-5555-4666-8777-888888888852"
			subID    = "eeeeeeee-5555-4666-8777-888888888852"
		)
		initial := []string{
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check build."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"` + ts(time.Second) + `","content":"Working on it..."}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"` + ts(2*time.Second) + `","content":"running"}`,
		}
		f := newDirectAgyFixture(t, parentID)
		subSID, writeSub := f.attachSubagent(subID, initial...)
		var before struct {
			History string       `json:"history"`
			ToSeq   int          `json:"to_seq"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &before); err != nil {
			t.Fatalf("session.items before: %v", err)
		}
		if itemIndex(before.Items, func(it proto.Item) bool { return it.Role == "assistant" && it.Text == "Working on it..." }) < 0 {
			t.Fatalf("expected visible running planner text before cancellation: %+v", before.Items)
		}

		var watchRes struct{}
		if err := f.call("session.watch", map[string]any{
			"session_id": subSID,
			"since_seq":  before.ToSeq,
			"history":    before.History,
		}, &watchRes); err != nil {
			t.Fatalf("session.watch: %v", err)
		}
		t.Cleanup(func() {
			var out struct{}
			_ = f.call("session.unwatch", map[string]any{"session_id": subSID}, &out)
		})

		cancelled := `{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"` + ts(time.Second) + `","content":""}`
		writeSub(append(append([]string(nil), initial...), cancelled)...)

		deadline := time.After(3 * time.Second)
		var resetHistory string
		for resetHistory == "" {
			select {
			case ev := <-f.events:
				if ev.method != "session.items" {
					continue
				}
				var push struct {
					SessionID string `json:"session_id"`
					History   string `json:"history"`
				}
				if json.Unmarshal(ev.params, &push) == nil && push.SessionID == subSID && push.History != "" && push.History != before.History {
					resetHistory = push.History
				}
			case <-deadline:
				t.Fatalf("watcher did not reset history when earlier RUNNING planner cancelled empty (before=%q)", before.History)
			}
		}

		var after struct {
			History string       `json:"history"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &after); err != nil {
			t.Fatalf("session.items after: %v", err)
		}
		if after.History != resetHistory {
			t.Fatalf("reloaded history = %q, want %q", after.History, resetHistory)
		}
		if itemIndex(after.Items, func(it proto.Item) bool { return it.Role == "assistant" && it.Text == "Working on it..." }) >= 0 {
			t.Fatalf("stale cancelled planner text survived reset: %+v", after.Items)
		}
	})

	t.Run("errored earlier RUNNING planner response resets watcher to replace #text with API Error", func(t *testing.T) {
		const (
			parentID = "44444444-5555-4666-8777-888888888853"
			subID    = "eeeeeeee-5555-4666-8777-888888888853"
		)
		initial := []string{
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check build."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"` + ts(time.Second) + `","content":"Draft reply"}`,
			`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"` + ts(2*time.Second) + `","content":"running"}`,
		}
		f := newDirectAgyFixture(t, parentID)
		subSID, writeSub := f.attachSubagent(subID, initial...)
		var before struct {
			History string       `json:"history"`
			ToSeq   int          `json:"to_seq"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &before); err != nil {
			t.Fatalf("session.items before: %v", err)
		}
		if itemIndex(before.Items, func(it proto.Item) bool { return it.Role == "assistant" && it.Text == "Draft reply" }) < 0 {
			t.Fatalf("expected visible running planner text before error: %+v", before.Items)
		}

		var watchRes struct{}
		if err := f.call("session.watch", map[string]any{
			"session_id": subSID,
			"since_seq":  before.ToSeq,
			"history":    before.History,
		}, &watchRes); err != nil {
			t.Fatalf("session.watch: %v", err)
		}
		t.Cleanup(func() {
			var out struct{}
			_ = f.call("session.unwatch", map[string]any{"session_id": subSID}, &out)
		})

		errored := `{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"CORTEX_STEP_STATUS_ERROR","created_at":"` + ts(time.Second) + `","content":"Upstream error"}`
		writeSub(append(append([]string(nil), initial...), errored)...)

		deadline := time.After(3 * time.Second)
		var resetHistory string
		for resetHistory == "" {
			select {
			case ev := <-f.events:
				if ev.method != "session.items" {
					continue
				}
				var push struct {
					SessionID string `json:"session_id"`
					History   string `json:"history"`
				}
				if json.Unmarshal(ev.params, &push) == nil && push.SessionID == subSID && push.History != "" && push.History != before.History {
					resetHistory = push.History
				}
			case <-deadline:
				t.Fatalf("watcher did not reset history when earlier RUNNING planner failed with ERROR (before=%q)", before.History)
			}
		}

		var after struct {
			History string       `json:"history"`
			Items   []proto.Item `json:"items"`
		}
		if err := f.call("session.items", map[string]any{"session_id": subSID, "limit": 50}, &after); err != nil {
			t.Fatalf("session.items after: %v", err)
		}
		if after.History != resetHistory {
			t.Fatalf("reloaded history = %q, want %q", after.History, resetHistory)
		}
		if itemIndex(after.Items, func(it proto.Item) bool { return it.Role == "assistant" && it.Text == "Draft reply" }) >= 0 {
			t.Fatalf("stale assistant draft text survived error reset: %+v", after.Items)
		}
		if itemIndex(after.Items, func(it proto.Item) bool { return it.Role == "assistant" && it.Text == "API Error: Upstream error" }) < 0 {
			t.Fatalf("expected API Error item after error reset: %+v", after.Items)
		}
	})
}
