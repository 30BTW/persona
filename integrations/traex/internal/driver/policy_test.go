package driver

import (
	"testing"
)

func TestPolicyForModePlanIsReadOnly(t *testing.T) {
	for _, mode := range []string{"plan", "read-only", "readonly"} {
		spec := policyForMode(mode)
		if spec.sandbox == nil || spec.sandbox.Type != "readOnly" {
			t.Fatalf("%s: sandbox = %+v, want readOnly", mode, spec.sandbox)
		}
		if spec.approval != "never" {
			t.Fatalf("%s: approval = %q, want never", mode, spec.approval)
		}
		if spec.sandbox.NetworkAccess == nil || !*spec.sandbox.NetworkAccess {
			t.Fatalf("%s: readOnly should keep network access true", mode)
		}
	}
}

func TestPolicyForModeAllModes(t *testing.T) {
	cases := []struct {
		mode       string
		approval   string
		sandboxTyp string
	}{
		{"auto", "on-request", "workspaceWrite"},
		{"bypassPermissions", "never", "dangerFullAccess"},
		{"bypass", "never", "dangerFullAccess"},
		{"default", "untrusted", "workspaceWrite"},
		{"acceptEdits", "untrusted", "workspaceWrite"},
		{"", "untrusted", "workspaceWrite"},
		{"unknown-future-mode", "untrusted", "workspaceWrite"},
	}
	for _, tc := range cases {
		spec := policyForMode(tc.mode)
		if spec.approval != tc.approval {
			t.Errorf("mode %q approval = %q want %q", tc.mode, spec.approval, tc.approval)
		}
		if spec.sandbox == nil || spec.sandbox.Type != tc.sandboxTyp {
			t.Errorf("mode %q sandbox = %+v want %q", tc.mode, spec.sandbox, tc.sandboxTyp)
		}
	}
}

func TestPolicySandboxWireShape(t *testing.T) {
	// The wire type must be the camelCase app-server vocabulary pinned by the
	// SDK params tests, not the kebab rollout spelling.
	spec := policyForMode("plan")
	if spec.sandbox == nil {
		t.Fatal("plan must carry a sandbox policy")
	}
	if spec.sandbox.Type != "readOnly" {
		t.Fatalf("sandbox type = %q, want readOnly", spec.sandbox.Type)
	}
}
