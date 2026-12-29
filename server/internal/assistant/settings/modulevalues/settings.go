// Package modulevalues keeps what the assistant profile stores for its modules, also while a module is off. The module
// checks and explains its own value (modapi.Setting).
//
//persona:layer library
package modulevalues

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// BriefingWaitsKey is the catalog key of the briefing's wait rules.
const BriefingWaitsKey = "assistant.briefing_waits"

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	// BriefingWaits tunes the briefing's deterministic wait rows; nil uses the supervision thresholds.
	BriefingWaits Value `json:"briefing_waits,omitempty"`
	// WeeklyReview is the preference from before the weekly review had its own store (#30273), kept for a downgrade.
	WeeklyReview            Value `json:"weekly_review,omitempty"`
	ProgressAway            Value `json:"progress_away_hours,omitempty"`
	OwnerWordsTriageEnabled Value `json:"owner_words_triage_enabled,omitempty"`
	OwnerWordsTriageEvery   Value `json:"owner_words_triage_every_minutes,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Unavailable refuses a setting whose module is off.
func Unavailable(key string) error {
	return errors.New(key + " is not available: its module is off")
}

func (s *Settings) value(key string) *Value {
	switch key {
	case BriefingWaitsKey:
		return &s.v.BriefingWaits
	case modapi.OwnerWordsProgressAwayKey:
		return &s.v.ProgressAway
	case modapi.OwnerWordsTriageEnabledKey:
		return &s.v.OwnerWordsTriageEnabled
	case modapi.OwnerWordsTriageEveryKey:
		return &s.v.OwnerWordsTriageEvery
	}
	return nil
}

// Of is what is stored for the catalog key, nil when nothing is. A module setting with a row of its own has no place
// here and reads as nil too.
func (s Settings) Of(key string) json.RawMessage {
	if v := s.value(key); v != nil {
		return json.RawMessage(*v)
	}
	return nil
}

// Edit changes the value stored for the catalog key. edit gets nil for a key with no place here, and refuses it.
func (s *Settings) Edit(key string, edit func(*Value) error) error { return edit(s.value(key)) }

// Save stores what the module accepted for key, which must have a place here.
func (s *Settings) Save(key string, value json.RawMessage) { *s.value(key) = Value(value) }

// Value is a module's stored JSON. A null decodes to nil so an unset value can be omitted from settings.
type Value json.RawMessage

func (v Value) MarshalJSON() ([]byte, error) {
	if len(v) == 0 {
		return []byte("null"), nil
	}
	return json.RawMessage(v).MarshalJSON()
}

func (v *Value) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*v = nil
		return nil
	}
	*v = append(Value(nil), data...) // never reuse bytes another copy of the settings might hold
	return nil
}
