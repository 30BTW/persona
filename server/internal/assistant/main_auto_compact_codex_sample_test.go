//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestMainAutoCompactCodexNativeRequestEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		firstTotal, nextTotal int
		want                  int32
	}{
		{"quota_replay_stays_stale", 100000, 100000, 1},
		{"equal_context_new_request_is_fresh", 100000, 200000, 0},
		{"older_peer_without_request_identity", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			id := "codex-native-sample"
			s, f, now, advance := newMainAutoCompactTestFixture(t, id)
			var compacts atomic.Int32
			f.answerNode(DeviceAssistantCompact, func(string, json.RawMessage) (any, error) { compacts.Add(1); return map[string]any{"ok": true}, nil })
			var meta transcript.Meta
			sample := func(total int, at time.Time) {
				transcript.ParseLine(1, []byte(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},"last_token_usage":{"input_tokens":90000},"model_context_window":1000000}}}`, at.Format(time.RFC3339), total)), &meta)
			}
			sample(tc.firstTotal, now.Add(-time.Minute))
			row := proto.Session{SessionID: id, Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusDone, Rev: 10, ContextTokens: int32(meta.ContextTokens), ContextWindow: 1000000}
			row.SetContextSampleTime(meta.ContextAt)
			row.SetOutputTokens(1000)
			s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{row}})
			s.noteMainAutoCompactInput("server", id)
			sample(tc.nextTotal, now.Add(time.Second))
			advance(6 * time.Second)
			row.SetContextSampleTime(meta.ContextAt)
			row.Rev = 9000000
			row.SetOutputTokens(200000)
			f.setSessions("server", row)
			s.noteMainAutoCompactTurnEnded(ctx, "server", id)
			s.mainAutoCompactTurnSettled(ctx, "server", id)
			if compacts.Load() != tc.want {
				t.Fatalf("compacts=%d want=%d; native sample=%v", compacts.Load(), tc.want, meta.ContextAt)
			}
		})
	}
}
