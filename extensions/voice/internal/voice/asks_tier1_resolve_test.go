package voice

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

func TestTier1AutoResolveFailureReleasesCurAndAdvancesQueue(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "hub 503",
			status: http.StatusServiceUnavailable,
			body:   `{"error":"assistant offline","code":"assistant_offline"}`,
		},
		{
			name:   "node 409 input_draft",
			status: http.StatusConflict,
			body:   `{"error":"unsent draft in box","code":"input_draft"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := agentHub(t)
			hub.sessions["a1"].status = "working"
			hub.calls = map[string]map[string]any{
				"call_t1_fail": {
					"id":              "call_t1_fail",
					"state":           "answered",
					"conversation_id": "a1",
					"title":           "Oncall investigation",
					"happening":       "Checking service logs",
					"context_packet": map[string]any{
						"call_id":           "call_t1_fail",
						"purpose":           "oncall",
						"title":             "Oncall investigation",
						"opening_line":      "Calling about service logs.",
						"reason":            "Error spike",
						"severity":          "P1",
						"fallback_after_ms": 2000,
					},
				},
			}
			var tier1Attempts atomic.Int32
			hub.onResolve = func(id string) (int, string) {
				if id == "perm_low_fail" {
					tier1Attempts.Add(1)
					return tc.status, tc.body
				}
				return 0, ""
			}

			up := callReplyUpstream(t)
			pl := testPlugin(t, liveProvider(up), hub.server(t))
			a := dialApp(t, pl, map[string]any{
				"type":     "start",
				"protocol": 2,
				"mode":     "call",
				"call_id":  "call_t1_fail",
				"target":   map[string]any{"machine_id": "m", "session_id": "a1"},
			})
			a.until(ofType("ready"))
			up.nextMatch(saying("service logs"))
			hub.subscribed("a1")

			// Owner speaks so Tier-1 read-only permissions auto-resolve directly.
			a.send(map[string]any{"type": "text", "text": "check the server file"})
			up.nextMatch(on("dlg1"))

			// Queue a Tier-1 permission that fails resolve, followed immediately by a normal question card.
			now := time.Now()
			tier1 := proto.Interaction{
				ID:        "perm_low_fail",
				MachineID: "m",
				SessionID: "a1",
				Kind:      proto.IxPermission,
				ToolName:  "Read",
				ToolInput: json.RawMessage(`{"file_path":"server/main.go"}`),
				CreatedAt: now,
			}
			qNext := dbQuestion("q_next", "a1")
			qNext.CreatedAt = now.Add(time.Second)
			hub.mu.Lock()
			hub.cards = append(hub.cards, tier1)
			hub.mu.Unlock()
			hub.raise(qNext)

			// After the failed Tier-1 auto-resolve releases k.cur, q_next must advance and be asked.
			up.nextMatch(saying("数据库用哪个"))
			a.until(askFrom("q_next", askAsking, ""))

			// User answers q_next and it resolves cleanly.
			a.send(map[string]any{"type": "text", "text": "Postgres"})
			a.until(askFrom("q_next", askAnswered, byVoice))

			// Trigger another interaction poll while perm_low_fail is still pending: seen[id] must prevent retries.
			qAfter := dbQuestion("q_after", "a1")
			qAfter.CreatedAt = now.Add(2 * time.Second)
			hub.raise(qAfter)
			a.until(askFrom("q_after", askAsking, ""))

			if got := tier1Attempts.Load(); got != 1 {
				t.Fatalf("failed Tier-1 card resolve attempts = %d, want 1 (must not retry loop)", got)
			}
			res := hub.resolutions()
			if len(res) != 1 || res[0].ID != "q_next" || res[0].Res.Answers["数据库用哪个？"] != "Postgres" {
				t.Fatalf("unexpected resolutions: %+v", res)
			}
		})
	}
}

func TestTier1AutoResolveFailureDoesNotAffectNormalQuestionRetry(t *testing.T) {
	hub := agentHub(t)
	hub.cards = []proto.Interaction{dbQuestion("q_retry", "a1")}
	var fail atomic.Bool
	fail.Store(true)
	hub.onResolve = func(string) (int, string) {
		if fail.Load() {
			return http.StatusServiceUnavailable, `{"error":"assistant offline","code":"assistant_offline"}`
		}
		return 0, ""
	}
	up := boundUpstream(t, false)
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	a := dialApp(t, pl, boundStart("a1", nil))
	a.until(ofType("ready"))
	up.nextMatch(saying("数据库用哪个"))
	a.until(askFrom("q_retry", askAsking, ""))

	a.send(map[string]any{"type": "text", "text": "Postgres"})
	if got := content(up.nextMatch(on("dlg1"))); !strings.Contains(got, "没能交给") {
		t.Fatalf("expected failure notice, got %q", got)
	}

	// Normal asked question remains active so the user can retry once the hub recovers.
	fail.Store(false)
	a.send(map[string]any{"type": "text", "text": "SQLite"})
	a.until(askFrom("q_retry", askAnswered, byVoice))
	res := hub.resolutions()
	if len(res) != 1 || res[0].ID != "q_retry" || res[0].Res.Answers["数据库用哪个？"] != "SQLite" {
		t.Fatalf("unexpected resolutions after retry: %+v", res)
	}
}
