// Package mainbackground keeps the switches for background rounds in the main conversation.
//
//persona:layer library
package mainbackground

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the switches: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	MainBackgroundFolded          *bool `json:"main_background_folded,omitempty"`
	MainBackgroundHoldsTurn       *bool `json:"main_background_holds_turn,omitempty"`
	MainBackgroundToNotifications *bool `json:"main_background_to_notifications,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	HoldsTurnKey       = "main_background_holds_turn"
	ToNotificationsKey = "main_background_to_notifications"
)

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// HoldsTurn holds routine background messages until the owner's next message. Off unless saved on.
func (s Settings) HoldsTurn() bool {
	return s.On(HoldsTurnKey)
}

// ToNotifications moves routine background rounds and routine scheduled conclusions out of the main conversation (#24004). Off
// unless saved on.
func (s Settings) ToNotifications() bool {
	return s.On(ToNotificationsKey)
}

// Folded folds background rounds in the timeline (#4314). On unless saved off. A layout the user adopted has its own value,
// which wins (uiplacementshttp).
func (s Settings) Folded() bool { return s.v.MainBackgroundFolded == nil || *s.v.MainBackgroundFolded }

// SavedFold is a copy of the saved fold, or of what a request carries; nil when there is none.
func (s Settings) SavedFold() *bool {
	if s.v.MainBackgroundFolded == nil {
		return nil
	}
	return new(*s.v.MainBackgroundFolded)
}

// SaveFold saves the fold; nil is never set. Only the layout's fold rule and its undo call it.
func (s *Settings) SaveFold(on *bool) { s.v.MainBackgroundFolded = on }

// On is the value in effect of the switch key names.
func (s Settings) On(key string) bool { saved := *s.toggle(key); return saved != nil && *saved }

// Turn saves the switch key names.
func (s *Settings) Turn(key string, on bool) { *s.toggle(key) = &on }

// Apply takes the two switches patch sets. The fold is written with the layout, through SaveFold.
func (s *Settings) Apply(patch Settings) {
	for _, key := range []string{HoldsTurnKey, ToNotificationsKey} {
		settingshape.Take(s.toggle(key), *patch.toggle(key))
	}
}

// Image is the saved value of key as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image(key string) json.RawMessage { return settingshape.Image(*s.toggle(key)) }

func (s *Settings) toggle(key string) **bool {
	switch key {
	case HoldsTurnKey:
		return &s.v.MainBackgroundHoldsTurn
	case ToNotificationsKey:
		return &s.v.MainBackgroundToNotifications
	}
	panic("no mainbackground setting " + key)
}
