package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

const (
	RouteModelLedBundlePreview = "GET /api/v1/assistant/settings/model-led-bundle"
	RouteModelLedBundleApply   = "POST /api/v1/assistant/settings/model-led-bundle"
	ModelLedBundleBodyMax      = 16 << 10
)

func init() { Routes = append(Routes, RouteModelLedBundlePreview, RouteModelLedBundleApply) }

// ModelLedBundleSettingKey identifies a recommended companion setting for model_led orchestration.
type ModelLedBundleSettingKey string

const (
	BundleAgentCardSupervision    ModelLedBundleSettingKey = "agent_card_supervision"
	BundleTaskLessons             ModelLedBundleSettingKey = "task_lessons"
	BundleAutoSupervisionMode     ModelLedBundleSettingKey = "auto_supervision_mode"
	BundleAutopullIdleDirections  ModelLedBundleSettingKey = "autopull_idle_directions"
	BundleSupervisionBatchMinutes ModelLedBundleSettingKey = "supervision_batch_minutes"
)

// ModelLedBundleValueKind describes the value shape of a bundle setting entry.
type ModelLedBundleValueKind string

const (
	BundleValueEnum    ModelLedBundleValueKind = "enum"
	BundleValueBool    ModelLedBundleValueKind = "bool"
	BundleValueMinutes ModelLedBundleValueKind = "minutes"
)

// ModelLedBundleSettingItem describes one companion setting in the model_led enablement bundle preview.
type ModelLedBundleSettingItem struct {
	Key          ModelLedBundleSettingKey `json:"key"`
	ToolKey      string                   `json:"tool_key"`
	Current      string                   `json:"current"`
	Recommended  string                   `json:"recommended"`
	ValueKind    ModelLedBundleValueKind  `json:"value_kind"`
	AlreadyMet   bool                     `json:"already_met"`
	Pinned       bool                     `json:"pinned,omitempty"`
	DefaultCheck bool                     `json:"default_checked"`
}

// ModelLedBundleDirectoryItem describes one bound project directory candidate for tasks.trust.
type ModelLedBundleDirectoryItem struct {
	Key          string            `json:"key"`
	Machine      wireids.MachineID `json:"machine"`
	MachineName  string            `json:"machine_name"`
	Directory    string            `json:"directory"`
	Project      string            `json:"project,omitempty"`
	Online       bool              `json:"online"`
	DefaultCheck bool              `json:"default_checked"`
}

// ModelLedBundlePreview is returned by GET /api/v1/assistant/settings/model-led-bundle.
type ModelLedBundlePreview struct {
	Manager             ManagerID                     `json:"manager"`
	CurrentPolicy       string                        `json:"current_policy"`
	TargetPolicy        string                        `json:"target_policy"`
	PolicyAlreadyMet    bool                          `json:"policy_already_met"`
	Settings            []ModelLedBundleSettingItem   `json:"settings"`
	Directories         []ModelLedBundleDirectoryItem `json:"directories"`
	AlreadyTrustedCount int                           `json:"already_trusted_count"`
	SkippedOfflineCount int                           `json:"skipped_offline_count"`
}

// ModelLedBundleApplyRequest switches assistant.orchestration_policy to model_led and atomically applies
// only the selected companion settings and selected tasks.trust directory keys.
type ModelLedBundleApplyRequest struct {
	SettingKeys   []ModelLedBundleSettingKey `json:"setting_keys,omitempty"`
	DirectoryKeys []string                   `json:"directory_keys,omitempty"`
}

// ModelLedBundleApplyResult reports the confirmed values after POST /api/v1/assistant/settings/model-led-bundle.
type ModelLedBundleApplyResult struct {
	Manager                 ManagerID                  `json:"manager"`
	OrchestrationPolicy     string                     `json:"orchestration_policy"`
	AgentCardSupervision    string                     `json:"agent_card_supervision"`
	TaskLessons             bool                       `json:"task_lessons"`
	AutoSupervisionMode     string                     `json:"auto_supervision_mode"`
	AutopullIdleDirections  bool                       `json:"autopull_idle_directions"`
	SupervisionBatchMinutes int                        `json:"supervision_batch_minutes"`
	AppliedSettings         []ModelLedBundleSettingKey `json:"applied_settings,omitempty"`
	SkippedSettings         []ModelLedBundleSettingKey `json:"skipped_settings,omitempty"`
	AddedTrustKeys          []string                   `json:"added_trust_keys,omitempty"`
	SkippedTrustKeys        []string                   `json:"skipped_trust_keys,omitempty"`
}
