package ownercard

import (
	"encoding/json"
	"testing"
)

func TestOwnerActionCanonicalPayload(t *testing.T) {
	a, err := CanonicalAction(json.RawMessage(` {"subject":"hello","to":[{"email":"a@example.test"}],"n":1} `))
	if err != nil {
		t.Fatal(err)
	}
	b, err := CanonicalAction(json.RawMessage(`{"n":1,"to":[{"email":"a@example.test"}],"subject":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("equivalent objects must have one canonical form:\n%s\n%s", a, b)
	}
	changed, err := CanonicalAction(json.RawMessage(`{"n":1,"to":[{"email":"b@example.test"}],"subject":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) == string(changed) {
		t.Fatal("a changed recipient must change the canonical payload")
	}
	if _, err := CanonicalAction(json.RawMessage(`{"to":"a@example.test","to":"b@example.test"}`)); err == nil {
		t.Fatal("duplicate object keys are ambiguous and must be rejected")
	}
}

func TestTaskUpdatePlanValidationAndAliases(t *testing.T) {
	if !IsTodoUpdateTool(TaskUpdateTool) || !IsTodoUpdateTool(LegacyTodoUpdateTool) || IsTodoUpdateTool("todo_create") {
		t.Fatal("task_update alias set is incorrect")
	}
	for _, tc := range []struct {
		tool, input, want string
	}{
		{TaskUpdateTool, `{"id":"task_1","notes":"ready","quiet":false}`, "task_1"},
		{TaskUpdateTool, `{"todo_id":"task_1","waiting_on":""}`, "task_1"},
		{TaskUpdateTool, `{"id":"task_1"}`, ""},
		{TaskUpdateTool, `{"id":"task_1","priority":"normal"}`, ""},
		{LegacyTodoUpdateTool, `{"id":"task_1","priority":"normal"}`, "task_1"},
	} {
		id, err := ValidateTaskEditPlan(tc.tool, json.RawMessage(tc.input))
		if id != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("ValidateTaskEditPlan(%q, %s) = %q, %v", tc.tool, tc.input, id, err)
		}
	}
}
