package assistantwire

import (
	"encoding/json"
	"fmt"
	"time"
)

const (
	CapabilityUsagePath    = "/api/v1/assistant/capabilities/usage"
	CapabilityPinningPath  = "/api/v1/assistant/capabilities/pinning"
	RouteCapabilityUsage   = "GET " + CapabilityUsagePath
	RouteCapabilityPins    = "GET " + CapabilityPinningPath
	RouteSetCapabilityPins = "PUT " + CapabilityPinningPath
)

func init() {
	Routes = append(Routes, RouteCapabilityUsage, RouteCapabilityPins, RouteSetCapabilityPins)
}

// CapabilityUsageKind identifies the unit counted or configured by the Manager.
type CapabilityUsageKind string

const (
	CapabilityTool      CapabilityUsageKind = "tool"
	CapabilityMCPServer CapabilityUsageKind = "mcp_server"
	CapabilitySkill     CapabilityUsageKind = "skill"
	CapabilityCLITool   CapabilityUsageKind = "cli_tool"
)

// Valid reports whether k is a supported capability kind.
func (k CapabilityUsageKind) Valid() bool {
	switch k {
	case CapabilityTool, CapabilityMCPServer, CapabilitySkill, CapabilityCLITool:
		return true
	default:
		return false
	}
}

// CapabilityPinMode is the owner's explicit loading choice. Default removes an override.
type CapabilityPinMode string

const (
	CapabilityPinDefault CapabilityPinMode = "default"
	CapabilityPinned     CapabilityPinMode = "pinned"
	CapabilityFolded     CapabilityPinMode = "folded"
)

type CapabilityPin struct {
	Kind  CapabilityUsageKind `json:"kind"`
	Name  string              `json:"name"`
	Scene string              `json:"scene,omitempty"` // omitted or * applies to all supported entry scenes
	Mode  CapabilityPinMode   `json:"mode"`
}

// CapabilityPinUpdate accepts a single override, a batch in Updates, or ResetAll.
type CapabilityPinUpdate struct {
	CapabilityPin
	Updates  []CapabilityPin `json:"updates,omitempty"`
	ResetAll bool            `json:"reset_all,omitempty"`
}

type CapabilityPinning struct {
	Overrides []CapabilityPin `json:"overrides"`
}

type CapabilityLoadingState string

const (
	CapabilityStateEager    CapabilityLoadingState = "eager"
	CapabilityStateFolded   CapabilityLoadingState = "folded"
	CapabilityStateExcluded CapabilityLoadingState = "excluded"
)

// CapabilityVisibility is the owner's role visibility decision. The zero value is unknown.
type CapabilityVisibility string

const (
	CapabilityVisibilityAllowed  CapabilityVisibility = "allowed"
	CapabilityVisibilityDisabled CapabilityVisibility = "disabled"
)

// Valid reports whether v is a known visibility decision.
func (v CapabilityVisibility) Valid() bool {
	return v == CapabilityVisibilityAllowed || v == CapabilityVisibilityDisabled
}

type CapabilityRecommendation string

const (
	CapabilityRecommendPin  CapabilityRecommendation = "pin"
	CapabilityRecommendFold CapabilityRecommendation = "fold"
	CapabilityRecommendNone CapabilityRecommendation = "none"
)

type CapabilityUsageCounts struct {
	CallsTotal    int64     `json:"calls_total"`
	CallsDirect   int64     `json:"calls_direct"`
	CallsFolded   int64     `json:"calls_folded"`
	CallsError    int64     `json:"calls_error"`
	FoldRate      float64   `json:"fold_rate"`
	ErrorRate     float64   `json:"error_rate"`
	AvgDurationMS float64   `json:"avg_duration_ms"`
	LastUsedAt    time.Time `json:"last_used_at,omitzero"`
}

type CapabilityUsageEntry struct {
	Name   string              `json:"name"`
	Kind   CapabilityUsageKind `json:"kind"`
	Source string              `json:"source"`
	CapabilityUsageCounts
	SchemaBytes     int                      `json:"schema_bytes"`
	EffectiveState  CapabilityLoadingState   `json:"effective_state"`
	DefaultState    CapabilityLoadingState   `json:"default_state"` // loading policy before owner pinning
	PinOverride     CapabilityPinMode        `json:"pin_override"`
	SensitiveLocked bool                     `json:"sensitive_locked"`
	Recommendation  CapabilityRecommendation `json:"recommendation"`

	// Description comes from the current Persona tool definition, shortened for the report.
	Description string `json:"description,omitempty"`
	// Visibility is the owner's role visibility decision for the loading scene, when known.
	Visibility CapabilityVisibility `json:"visibility,omitempty"`
}

// MarshalJSON keeps the legacy flag during rolling upgrades, including false.
func (e CapabilityUsageEntry) MarshalJSON() ([]byte, error) {
	type entry CapabilityUsageEntry
	if e.Visibility == "" {
		return json.Marshal(entry(e))
	}
	if !e.Visibility.Valid() {
		return nil, fmt.Errorf("unknown capability visibility %q", e.Visibility)
	}
	return json.Marshal(struct {
		entry
		VisibilityDisabled bool `json:"visibility_disabled"`
	}{entry(e), e.Visibility == CapabilityVisibilityDisabled})
}

// UnmarshalJSON prefers the new key by presence, not by its truth value.
func (e *CapabilityUsageEntry) UnmarshalJSON(data []byte) error {
	type entry CapabilityUsageEntry
	var decoded entry
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if _, present := fields["visibility"]; present {
		if decoded.Visibility != "" && !decoded.Visibility.Valid() {
			return fmt.Errorf("unknown capability visibility %q", decoded.Visibility)
		}
	} else if legacy, present := fields["visibility_disabled"]; present && string(legacy) != "null" {
		var disabled bool
		if err := json.Unmarshal(legacy, &disabled); err != nil {
			return err
		}
		decoded.Visibility = CapabilityVisibilityAllowed
		if disabled {
			decoded.Visibility = CapabilityVisibilityDisabled
		}
	}
	*e = CapabilityUsageEntry(decoded)
	return nil
}

// CapabilityUsage covers inclusive UTC calendar days. For scene=all, LoadingScene identifies the baseline used
// for current loading states and bytes while counters cover every recorded scene.
type CapabilityUsage struct {
	Window                 string                 `json:"window"`
	StartDay               string                 `json:"start_day"`
	EndDay                 string                 `json:"end_day"`
	Scene                  string                 `json:"scene"`
	LoadingScene           string                 `json:"loading_scene"`
	EagerContextBytes      int                    `json:"eager_context_bytes"`
	RecommendedBudgetBytes int                    `json:"recommended_budget_bytes"`
	Totals                 CapabilityUsageCounts  `json:"totals"`
	Items                  []CapabilityUsageEntry `json:"items"`
}
