package integration_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestParkedCoveredByCommitsLedgerAndEdgeTogether verifies the non-closing parked verdict writes its review ledger
// and the covered_by edge through the same guarded write (the edge is present immediately after the call).
func TestParkedCoveredByCommitsLedgerAndEdgeTogether(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.setPolicy("autonomous")
	now := time.Now().UTC().Truncate(time.Second)

	// Feature gate for covered_by.
	if err := fx.store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "conv1", "tasks_kernel": true,
		"covered_by_task": true,
	}); err != nil {
		t.Fatal(err)
	}

	fx.seedTodo(db.TodoRow{ID: "todo_src", Title: "Source task", Origin: "conv1", CreatedAt: now, UpdatedAt: now},
		&db.TodoSupervisionRow{TodoID: "todo_src", Supervisor: "conv1", State: "pending_review", Reviews: nil, UpdatedAt: now})
	fx.seedTodo(db.TodoRow{ID: "todo_tgt", Title: "Carry the work", Origin: "conv1", CreatedAt: now, UpdatedAt: now}, nil)
	if _, err := fx.store.LinkTodoAgentWithSource(t.Context(), "todo_tgt", "box", "worker-b", "Worker", "/code/app", "codex", "", "manual", "", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	fx.hub.setSessions("box", proto.Session{SessionID: "worker-b", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle, UpdatedAt: now})

	res := fx.tool("conv1", "task_review", map[string]any{
		"todo_id":            "todo_src",
		"verdict":            "parked",
		"reason":             "waiting on carrier",
		"covered_by_todo_id": "todo_tgt",
	})
	if res.IsError {
		t.Fatalf("parked + covered_by should commit atomically: %s", toolResultText(res))
	}
	// The Service read model holds the edge written in the same guarded ledger update.
	code, body := resumeHTTPJSON(t, fx.s, "GET", "/api/v1/todos", nil)
	if code != 200 {
		t.Fatalf("GET todos = %d", code)
	}
	if !bytes.Contains(body, []byte(`"covered_by":"todo_tgt"`)) {
		t.Fatalf("covered_by edge missing from read model: %s", body)
	}
	sups, err := fx.store.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var state string
	for _, sup := range sups {
		if sup.TodoID == "todo_src" {
			state = sup.State
		}
	}
	if state != "parked" {
		t.Fatalf("parked ledger not committed: state=%q", state)
	}
}
