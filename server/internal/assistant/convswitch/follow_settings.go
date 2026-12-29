package convswitch

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// FollowSettings says whether a conversation that follows the defaults is handed off when they run another kind of agent: a
// segment of the flat assistant profile.
type FollowSettings struct{ v storedFollow }

// storedFollow is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode
// error names only the member.
type storedFollow = struct {
	FollowDefaultsAcrossAgents *bool `json:"follow_defaults_across_agents,omitempty"`
}

var _ settingshape.Segment = (*FollowSettings)(nil)

func (s FollowSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *FollowSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*FollowSettings) SegmentKeys() []string             { return settingshape.Keys[storedFollow]() }

// AcrossAgents reports whether the handoff is on; unset is off.
func (s FollowSettings) AcrossAgents() bool {
	return s.v.FollowDefaultsAcrossAgents != nil && *s.v.FollowDefaultsAcrossAgents
}

// Follow saves the switch.
func (s *FollowSettings) Follow(on bool) { s.v.FollowDefaultsAcrossAgents = &on }

// Image is the saved switch as an undo compares it: null tells "never set" from off.
func (s FollowSettings) Image() json.RawMessage {
	return settingshape.Image(s.v.FollowDefaultsAcrossAgents)
}

// Apply takes the switch if patch sets it.
func (s *FollowSettings) Apply(patch FollowSettings) {
	settingshape.Take(&s.v.FollowDefaultsAcrossAgents, patch.v.FollowDefaultsAcrossAgents)
}
