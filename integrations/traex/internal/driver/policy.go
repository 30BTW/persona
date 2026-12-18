package driver

import (
	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// policySpec is the canonical Persona mode -> Codex-family app-server policy
// mapping. It mirrors server/internal/node/codex_capability.go so the TRAE
// driver enforces the same sandbox/approval semantics as the core Codex node.
type policySpec struct {
	approval string
	sandbox  *appserver.SandboxPolicy
}

// boolPtr is a local helper for the optional networkAccess wire field.
func boolPtr(v bool) *bool { return &v }

// policyForMode resolves a Persona permission mode (or its legacy aliases) to
// the thread/turn approval policy and sandbox policy. The zero value and the
// legacy default/acceptEdits modes keep the historical untrusted workspace-write
// semantics; plan is strictly read-only and bypassPermissions is full access.
func policyForMode(mode string) policySpec {
	switch mode {
	case "plan", "read-only", "readonly":
		// Read-only turns must carry the readOnly sandbox on BOTH thread/start
		// and turn/start. Approval is never needed because writes are denied by
		// the sandbox itself; approvalPolicy "on-request" alone would still
		// permit writes and must not be used for plan.
		return policySpec{
			approval: "never",
			sandbox:  &appserver.SandboxPolicy{Type: "readOnly", NetworkAccess: boolPtr(true)},
		}
	case "auto":
		return policySpec{
			approval: "on-request",
			sandbox:  &appserver.SandboxPolicy{Type: "workspaceWrite", NetworkAccess: boolPtr(false)},
		}
	case "bypassPermissions", "bypass":
		return policySpec{
			approval: "never",
			sandbox:  &appserver.SandboxPolicy{Type: "dangerFullAccess"},
		}
	default:
		// default / acceptEdits / "" preserve the legacy network-open
		// workspace-write behaviour.
		return policySpec{
			approval: "untrusted",
			sandbox:  &appserver.SandboxPolicy{Type: "workspaceWrite", NetworkAccess: boolPtr(true)},
		}
	}
}

// modeString normalizes a wire permission mode to its canonical Persona value.
func modeString(mode string) string {
	return string(runtimesdk.ParseDriverPermissionMode(mode))
}
