package prompts

// RoleStagePrompt is what a multi-role pipeline's stage sends to the agent already working the task: the stage, its
// role and the contract its receipt must satisfy (assistantwire.RolePipelineStageContract).
type RoleStagePrompt struct {
	Language         string
	Index, Total     int
	Role, Kind       string
	Prompt           string
	Rework           bool
	Round            int
	Findings, Head   string
	Commit, Artifact bool
	Verdict          bool
}

func RenderRoleStage(p RoleStagePrompt) string { return render("assistant/role_stage", p) }

// RoleHotSwapPrompt is the in-task handoff message when a stage's role changes without a new session: the compact
// handoff of what the previous role concluded, with the workspace and permission ceiling kept.
type RoleHotSwapPrompt struct {
	Language         string
	Index, Total     int
	FromRole, ToRole string
	Summary          string
	Findings         string
	Reason           string
	Prompt           string
}

func RenderRoleHotSwap(p RoleHotSwapPrompt) string { return render("assistant/role_hot_swap", p) }
