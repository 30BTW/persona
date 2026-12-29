package dispatchcatalog

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says whether usage details show task outcomes: a segment of the flat assistant profile. The devices manager
// reads the saved member itself.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	UsageTaskOutcomes *bool `json:"usage_task_outcomes,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On shows task outcomes and linked usage. Off unless saved on.
func (s Settings) On() bool { return s.v.UsageTaskOutcomes != nil && *s.v.UsageTaskOutcomes }

// Turn saves the switch.
func (s *Settings) Turn(on bool) { s.v.UsageTaskOutcomes = &on }

// Apply takes the switch when patch sets it.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.UsageTaskOutcomes, patch.v.UsageTaskOutcomes)
}

// Saved reports whether the switch was ever set, or sent when s is a request's.
func (s Settings) Saved() bool { return s.v.UsageTaskOutcomes != nil }

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image() json.RawMessage { return settingshape.Image(s.v.UsageTaskOutcomes) }
