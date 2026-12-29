package models

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// FallbackSettings say where a conversation goes on when its launcher or its computer cannot: a segment of the flat
// assistant profile.
type FallbackSettings struct{ v storedFallbacks }

// storedFallbacks is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type storedFallbacks = struct {
	LimitFallbacks         []string `json:"limit_fallbacks,omitempty"`
	LimitFallbacksOff      bool     `json:"limit_fallbacks_off,omitempty"` // the owner emptied the list
	MachineFallbacks       []string `json:"machine_fallbacks,omitempty"`
	MachineFallbackMinutes *int     `json:"machine_fallback_minutes,omitempty"`
}

const (
	// MaxFallbacks is how many launchers, or computers, a list may name.
	MaxFallbacks                  = 8
	defaultMachineFallbackMinutes = 10
	minMachineFallbackMinutes     = 1
	maxMachineFallbackMinutes     = 1440
)

var _ settingshape.Segment = (*FallbackSettings)(nil)

func (s FallbackSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *FallbackSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*FallbackSettings) SegmentKeys() []string             { return settingshape.Keys[storedFallbacks]() }

// Launchers are the backup launchers, first choice first, trimmed and without repeats or blanks.
func (s FallbackSettings) Launchers() []string { return CleanLimitFallbacks(s.v.LimitFallbacks) }

// SavedLaunchers are the backup launchers as they were saved.
func (s FallbackSettings) SavedLaunchers() []string { return s.v.LimitFallbacks }

// LaunchersOff reports whether the owner chose to have none.
func (s FallbackSettings) LaunchersOff() bool { return s.v.LimitFallbacksOff }

// SetLaunchers saves the backup launchers; none turns the fallback off.
func (s *FallbackSettings) SetLaunchers(names []string) {
	s.v.LimitFallbacks, s.v.LimitFallbacksOff = names, len(names) == 0
}

// LaunchersImage is the saved choice as an undo compares it.
func (s FallbackSettings) LaunchersImage() any {
	return [2]any{s.v.LimitFallbacks, s.v.LimitFallbacksOff}
}

// Machines are the backup computers, first choice first, trimmed and without repeats or blanks.
func (s FallbackSettings) Machines() []string { return CleanLimitFallbacks(s.v.MachineFallbacks) }

// HasMachines reports whether any backup computer is saved.
func (s FallbackSettings) HasMachines() bool { return len(s.v.MachineFallbacks) > 0 }

// SetMachines saves the backup computers.
func (s *FallbackSettings) SetMachines(ids []string) { s.v.MachineFallbacks = ids }

// MachinesImage is the saved list as an undo compares it.
func (s FallbackSettings) MachinesImage() any { return s.v.MachineFallbacks }

// ValidMachineMinutes reports whether n is an accepted time a computer may be offline first.
func ValidMachineMinutes(n int) bool {
	return n >= minMachineFallbackMinutes && n <= maxMachineFallbackMinutes
}

// MachineMinutes is how long a computer is offline before its conversations move: ten minutes unless a usable time is
// saved.
func (s FallbackSettings) MachineMinutes() int {
	if n := s.v.MachineFallbackMinutes; n != nil && ValidMachineMinutes(*n) {
		return *n
	}
	return defaultMachineFallbackMinutes
}

// SetMachineMinutes saves n, a time ValidMachineMinutes accepts.
func (s *FallbackSettings) SetMachineMinutes(n int) { s.v.MachineFallbackMinutes = &n }

// MachineMinutesImage is the saved time as an undo compares it: null when it was never set.
func (s FallbackSettings) MachineMinutesImage() any {
	return settingshape.Image(s.v.MachineFallbackMinutes)
}
