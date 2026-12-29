package convswitch

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// CarrySettings says what a switch between agents carries over: a segment of the flat assistant profile.
type CarrySettings struct{ v storedCarry }

// storedCarry is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type storedCarry = struct {
	SwitchReferenceHandoff *bool `json:"switch_reference_handoff,omitempty"`
}

var _ settingshape.Segment = (*CarrySettings)(nil)

func (s CarrySettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *CarrySettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*CarrySettings) SegmentKeys() []string             { return settingshape.Keys[storedCarry]() }

// ByReference hands a reference to the earlier messages over instead of a summary. Off unless saved on.
func (s CarrySettings) ByReference() bool {
	return s.v.SwitchReferenceHandoff != nil && *s.v.SwitchReferenceHandoff
}

// Turn saves the switch.
func (s *CarrySettings) Turn(on bool) { s.v.SwitchReferenceHandoff = &on }

// Apply takes the switch when patch sets it.
func (s *CarrySettings) Apply(patch CarrySettings) {
	settingshape.Take(&s.v.SwitchReferenceHandoff, patch.v.SwitchReferenceHandoff)
}

// Sent is a copy of what a request carries, nil when it does not.
func (s CarrySettings) Sent() *bool {
	if s.v.SwitchReferenceHandoff == nil {
		return nil
	}
	return new(*s.v.SwitchReferenceHandoff)
}

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s CarrySettings) Image() json.RawMessage { return settingshape.Image(s.v.SwitchReferenceHandoff) }
