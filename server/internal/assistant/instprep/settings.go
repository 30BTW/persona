package instprep

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says how extensions' instructions are given: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	ExtensionInstructionsMode string `json:"extension_instructions_mode,omitempty"`
}

// ModeKey is the setting as persona_settings names it.
const ModeKey = "assistant.extension_instructions_mode"

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Mode is the mode in effect: inline unless indexed is saved.
func (s Settings) Mode() string {
	return NormalizeExtensionInstructionsMode(s.v.ExtensionInstructionsMode)
}

// SetMode saves a mode one of the parsers returned.
func (s *Settings) SetMode(mode string) { s.v.ExtensionInstructionsMode = mode }
