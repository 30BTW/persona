package prompts

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// RenderCodeModeGuidance is the short selection rule shared by discovery and
// the conversation's runtime instructions, including resumed turns.
func RenderCodeModeGuidance() string {
	return render("assistant/code_mode_guidance", nil)
}

// WithCodeModeGuidance appends the shared rule to an existing policy.
func WithCodeModeGuidance(policy string) string {
	if policy == "" {
		return RenderCodeModeGuidance()
	}
	return strings.Join([]string{policy, RenderCodeModeGuidance()}, "\n\n")
}

// SplitCodeModeGuidance lets the runtime revise or shorten its supervision
// policy independently of the Code Mode guidance.
func SplitCodeModeGuidance(policy string) (base string, enabled bool) {
	guidance := RenderCodeModeGuidance()
	if policy == guidance {
		return "", true
	}
	return strings.CutSuffix(policy, "\n\n"+guidance)
}

// SameRoleCodeModeRevision recognizes a change to Code Mode alone, including
// ordinary conversations without any supervision role.
func SameRoleCodeModeRevision(before, after string) bool {
	oldPolicy, oldEnabled := SplitCodeModeGuidance(before)
	newPolicy, newEnabled := SplitCodeModeGuidance(after)
	return oldPolicy == newPolicy && oldEnabled != newEnabled
}

// SameRolePolicyRevision recognizes policy text revisions that can wait until
// the current turn settles, including Code Mode changes on ordinary chats.
func SameRolePolicyRevision(before, after string, beforeRole, afterRole assistantwire.SupervisionRole) bool {
	return before != after && beforeRole == afterRole &&
		(beforeRole != assistantwire.SupervisionRoleNone || SameRoleCodeModeRevision(before, after))
}
