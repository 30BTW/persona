package prompts

import "testing"

// The note a task's agent gets for a new comment on its GitHub thread (#7346).
func TestInboxToAgentGolden(t *testing.T) {
	assertGoldenFile(t, "../assistant/testdata/prompts/inbox_to_agent.golden",
		RenderInboxToAgent(InboxToAgent{Sender: "maintainer",
			Preview: "Please merge current main into this branch", URL: "https://github.com/example/repo/pull/12", Count: 2}))
}
