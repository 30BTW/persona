// Package toolbudget keeps the byte budgets of the compact Assistant tool surface and of the pinned skill summaries.
//
//persona:layer library
package toolbudget

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the four budgets: a segment of the flat assistant profile. An unset or out-of-range value keeps the
// shipped default.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	ToolStartupBudgetBytes      *int `json:"tool_startup_budget_bytes,omitempty"`
	ToolDiscoveryBudgetBytes    *int `json:"tool_discovery_budget_bytes,omitempty"`
	PinnedSkillSummaryBytes     *int `json:"pinned_skill_summary_bytes,omitempty"`
	PinnedSkillSummaryItemBytes *int `json:"pinned_skill_summary_item_bytes,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	StartupKey          = "tool_startup_budget_bytes"
	DiscoveryKey        = "tool_discovery_budget_bytes"
	SkillSummaryKey     = "pinned_skill_summary_bytes"
	SkillSummaryItemKey = "pinned_skill_summary_item_bytes"
)

// Names are the settings in the order they are checked and listed.
var Names = []string{StartupKey, DiscoveryKey, SkillSummaryKey, SkillSummaryItemKey}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// CatalogKey is name as persona_settings lists it.
func CatalogKey(name string) string { return "assistant." + name }

// Messages are the i18n keys for name: a value out of range, one already set, the change card and the saved reply.
func Messages(name string) (bad, same, change, saved string) {
	const p = "assistant-settings_tool."
	return p + "bad_" + name, p + "unchanged_" + name, p + "change_" + name, p + "saved_" + name
}

// Range is the smallest and largest value name takes.
func Range(name string) (lo, hi int) {
	switch name {
	case StartupKey, DiscoveryKey:
		return 1024, 128_000
	case SkillSummaryKey:
		return 1024, 32 << 10
	case SkillSummaryItemKey:
		return 256, 8 << 10
	}
	panic("no tool budget setting " + name)
}

func fallback(name string) int {
	switch name {
	case StartupKey:
		return 20_000
	case DiscoveryKey:
		return 40_000
	case SkillSummaryKey:
		return 8 << 10
	case SkillSummaryItemKey:
		return 2 << 10
	}
	panic("no tool budget setting " + name)
}

func accepts(name string, n int) bool {
	lo, hi := Range(name)
	return n >= lo && n <= hi
}

// Bytes is the budget name in effect.
func (s Settings) Bytes(name string) int {
	if n := s.saved(name); n != 0 {
		return n
	}
	return fallback(name)
}

// saved is the budget name when a usable one is saved, else 0, which its readers take as the shipped default.
func (s Settings) saved(name string) int {
	if n := *s.number(name); n != nil && accepts(name, *n) {
		return *n
	}
	return 0
}

// Saved are the compact surface's usable saved budgets; 0 is not set.
func (s Settings) Saved() (startup, discovery int) { return s.saved(StartupKey), s.saved(DiscoveryKey) }

// SavedSkills are the pinned skill summaries' usable saved budgets; 0 is not set.
func (s Settings) SavedSkills() (summary, item int) {
	return s.saved(SkillSummaryKey), s.saved(SkillSummaryItemKey)
}

// Surface is what the compact surface's connection is told, nil when neither budget is set.
func (s Settings) Surface() *assistantwire.SOTAToolBudgets {
	startup, discovery := s.Saved()
	if startup == 0 && discovery == 0 {
		return nil
	}
	return &assistantwire.SOTAToolBudgets{StartupBytes: startup, DiscoveryBytes: discovery}
}

// View is the budgets in effect.
func (s Settings) View() assistantwire.ToolBudgetsView {
	return assistantwire.ToolBudgetsView{
		ToolStartupBudgetBytes: s.Bytes(StartupKey), ToolDiscoveryBudgetBytes: s.Bytes(DiscoveryKey),
		PinnedSkillSummaryBytes: s.Bytes(SkillSummaryKey), PinnedSkillSummaryItemBytes: s.Bytes(SkillSummaryItemKey),
	}
}

// Sent reports whether a request's settings carry any budget.
func (s Settings) Sent() bool { return s != (Settings{}) }

// Check refuses a request whose first bad budget is out of range.
func (s Settings) Check() error {
	for _, name := range Names {
		if n := *s.number(name); n != nil && !accepts(name, *n) {
			bad, _, _, _ := Messages(name)
			return i18n.Err(bad)
		}
	}
	return nil
}

// SetBytes saves n, a number in Range, under name.
func (s *Settings) SetBytes(name string, n int) { *s.number(name) = &n }

// Apply takes every member patch sets.
func (s *Settings) Apply(patch Settings) {
	for _, name := range Names {
		settingshape.Take(s.number(name), *patch.number(name))
	}
}

// Image is the saved value of name as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image(name string) json.RawMessage { return settingshape.Image(*s.number(name)) }

func (s *Settings) number(name string) **int {
	switch name {
	case StartupKey:
		return &s.v.ToolStartupBudgetBytes
	case DiscoveryKey:
		return &s.v.ToolDiscoveryBudgetBytes
	case SkillSummaryKey:
		return &s.v.PinnedSkillSummaryBytes
	case SkillSummaryItemKey:
		return &s.v.PinnedSkillSummaryItemBytes
	}
	panic("no tool budget setting " + name)
}
