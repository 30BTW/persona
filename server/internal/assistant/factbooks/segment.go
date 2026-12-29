package factbooks

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the managed factbooks the owner set up (docs/assistant/factbooks.md): a segment of the flat assistant profile.
// None is the default, and extensions' writes are refused then.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	Factbooks []assistantwire.FactbookConfig `json:"factbooks,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Books are the saved factbooks, valid or not.
func (s Settings) Books() []assistantwire.FactbookConfig { return s.v.Factbooks }

// Save replaces them all.
func (s *Settings) Save(books []assistantwire.FactbookConfig) { s.v.Factbooks = books }
