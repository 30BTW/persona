package node

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// decisionMessage extracts the deny decision message from a runPermissionHook result, matching the hook envelope
// shape asserted by the other hook tests.
func decisionMessage(t *testing.T, out any) string {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Output struct {
			Decision map[string]json.RawMessage `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	var msg string
	if err := json.Unmarshal(response.Output.Decision["message"], &msg); err != nil {
		t.Fatalf("decision message missing or not a string: %s", raw)
	}
	return msg
}

// A current manager sends the unified, actor-attributed receipt (hub-side cardreceipt renderer). The hook must
// feed it to the child verbatim and must never prepend the hardcoded "the user rejected it on the phone" prefix.
func TestPlanDenialUsesHubActorReceipt(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	receipt := "你的只读能力等级在生成卡片之前自动拒绝了这个计划；这是能力策略决定，不是用户本人的操作。修改意见：This task is read-only. Stay in plan mode."
	fh.answer = func(ix proto.Interaction) proto.Resolution {
		if ix.Kind != proto.IxPlan || ix.ToolName != "ExitPlanMode" {
			t.Errorf("plan exit interaction = %+v", ix)
		}
		approve := false
		return proto.Resolution{Approve: &approve, Feedback: "This task is read-only. Stay in plan mode.", ReceiptMessage: receipt}
	}
	out, _ := runPermissionHook(t, n, hookInput{HookEventName: "PermissionRequest", SessionID: decidedSession,
		PermissionMode: "plan", ToolName: "ExitPlanMode", ToolInput: json.RawMessage(`{"plan":"Inspection complete."}`)})
	msg := decisionMessage(t, out)
	if msg != receipt {
		t.Fatalf("hook message must be the hub receipt verbatim\n got: %q\nwant: %q", msg, receipt)
	}
	if strings.Contains(msg, "用户在手机上打回") {
		t.Fatalf("the false phone-owner prefix must not be composed over the hub receipt: %q", msg)
	}
}

// An older manager sends no ReceiptMessage: the node keeps its legacy composition (hardcoded prefix plus the
// feedback) so rolling upgrade does not change the denial shape for old hubs.
func TestPlanDenialLegacyFallbackComposition(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.answer = func(ix proto.Interaction) proto.Resolution {
		approve := false
		return proto.Resolution{Approve: &approve, Feedback: "add tests first"}
	}
	out, _ := runPermissionHook(t, n, hookInput{HookEventName: "PermissionRequest", SessionID: decidedSession,
		PermissionMode: "default", ToolName: "ExitPlanMode", ToolInput: json.RawMessage(`{"plan":"draft"}`)})
	msg := decisionMessage(t, out)
	if !strings.Contains(msg, "用户在手机上打回了这个计划") || !strings.Contains(msg, "修改意见：add tests first") {
		t.Fatalf("legacy fallback composition changed: %q", msg)
	}
}

// A supervisor-answered plan denial carries the dispatcher-actor receipt from the hub; the node passes it through
// without re-attributing it to the owner.
func TestPlanDenialSupervisorReceiptPassthrough(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	receipt := "派出你的对话（你的督办方）打回了这个计划。修改意见：use the JSON format"
	fh.answer = func(ix proto.Interaction) proto.Resolution {
		approve := false
		return proto.Resolution{Approve: &approve, AnsweredBy: proto.AnsweredByAssistant, Feedback: "use the JSON format", ReceiptMessage: receipt}
	}
	out, _ := runPermissionHook(t, n, hookInput{HookEventName: "PermissionRequest", SessionID: decidedSession,
		PermissionMode: "plan", ToolName: "ExitPlanMode", ToolInput: json.RawMessage(`{"plan":"pick a format"}`)})
	msg := decisionMessage(t, out)
	if msg != receipt {
		t.Fatalf("supervisor receipt not passed through: %q", msg)
	}
	if strings.Contains(msg, "用户本人在 Persona 客户端上打回") {
		t.Fatalf("supervisor answer misattributed to the owner: %q", msg)
	}
}
