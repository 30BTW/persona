package prompts

import (
	"strings"
	"testing"
)

func TestWorkGuideStaticInstructions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		md    string
		guide bool
		space bool
	}{
		{"guided", RenderAssistantClaudeMD(AssistantClaudeMD{WorkGuide: true}), true, false},
		{"model-led", RenderAssistantClaudeMD(AssistantClaudeMD{WorkGuide: true, ModelLed: true}), true, false},
		{"space", RenderAssistantSpaceClaudeMD(AssistantSpaceClaudeMD{WorkGuide: true}), true, true},
		{"full", RenderAssistantClaudeMD(AssistantClaudeMD{FullViewGuide: true}), false, false},
		{"space-without-guide", RenderAssistantSpaceClaudeMD(AssistantSpaceClaudeMD{}), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readGuidance := "use the snapshot or eager read tools directly"
			if tc.space {
				readGuidance = "call the read tools directly"
				if strings.Contains(tc.md, "use the snapshot") {
					t.Error("space instructions claim Agents or computers are in the snapshot")
				}
			}
			for _, want := range []string{
				"task and to-do lists or details", "Agent status or transcripts", "computer availability",
				readGuidance,
				"Never use `agent_send` for status", "Reuse the live Agent with `agent_send`",
				"Require owner confirmation before outward or production writes, deletion, or spending",
			} {
				if !strings.Contains(tc.md, want) {
					t.Errorf("static instructions lack %q", want)
				}
			}
			if !tc.guide {
				if strings.Contains(tc.md, "persona-work") {
					t.Error("full instructions mention the unavailable skill")
				}
				return
			}
			for _, want := range []string{
				"Skip `persona-work` for these reads", "before delegation (`task_plan`), recording a review (`task_review`)",
				"repository bindings or issue/PR links", "organizing conversations", "multi-step to-do edits", "granted scheduled round",
			} {
				if !strings.Contains(tc.md, want) {
					t.Errorf("skill trigger lacks %q", want)
				}
			}
		})
	}
}
