package suggestnext

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// SuggestionSettings says whether next-step replies are suggested: a segment of the flat assistant profile.
type SuggestionSettings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	NextSuggestions *bool `json:"next_suggestions,omitempty"`
}

var _ settingshape.Segment = (*SuggestionSettings)(nil)

func (s SuggestionSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *SuggestionSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*SuggestionSettings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On reports whether suggestions are made. On unless saved off.
func (s SuggestionSettings) On() bool { return s.v.NextSuggestions == nil || *s.v.NextSuggestions }

// Turn saves the switch.
func (s *SuggestionSettings) Turn(on bool) { s.v.NextSuggestions = &on }

// Apply takes the switch when patch sets it.
func (s *SuggestionSettings) Apply(patch SuggestionSettings) {
	settingshape.Take(&s.v.NextSuggestions, patch.v.NextSuggestions)
}

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s SuggestionSettings) Image() json.RawMessage { return settingshape.Image(s.v.NextSuggestions) }
