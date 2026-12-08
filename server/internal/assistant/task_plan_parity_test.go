//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type jsonSchemaNode struct {
	Type       any                       `json:"type"`
	Const      any                       `json:"const"`
	Enum       []string                  `json:"enum"`
	Required   []string                  `json:"required"`
	Properties map[string]jsonSchemaNode `json:"properties"`
	Items      *jsonSchemaNode           `json:"items"`
	OneOf      []jsonSchemaNode          `json:"oneOf"`
}

// collectJSONStructFields returns every JSON field name accepted when unmarshaling into t,
// flattening anonymous embedded structs with the same shallow-field precedence as encoding/json.
func collectJSONStructFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	var walk func(rt reflect.Type)
	walk = func(rt reflect.Type) {
		for rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct {
			return
		}
		for i := range rt.NumField() {
			f := rt.Field(i)
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if f.Anonymous && name == "" {
				walk(f.Type)
				continue
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			out[name] = true
		}
	}
	walk(t)
	return out
}

func TestTaskPlanSchemaStructAndDocParity(t *testing.T) {
	tool := prompts.Tool("task_plan")
	var schema jsonSchemaNode
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("unmarshal task_plan schema: %v", err)
	}

	docPath := filepath.Join("..", "assistantskills", "builtin", "persona-work", "references", "task-plan.md")
	docBytes, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	doc := string(docBytes)

	// 1. Top-level properties match taskPlanFrom (tasks, supervisor) + agentwait.WaitDuration (wait_seconds).
	wantTopLevel := []string{"supervisor", "tasks", "wait_seconds"}
	var gotTopLevel []string
	for k := range schema.Properties {
		gotTopLevel = append(gotTopLevel, k)
	}
	slices.Sort(gotTopLevel)
	if !slices.Equal(gotTopLevel, wantTopLevel) {
		t.Fatalf("task_plan top-level schema properties = %v, want %v", gotTopLevel, wantTopLevel)
	}
	for _, field := range wantTopLevel {
		if !strings.Contains(doc, field) {
			t.Errorf("task-plan.md missing top-level argument %q", field)
		}
	}

	// 2. Reflect over planTaskIn (which embeds PlanTask and taskContractInput) and classify every JSON field.
	structFields := collectJSONStructFields(reflect.TypeFor[planTaskIn]())
	if schema.Properties["tasks"].Items == nil {
		t.Fatal("task_plan schema missing tasks.items")
	}
	taskSchemaProps := schema.Properties["tasks"].Items.Properties

	// Hub-owned fields on PlanTask that taskPlanFrom always clears or sets itself; never caller schema fields.
	hubOwnedPlanTaskFields := map[string]bool{
		"attach_from":            true,
		"backend_start_digest":   true,
		"brief":                  true,
		"caller_permission":      true,
		"close_tab_on_accept":    true,
		"confirm_outbound":       true,
		"covered_by":             true,
		"dispatch":               true,
		"due_source":             true,
		"error":                  true,
		"error_args":             true,
		"error_code":             true,
		"estimate_calibration":   true,
		"estimate_evidence":      true,
		"estimate_source":        true,
		"handoff_id":             true,
		"handoff_operation_id":   true,
		"inbox_candidates":       true,
		"inbox_handoff":          true,
		"inbox_match":            true,
		"inbox_match_text":       true,
		"inbox_notice":           true,
		"inbox_opt_out":          true,
		"launcher_default_model": true,
		"memory_topic":           true,
		"mentioned":              true,
		"owner_started":          true,
		"parent":                 true,
		"placement":              true,
		"prerequisites":          true,
		"queue":                  true,
		"readonly_scope_change":  true,
		"repo":                   true,
		"request_gate":           true,
		"reserved_todo_id":       true,
		"resolved":               true,
		"retry_from_agent":       true,
		"retry_from_allow_all":   true,
		"retry_with":             true,
		"reroute":                true,
		"reuse_todo":             true,
		"schedule":               true,
		"schedule_basis":         true,
		"schedule_title":         true,
		"skipped":                true,
		"start":                  true,
		"start_op_id":            true,
		"start_permission":       true,
		"supervisor":             true, // populated from top-level task_plan.supervisor
		"terminal_authorized":    true,
		"terminal_cleanup":       true,
		"terminal_target":        true,
		"wait_input_id":          true,
		"workspace_error":        true,
		"workspace_inferred":     true,
		"workspace_resolved":     true,
		"write_scope":            true,
	}

	// Non-schema caller/stored fields intentionally excluded from the default MCP prompt schema:
	// - blocked_by_pr, changed_files, force_parallel, write_prefixes: gated behind todos_v2
	// - force_machine, force_reason: audited blocked-verdict override (plan edits / explicit override)
	// - unlock_contracts, unlock_stage: historical saved-plan context
	nonSchemaPlanTaskFields := map[string]bool{
		"blocked_by_pr":    true,
		"changed_files":    true,
		"force_machine":    true,
		"force_parallel":   true,
		"force_reason":     true,
		"unlock_contracts": true,
		"unlock_stage":     true,
		"write_prefixes":   true,
	}

	// Every field on planTaskIn must be in exactly one bucket.
	for field := range structFields {
		_, inSchema := taskSchemaProps[field]
		inHub := hubOwnedPlanTaskFields[field]
		inNonSchema := nonSchemaPlanTaskFields[field]
		count := 0
		if inSchema {
			count++
		}
		if inHub {
			count++
		}
		if inNonSchema {
			count++
		}
		if count == 0 {
			t.Errorf("planTaskIn JSON field %q is missing from task_plan.md schema and not classified in hubOwned/nonSchema allowlists", field)
		}
		if count > 1 {
			t.Errorf("planTaskIn JSON field %q appears in multiple classifications (schema=%v hubOwned=%v nonSchema=%v)", field, inSchema, inHub, inNonSchema)
		}
	}

	// No stale allowlist entries.
	for field := range hubOwnedPlanTaskFields {
		if !structFields[field] {
			t.Errorf("stale hubOwnedPlanTaskFields entry %q does not exist on planTaskIn", field)
		}
	}
	for field := range nonSchemaPlanTaskFields {
		if !structFields[field] {
			t.Errorf("stale nonSchemaPlanTaskFields entry %q does not exist on planTaskIn", field)
		}
	}

	docMentionsField := func(name string) bool {
		return strings.Contains(doc, "`"+name+"`") || strings.Contains(doc, "`"+name+":")
	}

	// Every property in task_plan.md schema must exist on planTaskIn AND be documented in task-plan.md.
	for prop := range taskSchemaProps {
		if !structFields[prop] {
			t.Errorf("task_plan.md schema property %q does not exist on planTaskIn", prop)
		}
		if !docMentionsField(prop) {
			t.Errorf("task_plan.md schema property %q is not documented in %s", prop, docPath)
		}
	}

	// 3. Nested struct field parity.
	assertSubStructParity := func(name string, rt reflect.Type, props map[string]jsonSchemaNode) {
		t.Helper()
		want := collectJSONStructFields(rt)
		for f := range want {
			if _, ok := props[f]; !ok {
				t.Errorf("%s Go field %q missing from task_plan.md schema", name, f)
			}
		}
		for p := range props {
			if !want[p] {
				t.Errorf("%s schema field %q missing from Go struct", name, p)
			}
		}
	}
	assertSubStructParity("placement_constraints", reflect.TypeFor[assistantwire.PlacementConstraints](), taskSchemaProps["placement_constraints"].Properties)
	for sub := range taskSchemaProps["placement_constraints"].Properties {
		if !strings.Contains(doc, "`"+sub+"`") {
			t.Errorf("placement_constraints.%s is not documented in %s", sub, docPath)
		}
	}
	if taskSchemaProps["distinct_from"].Items == nil {
		t.Fatal("task_plan.md distinct_from missing items")
	}
	assertSubStructParity("distinct_from", reflect.TypeFor[TaskDistinctFrom](), taskSchemaProps["distinct_from"].Items.Properties)

	// 4. Enum parity against Go validators and authoritative constants.
	assertEnumEqual := func(field string, got, want []string) {
		t.Helper()
		g, w := slices.Clone(got), slices.Clone(want)
		slices.Sort(g)
		slices.Sort(w)
		if !slices.Equal(g, w) {
			t.Errorf("task_plan.md enum %s = %v, want %v", field, got, want)
		}
	}
	assertEnumEqual("machine_policy", taskSchemaProps["machine_policy"].Enum, []string{machineFixed, machineFlexible})
	for _, v := range taskSchemaProps["machine_policy"].Enum {
		pt := PlanTask{MachinePolicy: v}
		if err := pt.normalizeMachinePolicy(); err != nil {
			t.Errorf("machine_policy schema value %q rejected by Go: %v", v, err)
		}
	}

	assertEnumEqual("placement_constraints.os", taskSchemaProps["placement_constraints"].Properties["os"].Enum, []string{"linux", "darwin", "windows"})
	assertEnumEqual("placement_constraints.workload", taskSchemaProps["placement_constraints"].Properties["workload"].Enum, []string{"light", "standard", "heavy"})

	assertEnumEqual("capability", taskSchemaProps["capability"].Enum, []string{"readonly", "plan", "workspace", "full"})
	for _, v := range taskSchemaProps["capability"].Enum {
		if !isValidTaskPlanCapability(v) {
			t.Errorf("capability schema value %q rejected by launch.ParseCapability", v)
		}
	}

	assertEnumEqual("permission", taskSchemaProps["permission"].Enum, proto.PermissionModes)

	assertEnumEqual("role", taskSchemaProps["role"].Enum, []string{"worker", "leader"})
	for _, v := range taskSchemaProps["role"].Enum {
		pt := PlanTask{Role: v}
		if err := pt.checkRole(false); err != nil {
			t.Errorf("role schema value %q rejected by Go: %v", v, err)
		}
	}

	assertEnumEqual("agy_mode", taskSchemaProps["agy_mode"].Enum, []string{agentprompt.AgyModeBoost, agentprompt.AgyModeGoal, agentprompt.AgyModeTeamwork})
	for _, v := range taskSchemaProps["agy_mode"].Enum {
		if !agentprompt.ValidAgyMode(v) {
			t.Errorf("agy_mode schema value %q rejected by agentprompt.ValidAgyMode", v)
		}
	}

	assertEnumEqual("work_mode", taskSchemaProps["work_mode"].Enum, []string{
		string(assistantwire.WorkModeExecute),
		string(assistantwire.WorkModeResearch),
		string(assistantwire.WorkModeCoordinate),
	})
	for _, v := range taskSchemaProps["work_mode"].Enum {
		if !assistantwire.WorkMode(v).Valid() {
			t.Errorf("work_mode schema value %q rejected by Go", v)
		}
	}

	assertEnumEqual("completion_mode", taskSchemaProps["completion_mode"].Enum, []string{
		string(assistantwire.CompletionModeInherit),
		string(assistantwire.CompletionModeDraft),
		string(assistantwire.CompletionModeReady),
		string(assistantwire.CompletionModeLanded),
		string(assistantwire.CompletionModeVerified),
	})
	for _, v := range taskSchemaProps["completion_mode"].Enum {
		if !assistantwire.CompletionMode(v).Valid() {
			t.Errorf("completion_mode schema value %q rejected by Go", v)
		}
	}

	assertEnumEqual("owner_step", taskSchemaProps["owner_step"].Enum, []string{ownerStepMoney, ownerStepOutward, ownerStepIrreversible})
	for _, v := range taskSchemaProps["owner_step"].Enum {
		if !validOwnerStep(v) {
			t.Errorf("owner_step schema value %q rejected by validOwnerStep", v)
		}
	}

	assertEnumEqual("audience", taskSchemaProps["audience"].Enum, []string{"human", "autonomous"})
	for _, v := range taskSchemaProps["audience"].Enum {
		if _, err := todoAudience(v); err != nil {
			t.Errorf("audience schema value %q rejected by todoAudience: %v", v, err)
		}
	}

	assertEnumEqual("speed", taskSchemaProps["speed"].Enum, proto.Speeds)
	for _, v := range taskSchemaProps["speed"].Enum {
		if !proto.ValidSpeed(v) {
			t.Errorf("speed schema value %q rejected by proto.ValidSpeed", v)
		}
	}

	// 5. TaskWorkspace accepted forms parity between tasks_workspace.go, task_plan.md workspace.oneOf, and task-plan.md.
	wsSchema := taskSchemaProps["workspace"]
	if len(wsSchema.OneOf) == 0 {
		t.Fatal("task_plan.md workspace missing oneOf variants")
	}
	var stringModes []string
	objectVariants := map[string]jsonSchemaNode{}
	for _, alt := range wsSchema.OneOf {
		if alt.Type == "string" {
			stringModes = append(stringModes, alt.Enum...)
			continue
		}
		if alt.Type == "object" && len(alt.Required) == 1 {
			objectVariants[alt.Required[0]] = alt
		}
	}
	assertEnumEqual("workspace string modes", stringModes, []string{workspaceNew, workspaceNone, workspaceScratch})

	wantObjectVariants := []string{workspaceNone, workspaceScratch, workspaceBackend, workspaceContainer, workspaceExisting, workspaceNew}
	for _, key := range wantObjectVariants {
		alt, ok := objectVariants[key]
		if !ok {
			t.Errorf("workspace.oneOf missing object variant for %q", key)
			continue
		}
		switch key {
		case workspaceNone, workspaceScratch:
			if alt.Properties[key].Const != true {
				t.Errorf("workspace.oneOf %q shorthand must require const:true, got %+v", key, alt.Properties[key])
			}
		case workspaceBackend:
			assertSubStructParity("workspace.backend", reflect.TypeFor[BackendWorkspaceSelection](), alt.Properties[key].Properties)
		case workspaceContainer:
			assertSubStructParity("workspace.container", reflect.TypeFor[ContainerWorkspaceSelection](), alt.Properties[key].Properties)
		}
	}

	// Every accepted workspace JSON form must unmarshal cleanly via TaskWorkspace.UnmarshalJSON.
	acceptedSamples := []struct {
		raw      string
		wantMode string
		docToken string
	}{
		{`"new"`, workspaceNew, `"new"`},
		{`"none"`, workspaceNone, `"none"`},
		{`"scratch"`, workspaceScratch, `"scratch"`},
		{`{"none": true}`, workspaceNone, `{"none": true}`},
		{`{"scratch": true}`, workspaceScratch, `{"scratch": true}`},
		{`{"new": {"branch": "task/example"}}`, workspaceNew, `{"new": {"branch": "task/example"}}`},
		{`{"existing": "/path/to/checkout", "queue": false}`, workspaceExisting, `{"existing": "/path/to/checkout", "queue": false}`},
		{`{"backend": {"operation_id": "op-example"}}`, workspaceBackend, `{"backend": {"operation_id": "op-example"}}`},
		{`{"container": {"selected_repo_ids": ["repo-example"]}}`, workspaceContainer, `{"container": {"selected_repo_ids": ["repo-example"]}}`},
	}
	for _, tc := range acceptedSamples {
		var ws TaskWorkspace
		if err := json.Unmarshal([]byte(tc.raw), &ws); err != nil {
			t.Errorf("TaskWorkspace rejected sample %s: %v", tc.raw, err)
			continue
		}
		if ws.Mode != tc.wantMode {
			t.Errorf("TaskWorkspace(%s).Mode = %q, want %q", tc.raw, ws.Mode, tc.wantMode)
		}
		if !strings.Contains(doc, tc.docToken) {
			t.Errorf("task-plan.md missing workspace form %s", tc.docToken)
		}
	}
}
