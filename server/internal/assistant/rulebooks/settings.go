package rulebooks

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// RulebookSettings are the managed rulebooks the owner set up (docs/assistant/rulebooks.md): a segment of the flat assistant profile.
// None is the default, and extensions' writes are refused then.
type RulebookSettings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	Rulebooks []assistantwire.RulebookConfig `json:"rulebooks,omitempty"`
}

var _ settingshape.Segment = (*RulebookSettings)(nil)

func (s RulebookSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *RulebookSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*RulebookSettings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Books are the saved rulebooks, valid or not.
func (s RulebookSettings) Books() []assistantwire.RulebookConfig { return s.v.Rulebooks }

// Save replaces them all.
func (s *RulebookSettings) Save(books []assistantwire.RulebookConfig) { s.v.Rulebooks = books }
