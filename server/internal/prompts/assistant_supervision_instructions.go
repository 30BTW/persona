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
	// Direct: the main conversation under the direct prompt profile, whose system prompt carries
	// RenderSupervisionPointer in place of this policy (RenderSupervisionReference renders the policy itself).
	Direct        bool
	Main          bool
	Leader        bool
	Background    bool
	StartRemedies bool
	ModelLed      bool
	Autonomous    bool
	TasksKernel   bool
	// OwnerWaits: the owner keeps priority and acceptance decisions waiting (assistant.direction_decisions_wait).
	OwnerWaits       bool
	LeaderAcceptance string
}

type supervisionInstructionData struct {
	Main             bool
	Leader           bool
	Background       bool
	StartRemedies    bool
	TasksKernel      bool
	OwnerWaits       bool
	LeaderAcceptance string
}

// RenderSupervisionInstructions returns the full policy union for its golden and size budget, with the settings at
// their defaults: the sentence OwnerWaits adds is not in it.
// Conversations use RenderSupervisionInstructionsFor instead.
func RenderSupervisionInstructions() string {
	return render("assistant/supervision_instructions", supervisionInstructionData{Main: true, Leader: true, Background: true, StartRemedies: true})
}

// RenderSupervisionInstructionsFor keeps common supervision policy and only the given role-specific sections.
func RenderSupervisionInstructionsFor(p SupervisionParts) string {
	if p.Direct {
		return RenderSupervisionPointer(p)
	}
	return RenderSupervisionReference(p)
}

// RenderSupervisionReference is the complete policy p selects, whatever p.Direct says: the standard profile's system
// prompt and the direct profile's reference file carry the same bytes.
func RenderSupervisionReference(p SupervisionParts) string {
	tmpl := "assistant/supervision_instructions"
	if p.Autonomous {
		tmpl = "assistant/supervision_instructions_autonomous"
	}
	return render(tmpl, supervisionInstructionData{
		Main:             p.Main,
		Leader:           p.Leader,
		Background:       p.Background,
		StartRemedies:    p.StartRemedies,
		TasksKernel:      p.TasksKernel,
		OwnerWaits:       p.OwnerWaits,
		LeaderAcceptance: p.LeaderAcceptance,
	})
}

// RenderSupervisionSafety is the short, fixed trusted instruction mounted on every capable
// Assistant conversation that may receive a supervision delegation. It carries no task facts and
// its bytes never change when tasks open, close or transfer: live task state arrives through the
// dynamic context and each operation is authorized by the server in real time (#41245).
func RenderSupervisionSafety() string {
	return render("assistant/supervision_safety", nil)
}

// RenderGuidedSupervisionPointer keeps the authority boundary inline when the
// node can verify the full guided main policy in the working directory.
func RenderGuidedSupervisionPointer() string {
	return render("assistant/guided_supervision_pointer", SupervisionReferenceFile)
}
