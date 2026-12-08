package prompts

import "strings"

const (
	// SupervisionPolicyVersion identifies the current rendered supervision instruction template version.
	SupervisionPolicyVersion = "v2"
	supervisionPolicyPrefix  = "<!-- persona-supervision-policy: "
	supervisionPolicySuffix  = " -->"
)

// ParseSupervisionPolicyVersion extracts the embedded template version marker from a rendered supervision policy.
func ParseSupervisionPolicyVersion(policy string) (string, bool) {
	first, _, _ := strings.Cut(policy, "\n")
	first = strings.TrimSpace(first)
	rest, ok := strings.CutPrefix(first, supervisionPolicyPrefix)
	if !ok {
		return "", false
	}
	ver, ok := strings.CutSuffix(rest, supervisionPolicySuffix)
	if !ok {
		return "", false
	}
	ver = strings.TrimSpace(ver)
	return ver, ver != ""
}

// SupervisionParts are the role-specific sections a conversation's supervision policy carries beside the common
// policy. The assistant fills them from the conversation's role (internal/assistant/supervisionrole).
type SupervisionParts struct {
	Main             bool
	Leader           bool
	Background       bool
	StartRemedies    bool
	ModelLed         bool
	Autonomous       bool
	TasksKernel      bool
	LeaderAcceptance string
}

type supervisionInstructionData struct {
	Main             bool
	Leader           bool
	Background       bool
	StartRemedies    bool
	TasksKernel      bool
	LeaderAcceptance string
}

// RenderSupervisionInstructions returns the full policy union for its golden and size budget.
// Conversations use RenderSupervisionInstructionsFor instead.
func RenderSupervisionInstructions() string {
	return render("assistant/supervision_instructions", supervisionInstructionData{Main: true, Leader: true, Background: true, StartRemedies: true})
}

// RenderSupervisionInstructionsFor keeps common supervision policy and only the given role-specific sections.
func RenderSupervisionInstructionsFor(p SupervisionParts) string {
	tmpl := "assistant/supervision_instructions"
	switch {
	case p.Autonomous:
		tmpl = "assistant/supervision_instructions_autonomous"
	case p.ModelLed:
		tmpl = "assistant/supervision_instructions_model_led"
	}
	return render(tmpl, supervisionInstructionData{
		Main:             p.Main,
		Leader:           p.Leader,
		Background:       p.Background,
		StartRemedies:    p.StartRemedies,
		TasksKernel:      p.TasksKernel,
		LeaderAcceptance: p.LeaderAcceptance,
	})
}
