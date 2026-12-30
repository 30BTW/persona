package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

type codePlanTestConnector struct {
	platformtest.GuestExt
	svc    *assistant.Service
	writes atomic.Int32
}

func (*codePlanTestConnector) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, []proto.Tool{{Name: "mail_send"}}
}

func (*codePlanTestConnector) ConnectorTool(name string) bool      { return name == "mail_send" }
func (*codePlanTestConnector) ToolAccess(name string) (bool, bool) { return name == "mail_send", false }

func (e *codePlanTestConnector) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, _ bool) (proto.ToolResult, bool) {
	if name != "mail_send" {
		return proto.ToolResult{}, false
	}
	ix := proto.Interaction{ID: "ix_code_plan_mail", MachineID: machine, SessionID: session, Kind: proto.IxPermission,
		ToolName: name, ToolInput: args, DecisionClass: proto.DecisionOutward, OutwardWrite: true, ExpiresAt: time.Now().Add(time.Minute)}
	out, err := e.svc.AskPreparedCard(ctx, ix, approvalops.Operation{Apply: func(_ context.Context, answer proto.Resolution) (string, error) {
		if !answer.UserAllowed() {
			return "", approvalops.ErrNotApplied
		}
		if strings.Contains(string(args), `"body":"fail"`) {
			return "", approvalops.ErrNotApplied
		}
		e.writes.Add(1)
		return "sent", nil
	}})
	if err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return proto.TextResult(out.Text, false), true
}

func TestCodePlanSingleCardStopsAfterFirstFailedItem(t *testing.T) {
	const machine, session = "server", "m1"
	store := newDurableBatchMemStore()
	if err := store.PutSetting(t.Context(), "assistant", json.RawMessage(`{
		"machine_id":"server","main":"m1","code_mode_level":"write",
		"owner_reply_approval":true,"owner_reply_approval_phrases":["Yes"]
	}`)); err != nil {
		t.Fatal(err)
	}
	hub := newFleetTestHub(false, assistant.Device{ID: machine, Name: "Computer", Online: true, Reachable: true})
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Devices: &fleetTestDevices{hub: hub}})
	ext := &codePlanTestConnector{svc: s}
	s.SetExtensions(ext)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	readCall := func(op string, args json.RawMessage) proto.ToolResult {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"assistant": true, "session_id": session, "name": "owner_action_prepare",
			"args": args, "op_id": op, "code_write_hash": "1234567890abcdef"})
		if err != nil {
			t.Fatal(err)
		}
		result, handled, err := s.NodeRequest(ctx, machine, "mcp.call", raw)
		if err != nil || !handled {
			t.Fatalf("MCP call = %v, handled=%v err=%v", result, handled, err)
		}
		return result.(proto.ToolResult)
	}
	args := json.RawMessage(`{"items":[{"tool":"mail_send","input":{"body":"first"}},
		{"tool":"mail_send","input":{"body":"fail"}},{"tool":"mail_send","input":{"body":"third"}}]}`)
	res := readCall("prepare-1", args)
	if res.PendingApproval == nil || res.PendingApproval.PlanID == "" {
		t.Fatalf("plan preparation = %+v", res)
	}
	var card proto.Interaction
	select {
	case card = <-hub.cards:
	case <-ctx.Done():
		t.Fatal("approval card was not published")
	}
	if card.ID != res.PendingApproval.ApprovalID.String() || !card.OutwardWrite ||
		card.DecisionClass != proto.DecisionOutward || !strings.Contains(card.Summary, `"third"`) || ext.writes.Load() != 0 {
		t.Fatalf("unexpected preview or early execution: %+v, writes=%d", card, ext.writes.Load())
	}
	if reply, err := s.SendParams(ctx, assistant.SendParams{MachineID: machine, SessionID: session, Human: true,
		Params: map[string]any{"text": "Yes", "client_msg_id": "approve-code-plan", "approval_reply_to": card.ID}}); err != nil || reply["owner_approval_handled"] != card.ID {
		t.Fatalf("owner decision = %+v, err=%v", reply, err)
	}
	book, _ := ownercard.NewActionBook(store)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		batch, found, err := book.Batch(ctx, string(res.PendingApproval.PlanID))
		if found && err == nil && batch.Items[0].Outcome == "done" && batch.Items[1].Outcome == "failed" && batch.Items[2].State == ownercard.ActionStopped {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("unexpected plan result: %+v, err=%v", batch.Items, err)
		}
	}
	statusArgs, _ := json.Marshal(map[string]string{"plan_id": string(res.PendingApproval.PlanID)})
	status := readCall("status-1", statusArgs)
	if status.IsError || !strings.Contains(status.Content[0].Text, `"outcome":"stopped"`) {
		t.Fatalf("status = %+v", status)
	}
	// The preparation's op_id may replay a receipt but cannot recreate the plan.
	_ = readCall("prepare-1", args)
	if ext.writes.Load() != 1 {
		t.Fatalf("plan wrote again: writes=%d", ext.writes.Load())
	}
	select {
	case card = <-hub.cards:
		t.Fatalf("plan published an additional approval: %s", card.ID)
	default:
	}
}

func TestCodeModeTaskUpdateFromAdvertisedCatalog(t *testing.T) {
	const machine, session = "server", "m1"
	store := newDurableBatchMemStore()
	if err := store.PutSetting(t.Context(), "assistant", json.RawMessage(`{
		"machine_id":"server","main":"m1","code_mode_level":"primary","sota_tool_surface":"compact",
		"owner_reply_approval":true,"owner_reply_approval_phrases":["Yes"]
	}`)); err != nil {
		t.Fatal(err)
	}
	hub := newFleetTestHub(false, assistant.Device{ID: machine, Name: "Computer", Online: true, Reachable: true})
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Devices: &fleetTestDevices{hub: hub}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	result, handled, err := s.NodeRequest(ctx, machine, assistantwire.NodeMCPTools,
		json.RawMessage(`{"assistant":true,"session_id":"m1","with_sota_surface":true,"with_sota_surface_scene":true}`))
	if err != nil || !handled {
		t.Fatalf("MCP discovery: handled=%t, err=%v", handled, err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var directory assistantwire.MCPToolsReply
	if err := json.Unmarshal(raw, &directory); err != nil {
		t.Fatal(err)
	}
	taskIndex := slices.IndexFunc(directory.Tools, func(tool proto.Tool) bool { return tool.Name == "task_update" })
	var todoGet, todoUpdate []proto.Tool
	for _, tool := range directory.Tools {
		switch tool.Name {
		case "todo_get":
			todoGet = append(todoGet, tool)
		case "todo_update":
			todoUpdate = append(todoUpdate, tool)
		}
	}
	if directory.CodeModeLevel != assistantwire.CodeModeLevelPrimary || !directory.SOTASurface || taskIndex < 0 ||
		len(todoGet) != 1 || len(todoUpdate) != 1 {
		t.Fatalf("unexpected directory: level=%q compact=%t task found=%t todo_get=%d todo_update=%d",
			directory.CodeModeLevel, directory.SOTASurface, taskIndex >= 0, len(todoGet), len(todoUpdate))
	}
	if !todoGet[0].DeferLoading || !todoUpdate[0].DeferLoading {
		t.Fatalf("todo_get and todo_update must stay deferred, got %+v / %+v", todoGet[0], todoUpdate[0])
	}
	for _, tool := range directory.Tools {
		if toolfold.LegacyTaskTool(tool.Name) && tool.Name != "todo_get" && tool.Name != "todo_update" {
			t.Fatalf("legacy task tool %q must be omitted from the compact catalog", tool.Name)
		}
	}
	if access := directory.Tools[taskIndex].Access; access != proto.ToolAccessWrite {
		t.Fatalf("task_update access = %q, want write", access)
	}
	if directory.CodeModeWriteTools == nil || !slices.Contains(*directory.CodeModeWriteTools, "task_update") {
		t.Fatalf("code_mode_write_tools = %#v, want task_update", directory.CodeModeWriteTools)
	}
	if directory.CodeModePlanTools == nil || !slices.Contains(*directory.CodeModePlanTools, "task_update") ||
		slices.Contains(*directory.CodeModePlanTools, "message_send") {
		t.Fatalf("code_mode_plan_tools = %#v, want task_update and no message_send", directory.CodeModePlanTools)
	}

	call := func(op, name string, args any, codeWrite bool) proto.ToolResult {
		t.Helper()
		params := map[string]any{"assistant": true, "session_id": session, "name": name, "args": args, "op_id": op}
		if codeWrite {
			params["code_write_hash"] = "1234567890abcdef"
		}
		body, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		res, handled, err := s.NodeRequest(ctx, machine, "mcp.call", body)
		if err != nil || !handled {
			t.Fatalf("MCP %s: handled=%t, err=%v", name, handled, err)
		}
		got := res.(proto.ToolResult)
		if got.IsError {
			t.Fatalf("MCP %s failed: %+v", name, got)
		}
		return got
	}
	create := func(op, title string) assistantwire.TaskID {
		t.Helper()
		got := call(op, "task_create", map[string]string{"title": title}, false)
		var reply assistantwire.TaskWriteReply
		if err := json.Unmarshal([]byte(got.Content[0].Text), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Task.ID
	}
	checkNotes := func(op string, id assistantwire.TaskID, want string) {
		t.Helper()
		got := call(op, "task_get", map[string]string{"id": id.String(), "view": "full"}, false)
		var reply assistantwire.TaskWriteReply
		if err := json.Unmarshal([]byte(got.Content[0].Text), &reply); err != nil || reply.Task.Notes != want {
			t.Fatalf("task %s notes = %q, want %q, err=%v", id, reply.Task.Notes, want, err)
		}
	}
	first, second := create("create-first", "Release checklist"), create("create-second", "Review changes")
	call("single-write", "task_update", map[string]string{"id": first.String(), "notes": "single write"}, true)
	checkNotes("read-single", first, "single write")
	items := []map[string]any{
		{"tool": "task_update", "input": map[string]string{"id": first.String(), "notes": "approved plan"}},
		{"tool": "task_update", "input": map[string]string{"id": second.String(), "notes": "older plan"}},
	}
	res := call("task-plan", "owner_action_prepare", map[string]any{"items": items}, true)
	if res.PendingApproval == nil || res.PendingApproval.PlanID == "" {
		t.Fatalf("task plan receipt = %+v", res)
	}
	var card proto.Interaction
	select {
	case card = <-hub.cards:
	case <-ctx.Done():
		t.Fatal("task plan card was not published")
	}
	if card.ID != res.PendingApproval.ApprovalID.String() || card.OutwardWrite ||
		card.DecisionClass != proto.DecisionDirection || !strings.Contains(card.Summary, "approved plan") || !strings.Contains(card.Summary, "older plan") {
		t.Fatalf("unexpected task plan card: %+v", card)
	}
	checkNotes("read-before-approval", first, "single write")
	call("newer-edit", "task_update", map[string]string{"id": second.String(), "notes": "newer edit"}, false)
	if reply, err := s.SendParams(ctx, assistant.SendParams{MachineID: machine, SessionID: session, Human: true,
		Params: map[string]any{"text": "Yes", "client_msg_id": "approve-task-plan", "approval_reply_to": card.ID}}); err != nil || reply["owner_approval_handled"] != card.ID {
		t.Fatalf("owner decision = %+v, err=%v", reply, err)
	}
	book, _ := ownercard.NewActionBook(store)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		batch, found, err := book.Batch(ctx, string(res.PendingApproval.PlanID))
		if err != nil || !found {
			t.Fatalf("read task plan: found=%t err=%v", found, err)
		}
		if batch.FailedItem != "" {
			if batch.Items[0].Outcome != "done" || batch.FailedItem != batch.Items[1].ID {
				t.Fatalf("task plan did not stop at the stale edit: %+v", batch.Items)
			}
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("task plan did not settle: %+v", batch.Items)
		}
	}
	checkNotes("read-approved", first, "approved plan")
	checkNotes("read-newer", second, "newer edit")
	select {
	case extra := <-hub.cards:
		t.Fatalf("task plan published a second approval card: %s", extra.ID)
	default:
	}
}
