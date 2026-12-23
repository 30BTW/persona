package prompts

import "strings"

// RouterSystemPrompt holds the optional session-scoped custom instructions for an independent router session.
type RouterSystemPrompt struct {
	Instructions string
}

// RenderRouterSafetyBoundaryHeader renders the non-override safety boundary header for router custom prompts.
func RenderRouterSafetyBoundaryHeader() string {
	return render("assistant/router_system_prompt", RouterSystemPrompt{})
}

// RenderRouterSystemPrompt frames a router session's optional custom instructions under the non-override
// safety boundary header. Empty or whitespace-only instructions return "".
func RenderRouterSystemPrompt(p RouterSystemPrompt) string {
	trimmed := strings.TrimSpace(p.Instructions)
	if trimmed == "" {
		return ""
	}
	return render("assistant/router_system_prompt", RouterSystemPrompt{Instructions: trimmed})
}
