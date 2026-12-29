package assistantwire

// ToolBudgetsView is the effective budget projection sent in the assistant view.
type ToolBudgetsView struct {
	ToolStartupBudgetBytes      int `json:"tool_startup_budget_bytes"`
	ToolDiscoveryBudgetBytes    int `json:"tool_discovery_budget_bytes"`
	PinnedSkillSummaryBytes     int `json:"pinned_skill_summary_bytes"`
	PinnedSkillSummaryItemBytes int `json:"pinned_skill_summary_item_bytes"`
}
