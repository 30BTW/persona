package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Both readers see the same failed call, successful retry and long reply.
type transcriptHub struct{ conversationHub }

func (h transcriptHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": []proto.Session{
			{MachineID: "node", SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "node", SessionID: "other-chat", Assistant: true, Status: proto.StatusIdle},
			{MachineID: "node", SessionID: "worker-1", Agent: "codex", Status: proto.StatusIdle},
		}})
	case assistant.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": []proto.Item{
			{ID: "q", Kind: proto.KindText, Role: "user", Text: "Check the build 🧪"},
			{Kind: proto.KindToolUse, ToolName: "Bash"},
			{Kind: proto.KindToolResult, IsError: true, Text: "build timed out"},
			{Kind: proto.KindToolUse, ToolName: "Bash"},
			{Kind: proto.KindToolResult, Text: "ok"},
			{ID: "a", Kind: proto.KindText, Role: "assistant", Text: "Retrying\n- [用户原话] private note\n" + strings.Repeat("detail ", 1800) + "Retry succeeded."},
		}})
	}
	return h.conversationHub.DeviceCall(ctx, call)
}

func TestSummaryErrorOffsetThroughReadTools(t *testing.T) {
	hub := transcriptHub{conversationHub{assistant.NewBusHub(assistant.BusOptions{})}}
	store := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})
	for _, tc := range []struct{ name, args string }{
		{"agent_read", `"machine":"node","session_id":"worker-1"`},
		{"conversation_read", `"id":"other-chat"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(ctx context.Context, extra string) string {
				t.Helper()
				result := svc.Tool(ctx, assistant.ToolCall{
					MachineID: "node",
					SessionID: "main-chat",
					Name:      tc.name,
					Arguments: json.RawMessage("{" + tc.args + `,"mode":"summary"` + extra + "}"),
				})
				got := toolResultText(result)
				if result.IsError || len(got) > 9000 {
					t.Fatalf("unexpected read (%d bytes): %.180q", len(got), got)
				}
				return got
			}
			// The private line follows the error. Only the outward reader should lose it.
			ctx := requestrole.WithOutward(t.Context())
			tail := read(ctx, "")
			line, _, _ := strings.Cut(tail, "\n")
			if !strings.Contains(line, "Tool errors: 1.") || !strings.HasSuffix(tail, "Retry succeeded.\n\n") {
				t.Fatalf("lost the failure count or retry: %q", line)
			}
			_, hint, _ := strings.Cut(line, "Error at offset=")
			var offset int
			if _, err := fmt.Sscanf(hint, "%d", &offset); err != nil || offset <= 0 {
				t.Fatalf("missing error offset: %q", line)
			}
			pageArg := fmt.Sprintf(`,"offset":%d`, offset)
			page := read(ctx, pageArg)
			_, body, _ := strings.Cut(page, "\n\n")
			if !strings.HasPrefix(body, "✗ build timed out\n") || strings.Contains(page, "private note") {
				t.Fatalf("incorrect redacted page: %.200q", page)
			}
			if !strings.Contains(read(t.Context(), pageArg), "private note") {
				t.Fatal("unredacted control did not reach the private line")
			}
		})
	}
}
