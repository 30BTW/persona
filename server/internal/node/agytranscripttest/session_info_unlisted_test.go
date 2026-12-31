//go:build unix

package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func writeHistoricalAgyTranscript(t *testing.T, agyDir, conv, body string) string {
	t.Helper()
	path := filepath.Join(agyDir, "brain", conv, filepath.FromSlash(panebind.TranscriptPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes transcript: %v", err)
	}
	return path
}

func dialAgedOutAgyCompanion(t *testing.T, rtSock, peerName, agedOutID string, sessions []any) *fakeRuntimeConn {
	t.Helper()
	hello := map[string]any{
		"runtime": "agy",
		"agent":   "agy",
		"name":    "Antigravity",
		"version": "test",
		"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
	}
	return dialFakeRuntime(t, rtSock, peerName, hello, sessions, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.items" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.SessionID == agedOutID {
				return map[string]any{"items": []any{}, "to_seq": 1}, nil
			}
			return nil, &rpc.Error{Code: "not_found", Message: "Antigravity session not found"}
		}
		return map[string]any{"ok": true}, nil
	})
}

func callSessionInfo(t *testing.T, call func(ctx context.Context, method string, params, out any) error, sid string) map[string]any {
	t.Helper()
	var got map[string]any
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := call(ctx, "session.info", map[string]any{"session_id": sid}, &got); err != nil {
		t.Fatalf("session.info(%s) failed: %v", sid, err)
	}
	return got
}

func TestUnlistedAgySessionInfoEndToEnd(t *testing.T) {
	const (
		conv       = "11111111-2222-4333-8444-555555555555"
		sid        = "agy-" + conv
		heldConv   = "22222222-3333-4444-8555-666666666666"
		heldSID    = "agy-" + heldConv
		linkConv   = "33333333-4444-4555-8666-777777777777"
		linkSID    = "agy-" + linkConv
		sampleBody = `{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-10T09:00:00Z","content":"Investigate historical sync"}` + "\n" +
			`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-10T09:00:05Z","model":"gemini-3-pro","input_tokens":1200,"output_tokens":340,"content":"Done."}` + "\n"
	)

	t.Run("enriches verified aged-out offline history", func(t *testing.T) {
		dir, agyDir, call := newDesktopParityNode(t, &herdrMock{}, true)
		wantPath := writeHistoricalAgyTranscript(t, agyDir, conv, sampleBody)
		dialAgedOutAgyCompanion(t, filepath.Join(dir, "runtime.sock"), "fake-agy-unlisted", sid, []any{})

		got := callSessionInfo(t, call, sid)
		if got["session_id"] != sid || got["agent"] != "agy" {
			t.Fatalf("unexpected identity: %v", got)
		}
		if got["transcript_path"] != wantPath {
			t.Fatalf("transcript_path = %v, want %q", got["transcript_path"], wantPath)
		}
		if got["history_unavailable"] != false {
			t.Fatalf("history_unavailable = %v, want false", got["history_unavailable"])
		}
		if last, _ := got["last_activity"].(string); last == "" {
			t.Fatalf("expected non-empty last_activity, got %v", got)
		}
		if got["title"] != "Investigate historical sync" {
			t.Fatalf("title = %v, want first prompt title", got["title"])
		}
		if got["model"] != "gemini-3-pro" || got["turns"] != float64(1) || got["context_tokens"] != float64(1200) || got["output_tokens"] != float64(340) {
			t.Fatalf("unexpected usage fields: %v", got)
		}
		if _, hasUnknown := got["usage_unknown"]; hasUnknown {
			t.Fatalf("expected usage_unknown cleared: %v", got)
		}
		if _, hasStatus := got["status"]; hasStatus {
			t.Fatalf("node unlisted info must not set status: %v", got)
		}
		if _, hasCaps := got["capabilities"]; hasCaps {
			t.Fatalf("node unlisted info must not set capabilities: %v", got)
		}
	})

	t.Run("vetoes held presence lock and symlink transcript and preserves live listed row", func(t *testing.T) {
		dir, agyDir, call := newDesktopParityNode(t, &herdrMock{}, true)
		writeHistoricalAgyTranscript(t, agyDir, heldConv, sampleBody)
		holdAgyPresenceLock(t, agyDir, heldConv)
		fc := dialAgedOutAgyCompanion(t, filepath.Join(dir, "runtime.sock"), "fake-agy-held", heldSID, []any{})

		gotHeld := callSessionInfo(t, call, heldSID)
		if _, hasPath := gotHeld["transcript_path"]; hasPath {
			t.Fatalf("held lock session must not emit transcript_path: %v", gotHeld)
		}
		if _, hasFlag := gotHeld["history_unavailable"]; hasFlag {
			t.Fatalf("held lock session must not emit history_unavailable: %v", gotHeld)
		}

		// Once listed live on the companion, session.info returns live row status without offline markers.
		if err := fc.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{"session_id": heldSID, "agent": "agy", "status": "working", "state": "working", "title": "Active run"}},
		}); err != nil {
			t.Fatalf("notify listed runtime.sessions: %v", err)
		}
		var gotLive map[string]any
		pollUntil(t, 5*time.Second, "listed runtime row status=working", func() bool {
			gotLive = callSessionInfo(t, call, heldSID)
			return gotLive["status"] == proto.StatusWorking
		})
		if _, hasPath := gotLive["transcript_path"]; hasPath {
			t.Fatalf("listed live session must not emit transcript_path: %v", gotLive)
		}
	})

	t.Run("rejects symlink transcript", func(t *testing.T) {
		dir, agyDir, call := newDesktopParityNode(t, &herdrMock{}, true)
		outside := filepath.Join(dir, "outside.jsonl")
		if err := os.WriteFile(outside, []byte(sampleBody), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		linkPath := filepath.Join(agyDir, "brain", linkConv, filepath.FromSlash(panebind.TranscriptPath))
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
			t.Fatalf("mkdir symlink dir: %v", err)
		}
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		dialAgedOutAgyCompanion(t, filepath.Join(dir, "runtime.sock"), "fake-agy-symlink", linkSID, []any{})

		got := callSessionInfo(t, call, linkSID)
		if _, hasPath := got["transcript_path"]; hasPath {
			t.Fatalf("symlink session must not emit transcript_path: %v", got)
		}
		if _, hasFlag := got["history_unavailable"]; hasFlag {
			t.Fatalf("symlink session must not emit history_unavailable: %v", got)
		}
	})

	t.Run("enriches offline subagent and vetoes when parent is listed live", func(t *testing.T) {
		const (
			parentConv = "44444444-5555-4666-8777-888888888888"
			subConv    = "55555555-6666-4777-8888-999999999999"
			parentSID  = "agy-" + parentConv
			subSID     = parentSID + "@" + subConv
		)
		dir, agyDir, call := newDesktopParityNode(t, &herdrMock{}, true)
		writeHistoricalAgyTranscript(t, agyDir, parentConv,
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-10T09:00:00Z","content":"Run worker"}`+"\n"+
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T09:00:01Z","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Helper"}}],"content":"Delegating"}`+"\n"+
				`{"step_index":2,"type":"GENERIC","created_at":"2026-12-10T09:00:02Z","content":"Subagent started: conversationId=`+subConv+`"}`+"\n")
		wantSubPath := writeHistoricalAgyTranscript(t, agyDir, subConv,
			`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-10T09:00:02Z","content":"Check logs"}`+"\n"+
				`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-10T09:00:05Z","model":"gemini-3-flash","input_tokens":400,"output_tokens":120,"content":"Checked."}`+"\n")

		got := callSessionInfo(t, call, subSID)
		if got["session_id"] != subSID || got["is_subagent"] != true || got["parent_session_id"] != parentSID {
			t.Fatalf("unexpected subagent identity: %v", got)
		}
		if got["transcript_path"] != wantSubPath || got["history_unavailable"] != false {
			t.Fatalf("expected verified offline subagent metadata, got %v", got)
		}
		if last, _ := got["last_activity"].(string); last == "" {
			t.Fatalf("expected last_activity on offline subagent, got %v", got)
		}
		if got["title"] != "Check logs" {
			t.Fatalf("subagent title = %v, want Check logs", got["title"])
		}

		dialAgedOutAgyCompanion(t, filepath.Join(dir, "runtime.sock"), "fake-agy-sub-parent", parentSID, []any{
			map[string]any{"session_id": parentSID, "agent": "agy", "status": "working"},
		})
		var gotLive map[string]any
		pollUntil(t, 5*time.Second, "subagent vetoes offline history while parent listed", func() bool {
			gotLive = callSessionInfo(t, call, subSID)
			_, hasPath := gotLive["transcript_path"]
			return !hasPath
		})
		if _, hasFlag := gotLive["history_unavailable"]; hasFlag {
			t.Fatalf("subagent with live parent must not emit history_unavailable: %v", gotLive)
		}
	})
}
