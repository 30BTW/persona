package hooks

// hookEnvelope wraps a permission decision in the hookSpecificOutput envelope.
type hookEnvelope struct {
	HookSpecificOutput hookSpecificOutput `json:"hookSpecificOutput"`
}

type hookSpecificOutput struct {
	HookEventName string `json:"hookEventName"`
	Decision      any    `json:"decision"`
}

type denyDecision struct {
	Behavior string `json:"behavior"`
	Message  string `json:"message"`
}

type allowDecision struct {
	Behavior string `json:"behavior"`
}

type sessionPermissionRule struct {
	ToolName string `json:"toolName"`
}

type sessionPermissionUpdate struct {
	Type        string                  `json:"type"`
	Rules       []sessionPermissionRule `json:"rules"`
	Behavior    string                  `json:"behavior"`
	Destination string                  `json:"destination"`
}

type sessionAllowDecision struct {
	Behavior           string                    `json:"behavior"`
	UpdatedPermissions []sessionPermissionUpdate `json:"updatedPermissions"`
}

// PermissionOutput puts a hooks.PermissionDecision on the wire, its error as it came. A call left to the terminal
// has a nil output.
func PermissionOutput(d PermissionDecision, err error) (any, error) {
	var p permissionPrinter
	d.Accept(&p)
	return p.out, err
}

type permissionPrinter struct{ out any }

func (p *permissionPrinter) VisitDeny(message string) {
	p.out = hookEnvelope{HookSpecificOutput: hookSpecificOutput{
		HookEventName: "PermissionRequest",
		Decision:      denyDecision{Behavior: "deny", Message: message},
	}}
}

// An approval omits updatedInput: echoing the unmodified tool_input back causes Claude Code 2.1.353+ to re-run its
// safety checks on a supposedly rewritten input and reject safetyCheck/dangerousRemoval calls. Without it Claude Code
// honors the approval directly, and executes a folded call's original outer envelope untouched (#43204).
func (p *permissionPrinter) VisitAllow() {
	p.out = hookEnvelope{HookSpecificOutput: hookSpecificOutput{
		HookEventName: "PermissionRequest",
		Decision:      allowDecision{Behavior: "allow"},
	}}
}
func (p *permissionPrinter) VisitAllowForSession(tool string) {
	p.out = hookEnvelope{HookSpecificOutput: hookSpecificOutput{
		HookEventName: "PermissionRequest",
		Decision: sessionAllowDecision{
			Behavior: "allow",
			UpdatedPermissions: []sessionPermissionUpdate{{
				Type: "addRules",
				Rules: []sessionPermissionRule{{
					ToolName: tool,
				}},
				Behavior:    "allow",
				Destination: "session",
			}},
		},
	}}
}
