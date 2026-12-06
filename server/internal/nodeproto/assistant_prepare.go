package nodeproto

// AssistantInstructionVariants carries the optional non-Claude instructions for assistant.prepare.
// The node selects a variant only after verifying the corresponding managed skills.
type AssistantInstructionVariants struct {
	Full      string `json:"full"`
	WorkGuide string `json:"work_guide,omitempty"`
	Views     string `json:"views,omitempty"`
}

// WorkGuideFeatures is the optional work_guide_features field of assistant.prepare. It describes the tool
// families available to the manager's Assistant. A manager that omits it gets the base guide.
type WorkGuideFeatures struct {
	TasksKernel   bool `json:"tasks_kernel"`
	PersonalTodos bool `json:"personal_todos"`
	TaskWorkspace bool `json:"task_workspace"`
}
