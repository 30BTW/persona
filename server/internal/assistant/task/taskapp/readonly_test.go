package taskapp

import (
	"strings"
	"testing"
)

func TestReadonlyReuseNeedsExplicitScopeChange(t *testing.T) {
	writable := "acceptEdits"
	for _, tc := range []struct {
		name, why, capability string
		mode                  *string
		approval              bool
	}{
		{name: "omitted readonly and permission", why: "continue the work"},
		{name: "reuse without continuation", mode: &writable},
		{name: "generated continuation reason", why: "continuation", mode: &writable},
		{name: "explicit continuation", why: "implement the diagnosed fix", mode: &writable, approval: true},
		{name: "explicit capability", why: "implement the diagnosed fix", capability: "workspace", approval: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval, err := CheckReadonlyReuse("todo_example", tc.why, tc.mode, tc.capability)
			if approval != tc.approval || tc.approval && err != nil || !tc.approval && (err == nil || !strings.Contains(err.Error(), "todo_example")) {
				t.Fatalf("approval = %v, error = %v", approval, err)
			}
		})
	}
}

func TestPersistedReadonlyTaskModes(t *testing.T) {
	if !IsReadonlyTask(true, "bypassPermissions", "") || !IsReadonlyTask(false, "plan", "") || !IsReadonlyTask(false, "", "readonly") ||
		IsReadonlyTask(false, "default", "workspace") {
		t.Fatal("persisted read-only task markers were interpreted incorrectly")
	}
}

func TestReadonlyPermissionKeepsExplicitPlan(t *testing.T) {
	plan, defaultMode := "plan", "default"
	if ReadonlyPermission(true, &plan) != "plan" || ReadonlyPermission(true, &defaultMode) != "default" ||
		ReadonlyPermission(true, nil) != "default" || ReadonlyPermission(false, nil) != "plan" {
		t.Fatal("read-only permission did not retain the requested sandbox")
	}
}
