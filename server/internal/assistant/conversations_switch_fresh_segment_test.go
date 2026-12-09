//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type freshSegmentSwitchTestItem struct {
	ConversationID  string                          `json:"conversation_id"`
	OperationID     string                          `json:"operation_id"`
	Outcome         string                          `json:"outcome"`
	Code            string                          `json:"code"`
	Reason          string                          `json:"reason"`
	FreshSegment    bool                            `json:"fresh_segment"`
	Level           proto.SwitchLevel               `json:"level"`
	SummarySource   proto.HandoffSummarySource      `json:"summary_source"`
	SummaryFallback string                          `json:"summary_fallback"`
	Before          conversationSwitchTestExecution `json:"before"`
	Target          conversationSwitchTestExecution `json:"target"`
}

type freshSegmentSwitchTestReport struct {
	BatchID   string                       `json:"batch_id"`
	RestoreOf string                       `json:"restore_of"`
	Items     []freshSegmentSwitchTestItem `json:"items"`
}

func freshSegmentSwitchToolCall(t *testing.T, s *Service, arguments string) freshSegmentSwitchTestReport {
	t.Helper()
	text, err := s.runTool(ownerConfirmed(context.Background()), "server", "main-chat", "conversations_switch", json.RawMessage(arguments))
	if err != nil {
		t.Fatalf("conversations_switch: %v", err)
	}
	var report freshSegmentSwitchTestReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("decode conversations_switch response %q: %v", text, err)
	}
	if len(report.Items) != 1 {
		t.Fatalf("conversation switch items: %+v", report)
	}
	return report
}

func TestConversationSwitchRejectsClientAutomaticSectionMarker(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	const body = `{"operation_id":"operation","expected_epoch":1,"source_machine_id":"box","machine_id":"box","launcher":"example","auto_fresh_segment":true}`
	for _, tc := range []struct{ lang, message string }{
		{"en", "Remove auto_fresh_segment from the request. Persona sets it when it starts a new section automatically."},
		{"zh-Hans", "请从请求中去掉 auto_fresh_segment 字段。Persona 自动开启新一段对话时会设置它。"},                 // i18n-ignore: expected localized HTTP response
		{"ja", "リクエストから auto_fresh_segment フィールドを除いてください。Persona が会話に新しい区切りを自動で作るときに設定します。"}, // i18n-ignore: expected localized HTTP response
	} {
		t.Run(tc.lang, func(t *testing.T) {
			r := appRequest(t, s, http.MethodPost, "/api/v1/assistant/conversations/chat/switch", body, tc.lang)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400. Body: %s", r.Code, r.Body.String())
			}
			var response struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != "bad_request" || response.Error != tc.message {
				t.Fatalf("error = %+v, want bad_request with %q", response, tc.message)
			}
			t.Logf("HTTP %d, %s: %s", r.Code, response.Code, response.Error)
		})
	}
}

func TestConversationSwitchFreshSegmentToolSchema(t *testing.T) {
	for _, language := range []string{"", "en", "ja"} {
		tool := prompts.Tool("conversations_switch", language)
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema.Properties["fresh_segment"]; !ok {
			t.Errorf("language %q does not expose fresh_segment: %s", language, tool.InputSchema)
		}
	}
}

func TestConversationSwitchFreshSegmentSameAgyExecution(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	ctx := context.Background()
	model := "test-model"
	r.f.mu.Lock()
	r.f.known["agy-chat"] = true
	r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{
		SessionID: "agy-chat", MachineID: "server", Assistant: true, Agent: "agy", Launcher: "gem-agy",
		Model: model, RequestedModel: &model, Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100,
	})
	r.f.mu.Unlock()
	putLaunchers(t, r.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "gem-agy", Agent: "agy", BaseURL: "https://provider.example", Model: model,
		Models: []proto.ProviderModel{{ID: model}},
	}})
	r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
		return segmentTarget{Registered: true, Engine: "agy", SupervisionPolicy: true, Prepare: true}, nil
	})
	const handoff = "Open to-do: todo-123; unresolved wait: the owner's decision; key file: docs/assistant/assistant.md."
	r.f.answerNode(DeviceAssistantHandoff, func(string, json.RawMessage) (any, error) {
		return map[string]any{"summary": handoff}, nil
	})

	started := freshSegmentSwitchToolCall(t, r.s, `{"conversation_ids":["agy-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`)
	if started.BatchID == "" || !started.Items[0].FreshSegment || started.Items[0].OperationID == "" {
		t.Fatalf("fresh same-execution switch was not durably planned: %+v", started)
	}
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"agy-chat": conversationSwitchSwitched})
	settled := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+started.BatchID+`"}`)
	if settled.Items[0].SummarySource != proto.HandoffSummaryRuntime || settled.Items[0].SummaryFallback != "" {
		t.Fatalf("agy fresh switch did not report runtime summary provenance: %+v", settled.Items[0])
	}
	logical, err := r.d.LogicalConversation(ctx, "server", "agy-chat")
	if err != nil || logical == nil || logical.Epoch != 2 || len(logical.Segments) != 2 || len(visibleSegments(logical)) != 2 {
		t.Fatalf("same-execution rotation did not retain two segments at epoch 2: %+v, %v", logical, err)
	}
	active, ok := logical.Active()
	if !ok || active.ID == logical.Segments[0].ID || active.Launcher != "gem-agy" || active.Model != model || logical.Switch != nil {
		t.Fatalf("fresh target is not the active same-execution segment: %+v", logical)
	}
	preparations := conversationSwitchTestPreparations(r)
	if len(preparations) != 1 || preparations[0]["launcher"] != "gem-agy" || preparations[0]["model"] != model {
		t.Fatalf("fresh target preparations: %+v", preparations)
	}
	if _, exists := preparations[0]["text"]; exists {
		t.Fatalf("the prepared target was not empty: %+v", preparations[0])
	}
	conversationSwitchTestNoSyntheticMessage(t, r)

	var mu sync.Mutex
	var sent []map[string]any
	r.f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		sent = append(sent, p)
		mu.Unlock()
		return map[string]any{"ok": true, "session_id": p["session_id"]}, nil
	})
	to := func(id string) []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		var out []map[string]any
		for _, p := range sent {
			if p["session_id"] == id {
				out = append(out, p)
			}
		}
		return out
	}
	send := func(text, id string) {
		t.Helper()
		if err := r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "agy-chat", "text": text, "client_msg_id": id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	send("continue with the current request", "fresh-owner-1")
	waitFor(t, "the first input on the fresh agy segment", func() bool {
		r.s.logicalSweep(ctx)
		return len(to("prepared-chat-1")) == 1
	})
	first := to("prepared-chat-1")[0]
	firstText := fmt.Sprint(first["text"])
	if first["client_msg_id"] != "fresh-owner-1" || !strings.Contains(firstText, handoff) ||
		!strings.Contains(firstText, "continue with the current request") || strings.Count(firstText, "<persona-context") != 1 {
		t.Fatalf("the first fresh-segment input did not carry the handoff once: %+v", first)
	}
	send("the following input", "fresh-owner-2")
	waitFor(t, "the second input on the fresh agy segment", func() bool {
		r.s.logicalSweep(ctx)
		return len(to("prepared-chat-1")) == 2
	})
	secondText := fmt.Sprint(to("prepared-chat-1")[1]["text"])
	if strings.Contains(secondText, "<persona-context") || strings.Contains(secondText, handoff) {
		t.Fatalf("the handoff was injected more than once: %q", secondText)
	}
	if got := to("agy-chat"); len(got) != 0 {
		t.Fatalf("input reached the retired source: %+v", got)
	}

	restoring := freshSegmentSwitchToolCall(t, r.s, `{"restore_batch_id":"`+started.BatchID+`"}`)
	if restoring.RestoreOf != started.BatchID || !restoring.Items[0].FreshSegment {
		t.Fatalf("restore lost the fresh-segment intent: %+v", restoring)
	}
	conversationSwitchTestDrive(t, r.s, restoring.BatchID, map[string]string{"agy-chat": conversationSwitchSwitched})
	logical, err = r.d.LogicalConversation(ctx, "server", "agy-chat")
	if err != nil || logical == nil || logical.Epoch != 3 || len(logical.Segments) != 3 || len(visibleSegments(logical)) != 3 {
		t.Fatalf("same-execution restore did not create a third retained segment: %+v, %v", logical, err)
	}
	preparations = conversationSwitchTestPreparations(r)
	if len(preparations) != 2 || preparations[1]["launcher"] != "gem-agy" || preparations[1]["model"] != model {
		t.Fatalf("restore did not prepare the exact saved execution: %+v", preparations)
	}
}

func TestConversationSwitchFreshSegmentRefusesBusyAndPendingInteraction(t *testing.T) {
	for _, test := range []struct {
		name  string
		state func(*proto.Session)
	}{
		{"working", func(row *proto.Session) { row.Status, row.State = proto.StatusWorking, proto.StateWorking }},
		{"pending interaction", func(row *proto.Session) {
			row.Status, row.State, row.PendingInteractions = proto.StatusIdle, proto.StateNeedsYou, 1
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newConversationSwitchTestRig(t)
			r.setTurn(proto.StatusIdle)
			r.f.mu.Lock()
			for i := range r.f.sessions["server"] {
				if r.f.sessions["server"][i].SessionID == "busy-chat" {
					test.state(&r.f.sessions["server"][i])
				}
			}
			r.f.mu.Unlock()
			const target = `"conversation_ids":["busy-chat"],"launcher":"sub","model":"old-model","effort":"medium"`
			report := freshSegmentSwitchToolCall(t, r.s, `{`+target+`,"fresh_segment":true}`)
			item := report.Items[0]
			if report.BatchID != "" || item.Outcome != conversationSwitchRefused || item.Code != assistantwire.CodeConversationBusy || item.OperationID != "" {
				t.Fatalf("non-idle fresh segment was not refused with busy: %+v", report)
			}
			if logical, err := r.d.LogicalConversation(context.Background(), "server", "busy-chat"); err != nil || logical != nil {
				t.Fatalf("refused fresh segment changed the conversation: %+v, %v", logical, err)
			}
			if calls := conversationSwitchTestOperationCallsFor(r, "busy-chat"); len(calls) != 0 {
				t.Fatalf("refused fresh segment reached the node: %+v", calls)
			}

			// The same busy conversation keeps the existing queued behavior when fresh_segment is omitted.
			ordinary := freshSegmentSwitchToolCall(t, r.s, `{`+target+`}`)
			if ordinary.BatchID == "" || ordinary.Items[0].Outcome != conversationSwitchQueued || ordinary.Items[0].FreshSegment {
				t.Fatalf("ordinary busy switch no longer queues: %+v", ordinary)
			}
		})
	}
}

func TestLogicalSummaryHasABoundedUTF8Page(t *testing.T) {
	calls := 0
	h, fallback, err := summarizeLogicalHandoff(t.Context(), logicalSummaryTestHandoff(), "", func(context.Context) (assistantwire.ModelCompleteResult, error) {
		calls++
		return assistantwire.ModelCompleteResult{Text: strings.Repeat("界", 9000)}, nil
	})
	if err != nil || fallback != "" || calls != 1 {
		t.Fatalf("summary call: calls=%d fallback=%q err=%v", calls, fallback, err)
	}
	if len(h.Summary) > logicalHandoffSummaryMaxBytes || !utf8.ValidString(h.Summary) || !h.Partial || !strings.HasSuffix(h.Summary, "…") {
		t.Fatalf("over-page summary was not bounded and marked partial: bytes=%d runes=%d partial=%v", len(h.Summary), utf8.RuneCountInString(h.Summary), h.Partial)
	}
}

func TestConversationSwitchSummarySourceAndFallbackReceipt(t *testing.T) {
	t.Run("live runtime summary bypasses stale empty persisted summary", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		ctx := context.Background()
		model := "test-model"
		r.f.mu.Lock()
		r.f.known["agy-chat"] = true
		r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{
			SessionID: "agy-chat", MachineID: "server", Assistant: true, Agent: "agy", Launcher: "gem-agy",
			Model: model, RequestedModel: &model, Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100,
		})
		r.f.mu.Unlock()
		putLaunchers(t, r.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "gem-agy", Agent: "agy", BaseURL: "https://provider.example", Model: model,
			Models: []proto.ProviderModel{{ID: model}},
		}})
		// Seed Postgres conversation_histories with SummaryKnown=true and empty summary (as recorded before agy checkpoint extraction).
		if err := r.d.PutConversationPage(ctx, db.ConversationPage{
			MachineID: "server", SessionID: "agy-chat", History: "h1", Revision: 100,
			FromSeq: 0, ThroughSeq: 2, Tail: true,
			Items: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier question"},
				{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "earlier answer"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := r.d.PutConversationSummary(ctx, "server", "agy-chat", "h1", 100, ""); err != nil {
			t.Fatal(err)
		}
		r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
			return segmentTarget{Registered: true, Engine: "agy", SupervisionPolicy: true, Prepare: true}, nil
		})
		const checkpointSummary = "Live agy CHECKPOINT summary"
		r.f.answerNode(DeviceAssistantHandoff, func(string, json.RawMessage) (any, error) {
			return map[string]any{"summary": checkpointSummary}, nil
		})

		started := freshSegmentSwitchToolCall(t, r.s, `{"conversation_ids":["agy-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"agy-chat": conversationSwitchSwitched})
		status := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+started.BatchID+`"}`)
		if status.Items[0].SummarySource != proto.HandoffSummaryRuntime || status.Items[0].SummaryFallback != "" {
			t.Fatalf("expected runtime summary without fallback, got %+v", status.Items[0])
		}
		logical, err := r.d.LogicalConversation(ctx, "server", "agy-chat")
		if err != nil || logical == nil {
			t.Fatalf("logical conversation: %+v %v", logical, err)
		}
		active, ok := logical.Active()
		if !ok {
			t.Fatalf("no active segment: %+v", logical)
		}
		rawHandoff, err := r.d.ConversationPendingHandoff(ctx, "server", "agy-chat", active.ID)
		if err != nil {
			t.Fatal(err)
		}
		var saved mainHandoff
		if err := json.Unmarshal(rawHandoff, &saved); err != nil || saved.Summary != checkpointSummary || saved.SummarySource != proto.HandoffSummaryRuntime {
			t.Fatalf("saved handoff did not keep live checkpoint summary: %+v (err=%v)", saved, err)
		}
	})

	t.Run("fallback degradation exposes summary_source and summary_fallback on batch receipt", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		logicalSummaryTestTimeout(t, 50*time.Millisecond)
		model := "test-model"
		r.f.mu.Lock()
		r.f.known["agy-chat"] = true
		r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{
			SessionID: "agy-chat", MachineID: "server", Assistant: true, Agent: "agy", Launcher: "gem-agy",
			Model: model, RequestedModel: &model, Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100,
		})
		r.f.mu.Unlock()
		putLaunchers(t, r.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "gem-agy", Agent: "agy", BaseURL: "https://provider.example", Model: model,
			Models: []proto.ProviderModel{{ID: model}},
		}})
		r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
			return segmentTarget{Registered: true, Engine: "agy", SupervisionPolicy: true, Prepare: true}, nil
		})
		// Empty runtime summary forces kb model synthesis, which returns no summary in this test fixture.
		r.f.answerNode(DeviceAssistantHandoff, func(string, json.RawMessage) (any, error) {
			return map[string]any{"summary": ""}, nil
		})

		started := freshSegmentSwitchToolCall(t, r.s, `{"conversation_ids":["agy-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"agy-chat": conversationSwitchSwitched})
		status := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+started.BatchID+`"}`)
		if status.Items[0].SummarySource != proto.HandoffSummaryNone || strings.TrimSpace(status.Items[0].SummaryFallback) == "" {
			t.Fatalf("expected non-silent fallback receipt metadata, got %+v", status.Items[0])
		}
	})

	t.Run("in-place switch omits summary_source and summary_fallback for backward compatibility", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		r.setTurn(proto.StatusIdle)
		text, err := r.s.runTool(ownerConfirmed(context.Background()), "server", "main-chat", "conversations_switch",
			json.RawMessage(`{"conversation_ids":["fresh-chat"],"launcher":"sub","model":"old-model","effort":"high"}`))
		if err != nil {
			t.Fatalf("conversations_switch: %v", err)
		}
		if strings.Contains(text, `"summary_source"`) || strings.Contains(text, `"summary_fallback"`) {
			t.Fatalf("in-place switch must omit handoff summary fields: %s", text)
		}
	})
}

func TestAutoFreshSegmentManagerConfigAndBoundedRender(t *testing.T) {
	file, ctx, now := filepath.Join(t.TempDir(), "manager.json"), context.Background(), time.Now().UTC()
	if err := os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":true,"idle_minutes":20,"min_compactions":2,"session_ids":["lead-a","lead-b"],"exclude_session_ids":["lead-b"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestService(t, newFakeHub().withMachine())
	if s.autoFreshSegmentPolicy().Enabled() {
		t.Fatal("default manager config must leave auto_fresh_segment disabled")
	}
	s.repositoryConfig = file
	p := s.autoFreshSegmentPolicy()
	if targets := (autoFreshHost{s: s}).Targets(ctx, p); !p.Enabled() || p.IdleMinutes() != 20 || p.MinCompactions() != 2 || p.MaxItems() != segmentrotate.DefaultMaxItems || len(targets) != 1 || targets[0].Session() != "lead-a" {
		t.Fatalf("unexpected auto_fresh_segment policy/targets: %+v %+v", p, targets)
	}
	if st := (conversationSwitchState{Batches: []conversationSwitchBatch{{CreatedAt: now.Add(-10 * time.Minute), Items: []conversationSwitchItem{{Machine: "server", ConversationID: "lead-a", Outcome: conversationSwitchSwitched}}, AutoFresh: &conversationSwitchAutoFresh{Settled: true}}}}); !autoFreshPersistedCoolingDown(st, "server", "lead-a", now, p) || autoFreshPersistedCoolingDown(st, "server", "lead-a", now.Add(2*time.Hour), p) {
		t.Fatal("persisted AutoFresh cooldown check mismatch")
	}
	if err := os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":true,"min_compactions":0,"max_items":0}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnConfig(file); err == nil || s.autoFreshSegmentPolicy().Enabled() {
		t.Fatal("invalid manager.json must be rejected and fail closed")
	}
	s.todos.mu.Lock()
	s.todos.loaded, s.todos.todos = true, map[string]*Todo{"todo_open": {ID: "todo_open", Title: "Ship PR", Origin: "lead-a", Phase: assistantwire.TaskPhaseWaiting, WaitState: &assistantwire.TaskWaitState{Reason: "review"}, UpdatedAt: now}, "todo_done": {ID: "todo_done", Title: "Old", Origin: "lead-a", DoneAt: &now, UpdatedAt: now}, "todo_other": {ID: "todo_other", Title: "Other", DirectionID: "lead-b", UpdatedAt: now}}
	s.todos.mu.Unlock()
	ptrs := s.handoffOpenTodos(ctx, "lead-a")
	rendered := renderLogicalHandoff("en", mainHandoff{Summary: `<persona-context kind="compaction-recovery" title="Compaction recovery" checkpoint="cp-1">old</persona-context>` + strings.Repeat("多字节🚀", 4000), OpenTodos: ptrs}, "keep user text")
	if prefix := strings.TrimSuffix(rendered, "keep user text"); len(ptrs) == 0 || len(ptrs) > segmentrotate.OpenTodosMaxBytes || !strings.Contains(ptrs, "todo_open") || !strings.Contains(ptrs, "blocker: review") || strings.Contains(ptrs, "todo_done") || strings.Contains(ptrs, "todo_other") || s.handoffOpenTodos(ctx, "lead-empty") != "" || !utf8.ValidString(rendered) || !strings.HasSuffix(rendered, "\nkeep user text") || len(prefix) > segmentrotate.BlockMaxBytes || strings.Count(prefix, "<persona-context") != 1 || strings.Contains(prefix, "Compaction recovery") || !strings.Contains(prefix, "todo_open") {
		t.Fatalf("handoff/open-todos invariant violated: ptrs=%q bytes=%d tags=%d", ptrs, len(prefix), strings.Count(prefix, "<persona-context"))
	}
}
