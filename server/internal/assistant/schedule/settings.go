package schedule

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// RunSettings are the switches of scheduled runs: a segment of the flat assistant profile. All are off unless saved on.
type RunSettings struct{ v storedSettings }

// storedSettings is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type storedSettings = struct {
	SchedulesPaused          *bool `json:"schedules_paused,omitempty"`
	ScheduleConclusionRelay  *bool `json:"schedule_conclusion_relay,omitempty"`
	ScheduleLauncherFallback *bool `json:"schedule_launcher_fallback,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	PausedKey           = "schedules_paused"
	ConclusionRelayKey  = "schedule_conclusion_relay"
	LauncherFallbackKey = "schedule_launcher_fallback"
)

var _ settingshape.Segment = (*RunSettings)(nil)

func (s RunSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *RunSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*RunSettings) SegmentKeys() []string             { return settingshape.Keys[storedSettings]() }

// Paused stops automatic due-task dispatch while the stored schedules and their state stay.
func (s RunSettings) Paused() bool { return s.Stored(PausedKey) }

// ConclusionRelay puts a scheduled run's conclusion into the main conversation (#30415): when saved on, or under
// autonomous.
func (s RunSettings) ConclusionRelay(autonomous bool) bool {
	return autonomous || s.Stored(ConclusionRelayKey)
}

// LauncherFallback reruns a run once on the role's next launcher when it hits a usage limit (#30414): when saved on, or
// under autonomous.
func (s RunSettings) LauncherFallback(autonomous bool) bool {
	return autonomous || s.Stored(LauncherFallbackKey)
}

// Stored is the saved value of key, off when it was never set.
func (s RunSettings) Stored(key string) bool { saved := *s.toggle(key); return saved != nil && *saved }

// Status is what persona_settings' get says about one of the two switches autonomous turns on.
func (s RunSettings) Status(key string, autonomous bool) string {
	return promptprofile.TierStatus(*s.toggle(key), autonomous || s.Stored(key), autonomous)
}

// Turn saves the switch key names.
func (s *RunSettings) Turn(key string, on bool) { *s.toggle(key) = &on }

// Apply takes every member patch sets.
func (s *RunSettings) Apply(patch RunSettings) {
	for _, key := range []string{PausedKey, ConclusionRelayKey, LauncherFallbackKey} {
		settingshape.Take(s.toggle(key), *patch.toggle(key))
	}
}

// Image is the saved value of key as an undo compares it: null tells "never set" from a saved default.
func (s RunSettings) Image(key string) json.RawMessage { return settingshape.Image(*s.toggle(key)) }

func (s *RunSettings) toggle(key string) **bool {
	switch key {
	case PausedKey:
		return &s.v.SchedulesPaused
	case ConclusionRelayKey:
		return &s.v.ScheduleConclusionRelay
	case LauncherFallbackKey:
		return &s.v.ScheduleLauncherFallback
	}
	panic("no schedule setting " + key)
}
