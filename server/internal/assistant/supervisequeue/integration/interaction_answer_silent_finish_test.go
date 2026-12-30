package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/proto"
)

func atomicToolResultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

func TestInteractionAnswerAtomicSilentFinishIntegration(t *testing.T) {
	defer assistant.SetSuperviseTimings(20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond)()

	t.Run("active routed-card supervision hold settles silently in one call", func(t *testing.T) {
		svc, _, hub := newOffCardsEnv(t, "all", cardpolicy.SupervisionAll)
		now := time.Now().UTC()
		perm := proto.Interaction{
			ID: "ix_atomic_ok", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
			ToolName: "Read", Summary: "read README.md", ToolInput: json.RawMessage(`{"file_path":"README.md"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := raiseCardAsync(t, t.Context(), svc, perm)
		waitUntil(t, "routed card delivered to main-conv", func() bool {
			return hub.hasSend("main-conv", "interaction_id="+perm.ID)
		})

		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"` + perm.ID + `","allow":true,"reason":"Routine read.","finish_silent":true,"finish_summary":"Approved routine README read."}`),
		})
		if res.IsError {
			t.Fatalf("atomic interaction_answer failed: %+v", res)
		}
		out := atomicToolResultText(res)
		var receipt map[string]string
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatalf("expected string-valued silent JSON receipt: %v (%q)", err, out)
		}
		if receipt["visibility"] != "silent" || receipt["level"] != "triage" || receipt["summary"] != "Approved routine README read." {
			t.Fatalf("unexpected silent receipt: %+v", receipt)
		}
		if receipt["hint"] != supervisepure.SilentFinishClosingHint {
			t.Fatalf("missing closing hint: %+v", receipt)
		}
		if strings.TrimSpace(receipt["result"]) == "" {
			t.Fatalf("missing primary interaction_answer result: %+v", receipt)
		}
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("routed card did not resolve")
		}
	})

	t.Run("finish_summary defaults to reason and oversized summary fails before answering", func(t *testing.T) {
		svc, _, hub := newOffCardsEnv(t, "all", cardpolicy.SupervisionAll)
		now := time.Now().UTC()
		perm := proto.Interaction{
			ID: "ix_atomic_reason", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
			ToolName: "Read", Summary: "read go.mod", ToolInput: json.RawMessage(`{"file_path":"go.mod"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := raiseCardAsync(t, t.Context(), svc, perm)
		waitUntil(t, "routed card delivered to main-conv", func() bool {
			return hub.hasSend("main-conv", "interaction_id="+perm.ID)
		})

		badArgs, _ := json.Marshal(map[string]any{
			"machine": "server", "session_id": "lead1", "interaction_id": perm.ID,
			"allow": true, "reason": "Safe read.", "finish_silent": true,
			"finish_summary": strings.Repeat("a", 1001),
		})
		bad := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv", Arguments: badArgs,
		})
		if !bad.IsError {
			t.Fatalf("oversized finish_summary must fail before answering: %+v", bad)
		}
		select {
		case <-done:
			t.Fatal("card must not resolve when finish_summary is invalid")
		default:
		}

		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"` + perm.ID + `","allow":true,"reason":"Safe read fallback.","finish_silent":true}`),
		})
		if res.IsError {
			t.Fatalf("atomic interaction_answer failed: %+v", res)
		}
		var receipt map[string]string
		if err := json.Unmarshal([]byte(atomicToolResultText(res)), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt["visibility"] != "silent" || receipt["summary"] != "Safe read fallback." {
			t.Fatalf("expected reason fallback summary, got %+v", receipt)
		}
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("routed card did not resolve")
		}
	})

	t.Run("already-promoted supervision turn downgrades to visibility=user", func(t *testing.T) {
		svc, _, hub := newOffCardsEnv(t, "all", cardpolicy.SupervisionAll)
		now := time.Now().UTC()
		perm := proto.Interaction{
			ID: "ix_atomic_promoted", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
			ToolName: "Read", Summary: "read config.go", ToolInput: json.RawMessage(`{"file_path":"config.go"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := raiseCardAsync(t, t.Context(), svc, perm)
		waitUntil(t, "routed card delivered to main-conv", func() bool {
			return hub.hasSend("main-conv", "interaction_id="+perm.ID)
		})

		notify := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "notify_user", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"title":"Update","body":"Promoted to owner."}`),
		})
		if notify.IsError {
			t.Fatalf("notify_user failed: %+v", notify)
		}

		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"` + perm.ID + `","allow":true,"reason":"Approved.","finish_silent":true}`),
		})
		if res.IsError {
			t.Fatalf("promoted atomic interaction_answer failed: %+v", res)
		}
		out := atomicToolResultText(res)
		if strings.Contains(out, `"visibility":"silent"`) {
			t.Fatalf("promoted turn must never emit visibility=silent: %q", out)
		}
		var receipt map[string]any
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt["visibility"] != "user" || receipt["noop"] != true || receipt["downgraded"] != true {
			t.Fatalf("expected downgraded user receipt, got %+v", receipt)
		}
		if r, _ := receipt["result"].(string); strings.TrimSpace(r) == "" {
			t.Fatalf("missing primary result in promoted receipt: %+v", receipt)
		}
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("routed card did not resolve")
		}
	})

	t.Run("ordinary non-supervision turn returns fail-visible noop receipt and plain call stays text", func(t *testing.T) {
		svc, _, hub := newOffCardsEnv(t, "off", cardpolicy.SupervisionMainOnly)
		now := time.Now().UTC()

		leadPerm1 := proto.Interaction{
			ID: "ix_ordinary_noop", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
			ToolName: "Bash", Summary: "ls /tmp", ToolInput: json.RawMessage(`{"command":"ls /tmp"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done1 := raiseCardAsync(t, t.Context(), svc, leadPerm1)
		waitUntil(t, "lead1 internal permission delivered to main-conv", func() bool {
			return hub.hasSend("main-conv", "interaction_id="+leadPerm1.ID)
		})
		// End the supervision turn before calling interaction_answer so no active supervision hold remains.
		svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "main-conv"})
		res1 := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"` + leadPerm1.ID + `","allow":true,"reason":"Safe ls.","finish_silent":true}`),
		})
		if res1.IsError {
			t.Fatalf("ordinary atomic interaction_answer failed: %+v", res1)
		}
		var receipt map[string]any
		if err := json.Unmarshal([]byte(atomicToolResultText(res1)), &receipt); err != nil {
			t.Fatalf("expected noop JSON receipt: %v (%q)", err, atomicToolResultText(res1))
		}
		if receipt["noop"] != true || receipt["ok"] != true || receipt["visibility"] != nil {
			t.Fatalf("ordinary turn must return fail-visible noop without visibility: %+v", receipt)
		}
		select {
		case <-done1:
		case <-time.After(4 * time.Second):
			t.Fatal("first card did not resolve")
		}

		// Unknown interaction fails visibly and never returns a silent receipt.
		missing := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"ix_missing","allow":true,"finish_silent":true}`),
		})
		if !missing.IsError || strings.Contains(atomicToolResultText(missing), `"visibility":"silent"`) {
			t.Fatalf("unknown interaction must fail visibly: %+v", missing)
		}

		// Plain interaction_answer without finish_silent preserves plain-text output.
		leadPerm2 := proto.Interaction{
			ID: "ix_plain_text", MachineID: "server", SessionID: "lead1", Kind: proto.IxPermission,
			ToolName: "Bash", Summary: "pwd", ToolInput: json.RawMessage(`{"command":"pwd"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done2 := raiseCardAsync(t, t.Context(), svc, leadPerm2)
		waitUntil(t, "second lead1 permission delivered to main-conv", func() bool {
			return hub.hasSend("main-conv", "interaction_id="+leadPerm2.ID)
		})
		res2 := svc.Tool(t.Context(), assistant.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: "main-conv",
			Arguments: json.RawMessage(`{"machine":"server","session_id":"lead1","interaction_id":"` + leadPerm2.ID + `","allow":true,"reason":"Safe pwd."}`),
		})
		if res2.IsError || strings.HasPrefix(strings.TrimSpace(atomicToolResultText(res2)), "{") {
			t.Fatalf("plain interaction_answer must remain plain text: %+v", res2)
		}
		select {
		case <-done2:
		case <-time.After(4 * time.Second):
			t.Fatal("second card did not resolve")
		}
	})
}
