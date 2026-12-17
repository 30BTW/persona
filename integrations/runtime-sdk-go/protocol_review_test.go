package runtimesdk

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Realistic node session.send payload, assembled from the keys
// server/internal/node/assistant_runtime.go puts on the wire (the turn map plus
// the origin / inbox / guest blocks). Values are synthetic fixtures.
const nodeSendPayload = `{
  "session_id": "runtime-sess-7f3a9c",
  "text": "Follow up on the inbox item",
  "client_msg_id": "01JTESTMSG0000000000000001",
  "assistant": true,
  "env": {
    "PERSONA_INBOX": "1",
    "PATH": "/usr/local/bin:/usr/bin:/bin",
    "MODEL_PROVIDER": "test-provider"
  },
  "model": "example-model-4-5",
  "effort": "high",
  "origin": "inbox",
  "origin_token": "0123456789abcdef0123456789abcdef",
  "inbox_policy": {
    "deny_read_paths": ["/private/tmp/secret"],
    "forbid_elicitation": true,
    "force_command_ask": false
  },
  "guest_policy": {
    "kind": "meeting",
    "tools": ["read", "write"],
    "cwd": "/tmp/guest-room",
    "strip_builtin_tools": true,
    "isolate_owner_setup": true
  },
  "guest_token": "fedcba9876543210fedcba9876543210",
  "restart_worker": true,
  "memory_dir": "/tmp/persona-home/assistant/memory",
  "mode": "auto",
  "context": "Previous turn context",
  "supervision_instructions": "Keep answers short.",
  "a2a_wake_on_send": true,
  "channel": "default",
  "native_channel": false,
  "orchestrator": {"planner": "planner-model", "executor": "executor-model"},
  "assistant_write_boundary": true,
  "assistant_sandbox": ["workspace"],
  "assistant_write_generation": 7,
  "future_forwarded_field": {"still": "preserved"}
}`

func TestSendRequestDecodesAllNodeForwardedFields(t *testing.T) {
	var req SendRequest
	if err := json.Unmarshal([]byte(nodeSendPayload), &req); err != nil {
		t.Fatalf("unmarshal node payload: %v", err)
	}

	if req.SessionID != "runtime-sess-7f3a9c" {
		t.Fatalf("session_id = %q", req.SessionID)
	}
	if req.Text != "Follow up on the inbox item" || req.ClientMsgID == "" {
		t.Fatalf("base fields not decoded: %+v", req)
	}

	// P1 defect 1: the eight fields the review flagged.
	if len(req.Env) != 3 || req.Env["PERSONA_INBOX"] != "1" || req.Env["MODEL_PROVIDER"] != "test-provider" {
		t.Fatalf("env not decoded: %#v", req.Env)
	}
	if req.Model != "example-model-4-5" {
		t.Fatalf("model = %q", req.Model)
	}
	if req.Effort != DriverEffortHigh {
		t.Fatalf("effort = %q want %q", req.Effort, DriverEffortHigh)
	}
	if req.Origin != "inbox" {
		t.Fatalf("origin = %q", req.Origin)
	}
	if req.OriginToken != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("origin_token = %q", req.OriginToken)
	}
	if req.InboxPolicy == nil {
		t.Fatal("inbox_policy not decoded")
	} else {
		if got := req.InboxPolicy.DenyReadPaths; len(got) != 1 || got[0] != "/private/tmp/secret" {
			t.Fatalf("inbox_policy.deny_read_paths = %#v", got)
		}
		if !req.InboxPolicy.ForbidElicitation || req.InboxPolicy.ForceCommandAsk {
			t.Fatalf("inbox_policy booleans wrong: %+v", req.InboxPolicy)
		}
	}
	if req.GuestPolicy == nil {
		t.Fatal("guest_policy not decoded")
	} else {
		if req.GuestPolicy.Kind != "meeting" || len(req.GuestPolicy.Tools) != 2 || req.GuestPolicy.Cwd != "/tmp/guest-room" {
			t.Fatalf("guest_policy scalar/list wrong: %+v", req.GuestPolicy)
		}
		if !req.GuestPolicy.StripBuiltinTools || !req.GuestPolicy.IsolateOwnerSetup {
			t.Fatalf("guest_policy booleans wrong: %+v", req.GuestPolicy)
		}
	}
	if !req.RestartWorker {
		t.Fatal("restart_worker = false, want true")
	}

	// Other forwarded keys the audit found must also survive.
	if req.GuestToken != "fedcba9876543210fedcba9876543210" {
		t.Fatalf("guest_token = %q", req.GuestToken)
	}
	if req.Channel != "default" || req.Orchestrator == nil ||
		req.Orchestrator.Planner != "planner-model" || req.Orchestrator.Executor != "executor-model" {
		t.Fatalf("agent-specific turn fields wrong: channel=%q orchestrator=%+v", req.Channel, req.Orchestrator)
	}
	if !req.AssistantWriteBoundary || len(req.AssistantSandbox) != 1 || req.AssistantWriteGeneration != 7 {
		t.Fatalf("write profile fields wrong: boundary=%v sandbox=%#v gen=%d",
			req.AssistantWriteBoundary, req.AssistantSandbox, req.AssistantWriteGeneration)
	}

	// RawParams retains the complete payload, including fields not modeled.
	if len(req.RawParams) == 0 || !bytes.Contains(req.RawParams, []byte(`"future_forwarded_field"`)) {
		t.Fatalf("RawParams did not retain the full payload: %d bytes", len(req.RawParams))
	}
}

// TestSendRequestOverWireReachesOnSend drives the real client + fake node path
// so the decoded struct is the one the runtime handler receives.
func TestSendRequestOverWireReachesOnSend(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{})

	got := make(chan SendRequest, 1)
	client, err := NewClient(Config{
		Runtime:    "send-fields-driver",
		SocketPath: node.socketPath,
		OnSend: func(_ context.Context, req SendRequest) (SendResult, error) {
			got <- req
			return SendResult{OK: true}, nil
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	var result SendResult
	if err := node.CallClient(ctx, MethodSessionSend, json.RawMessage(nodeSendPayload), &result); err != nil {
		t.Fatalf("node session.send: %v", err)
	}
	select {
	case req := <-got:
		if req.Origin != "inbox" || req.Model != "example-model-4-5" || !req.RestartWorker {
			t.Fatalf("handler received incomplete SendRequest: %+v", req)
		}
		if req.InboxPolicy == nil || req.GuestPolicy == nil || len(req.Env) != 3 {
			t.Fatalf("handler missing policy/env: %+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnSend was not invoked")
	}
}

// nodeAgentModel mirrors server/internal/proto.AgentModel's wire tags exactly.
// The node decodes runtime.hello launchers[].models into []proto.AgentModel.
type nodeAgentModel struct {
	ID              string             `json:"id"`
	Name            string             `json:"name"`
	Description     string             `json:"description,omitempty"`
	ContextWindow   int                `json:"context_window,omitempty"`
	Resolved        string             `json:"resolved,omitempty"`
	ResolvedOffered bool               `json:"resolved_offered,omitempty"`
	Default         bool               `json:"default,omitempty"`
	Efforts         []string           `json:"efforts,omitempty"`
	DefaultEffort   string             `json:"default_effort,omitempty"`
	EffortOptions   []nodeEffortOption `json:"effort_options,omitempty"`
	ServiceTiers    []nodeServiceTier  `json:"service_tiers,omitempty"`
	Custom          bool               `json:"custom,omitempty"`
	Price           *nodeModelPrice    `json:"price,omitempty"`
	Aliases         []string           `json:"aliases,omitempty"`
	EffortModels    map[string]string  `json:"effort_models,omitempty"`
	Orchestrator    *nodeOrchestrator  `json:"orchestrator,omitempty"`
	EdgeTier        string             `json:"edge_tier,omitempty"`
}

type nodeEffortOption struct {
	ID    string `json:"id"`
	Model string `json:"model,omitempty"`
}

type nodeServiceTier struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type nodeModelPrice struct {
	Input        float64  `json:"input"`
	Output       float64  `json:"output"`
	CacheRead    *float64 `json:"cache_read,omitempty"`
	CacheWrite   *float64 `json:"cache_write,omitempty"`
	CacheWrite1h *float64 `json:"cache_write_1h,omitempty"`
}

type nodeOrchestrator struct {
	DefaultPlanner  string `json:"default_planner,omitempty"`
	DefaultExecutor string `json:"default_executor,omitempty"`
}

// TestLauncherModelsSerializeAsAgentModelObjects proves the SDK hello payload
// decodes without error through a struct with the node's exact AgentModel shape.
func TestLauncherModelsSerializeAsAgentModelObjects(t *testing.T) {
	cacheRead := 0.5
	hello := HelloRequest{
		Runtime: "model-objects-driver",
		Caps:    HelloCaps{Start: true},
		Launchers: []HelloLauncher{{
			Name:  "claude",
			Agent: "claude",
			Models: []AgentModel{{
				ID:              "opus",
				Name:            "Claude Opus",
				Description:     "Top tier",
				ContextWindow:   1_000_000,
				Resolved:        "opus-4",
				ResolvedOffered: true,
				Default:         true,
				Efforts:         []string{"low", "medium", "high"},
				DefaultEffort:   "high",
				EffortOptions:   []ModelEffortOption{{ID: "high", Model: "opus-high"}},
				ServiceTiers:    []ServiceTier{{ID: "priority", Name: "Priority"}},
				Custom:          false,
				Price:           &ModelPrice{Input: 15, Output: 75, CacheRead: &cacheRead},
				Aliases:         []string{"opus-4", "opus"},
				EffortModels:    map[string]string{"high": "opus-high"},
				Orchestrator:    &OrchestratorSpec{DefaultPlanner: "planner", DefaultExecutor: "executor"},
				EdgeTier:        "native",
			}},
		}},
	}

	raw, err := json.Marshal(hello)
	if err != nil {
		t.Fatalf("marshal hello: %v", err)
	}
	// The review defect: models must be objects, not bare strings.
	if !bytes.Contains(raw, []byte(`"models":[{"id":"opus"`)) {
		t.Fatalf("models not serialized as AgentModel objects: %s", raw)
	}

	// Decode with the node-side shape: a []string models field would fail here.
	var nodeHello struct {
		Launchers []struct {
			Name   string           `json:"name"`
			Models []nodeAgentModel `json:"models"`
		} `json:"launchers"`
	}
	if err := json.Unmarshal(raw, &nodeHello); err != nil {
		t.Fatalf("node-shaped decode of hello failed: %v", err)
	}
	if len(nodeHello.Launchers) != 1 || len(nodeHello.Launchers[0].Models) != 1 {
		t.Fatalf("node decode launchers/models wrong: %+v", nodeHello.Launchers)
	}
	m := nodeHello.Launchers[0].Models[0]
	if m.ID != "opus" || m.Name != "Claude Opus" || m.ContextWindow != 1_000_000 ||
		!m.Default || m.DefaultEffort != "high" || m.EdgeTier != "native" {
		t.Fatalf("agent model scalar fields mismatch: %+v", m)
	}
	if len(m.Efforts) != 3 || m.Efforts[2] != "high" {
		t.Fatalf("efforts mismatch: %#v", m.Efforts)
	}
	if len(m.EffortOptions) != 1 || m.EffortOptions[0].ID != "high" || m.EffortOptions[0].Model != "opus-high" {
		t.Fatalf("effort options mismatch: %+v", m.EffortOptions)
	}
	if len(m.ServiceTiers) != 1 || m.ServiceTiers[0].ID != "priority" {
		t.Fatalf("service tiers mismatch: %+v", m.ServiceTiers)
	}
	if m.Price == nil || m.Price.Input != 15 || m.Price.Output != 75 || m.Price.CacheRead == nil || *m.Price.CacheRead != 0.5 {
		t.Fatalf("price mismatch: %+v", m.Price)
	}
	if len(m.Aliases) != 2 || m.EffortModels["high"] != "opus-high" {
		t.Fatalf("aliases/effort_models mismatch: %+v %#v", m.Aliases, m.EffortModels)
	}
	if m.Orchestrator == nil || m.Orchestrator.DefaultPlanner != "planner" || m.Orchestrator.DefaultExecutor != "executor" {
		t.Fatalf("orchestrator mismatch: %+v", m.Orchestrator)
	}
}

func TestSessionItemsFromSeqNilOmittedAndZeroEmitted(t *testing.T) {
	// nil pointer: the key must be absent (older continuation batches).
	omitted, err := json.Marshal(SessionItemsEvent{SessionID: "s1", ToSeq: 3})
	if err != nil {
		t.Fatalf("marshal nil FromSeq: %v", err)
	}
	if bytes.Contains(omitted, []byte("from_seq")) {
		t.Fatalf("nil FromSeq must omit the key, got %s", omitted)
	}

	// Ptr(0): an explicit zero must be on the wire to trigger the node reset.
	zero, err := json.Marshal(SessionItemsEvent{SessionID: "s1", ToSeq: 3, FromSeq: Ptr(0)})
	if err != nil {
		t.Fatalf("marshal zero FromSeq: %v", err)
	}
	if !bytes.Contains(zero, []byte(`"from_seq":0`)) {
		t.Fatalf("Ptr(0) must emit exactly from_seq:0, got %s", zero)
	}

	// The node decodes from_seq into *int and tests *FromSeq == 0.
	var nodeShape struct {
		FromSeq *int `json:"from_seq"`
	}
	if err := json.Unmarshal(zero, &nodeShape); err != nil {
		t.Fatalf("decode zero from_seq: %v", err)
	}
	if nodeShape.FromSeq == nil || *nodeShape.FromSeq != 0 {
		t.Fatalf("node-shaped from_seq = %+v, want pointer to 0", nodeShape.FromSeq)
	}

	// A positive cursor still serializes.
	positive, err := json.Marshal(SessionItemsEvent{SessionID: "s1", ToSeq: 9, FromSeq: Ptr(4)})
	if err != nil {
		t.Fatalf("marshal positive FromSeq: %v", err)
	}
	if !bytes.Contains(positive, []byte(`"from_seq":4`)) {
		t.Fatalf("Ptr(4) must emit from_seq:4, got %s", positive)
	}
}
