package visualevidence

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says which image paths evidence may name: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	VisualEvidenceAnyPath *bool `json:"visual_evidence_any_path,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// AnyPath admits any absolute path on this computer (#33507). Off unless the owner saved it on.
func (s Settings) AnyPath() bool {
	return s.v.VisualEvidenceAnyPath != nil && *s.v.VisualEvidenceAnyPath
}

// Turn saves the switch.
func (s *Settings) Turn(on bool) { s.v.VisualEvidenceAnyPath = &on }

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image() json.RawMessage { return settingshape.Image(s.v.VisualEvidenceAnyPath) }
