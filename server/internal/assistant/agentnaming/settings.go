package agentnaming

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/settingshape"
)

const (
	MaxNamingChanges  = 1000
	MaxNamingInterval = 8760
)

// NamingSettings says when a session with a placeholder name is named automatically: a segment of the flat assistant profile.
// A title the owner set is never changed.
type NamingSettings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	AgentAutoNaming              *bool `json:"agent_auto_naming,omitempty"`
	AgentAutoNamingMax           *int  `json:"agent_auto_naming_max,omitempty"`
	AgentAutoNamingIntervalHours *int  `json:"agent_auto_naming_interval_hours,omitempty"`
}

var _ settingshape.Segment = (*NamingSettings)(nil)

func (s NamingSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *NamingSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*NamingSettings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On reports whether sessions are named. On unless saved off.
func (s NamingSettings) On() bool { return s.v.AgentAutoNaming == nil || *s.v.AgentAutoNaming }

// Max is how often a session may be renamed automatically: one unless a usable cap is saved.
func (s NamingSettings) Max() int {
	if max := s.v.AgentAutoNamingMax; max != nil && *max >= 1 && *max <= MaxNamingChanges {
		return *max
	}
	return 1
}

// IntervalHours is how long after a rename new output may bring another, or zero when it never does.
func (s NamingSettings) IntervalHours() int {
	if hours := s.v.AgentAutoNamingIntervalHours; hours != nil && *hours >= 0 && *hours <= MaxNamingInterval {
		return *hours
	}
	return 0
}

// Check refuses a request with a number outside the accepted bounds.
func (s NamingSettings) Check() error {
	max, interval := s.v.AgentAutoNamingMax, s.v.AgentAutoNamingIntervalHours
	if max != nil && (*max < 1 || *max > MaxNamingChanges) {
		return i18n.Err("assistant-profile.bad_agent_naming_max")
	}
	if interval != nil && (*interval < 0 || *interval > MaxNamingInterval) {
		return i18n.Err("assistant-profile.bad_agent_naming_interval")
	}
	return nil
}

// Prefs are the settings in effect.
func (s NamingSettings) Prefs() Prefs { return NewPrefs(s.On(), s.Max(), s.IntervalHours()) }

// Sent reports whether a request's settings carry any member.
func (s NamingSettings) Sent() bool { return s != (NamingSettings{}) }

// Turn saves the switch.
func (s *NamingSettings) Turn(on bool) { s.v.AgentAutoNaming = &on }

// Limit saves the cap and the interval.
func (s *NamingSettings) Limit(max, intervalHours int) {
	s.v.AgentAutoNamingMax, s.v.AgentAutoNamingIntervalHours = &max, &intervalHours
}

// Apply takes every member patch sets.
func (s *NamingSettings) Apply(patch NamingSettings) {
	settingshape.Take(&s.v.AgentAutoNaming, patch.v.AgentAutoNaming)
	settingshape.Take(&s.v.AgentAutoNamingMax, patch.v.AgentAutoNamingMax)
	settingshape.Take(&s.v.AgentAutoNamingIntervalHours, patch.v.AgentAutoNamingIntervalHours)
}

// Image is the saved switch as an undo compares it: null tells "never set" from a saved default.
func (s NamingSettings) Image() json.RawMessage { return settingshape.Image(s.v.AgentAutoNaming) }
